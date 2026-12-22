// SPDX-License-Identifier: GPL-2.0-or-later

package store

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/curatebrr/curatebrr/internal/groups"
)

// AlbumScope is Lidarr's expected track total for one release group and the
// edition MBIDs that identify that group in Plex. Zero Tracks means unknown.
type AlbumScope struct {
	ReleaseIDs []string `json:"releaseIds"`
	Tracks     int      `json:"tracks"`
	Title      string   `json:"title,omitempty"`
}

// AlbumCheck is one imported album owed a targeted read on one Plex server.
// Revision fences a read against a newer import of the same album.
type AlbumCheck struct {
	ServerCredentialRevision string
	SourceCredentialRevision string
	ServerID                 string
	ConnectionID             string
	ReleaseGroupID           string
	ArrGeneration            int64
	ServerRevision           string
	ArtistID                 string
	ArtistName               string
	Title                    string
	Folder                   string
	ImportID                 string
	SentAt                   time.Time
	DueAt                    time.Time
	Expected                 AlbumScope
	Reads                    int
	Attempts                 int
	UnavailableStreak        int
	Revision                 string
}

// AlbumMatch identifies the library, query route, release MBID and Plex GUID accepted by a
// confirmation without retaining a Plex ratingKey.
type AlbumMatch struct {
	LibraryID  string
	QueryRoute string
	ReleaseID  string
	GUID       string
}

// AlbumConfirmation is the first time a Plex server held an imported album
// complete for its expected scope. It carries no Plex ratingKey.
type AlbumConfirmation struct {
	LibraryID      string
	QueryRoute     string
	ReleaseID      string
	ConnectionID   string
	ReleaseGroupID string
	ServerID       string
	ArrGeneration  int64
	ServerRevision string
	ArtistID       string
	ArtistName     string
	Title          string
	ConfirmedAt    time.Time
	ObservedTracks int
	ExpectedTracks int
}

// Payload fields follow Lidarr/Lidarr 0da14541927e22c7e5f6edc0dbe929ffdd8ad402,
// src/NzbDrone.Core/Notifications/Webhook/WebhookAlbum.cs (MBId is the album's
// ForeignAlbumId, its release group), WebhookArtist.cs and
// Webhook{AlbumDelete,ArtistDelete}Payload.cs.
type lidarrImport struct {
	Artist struct {
		MBId string `json:"mbId"`
		Name string `json:"name"`
	} `json:"artist"`
	Album struct {
		MBId  string `json:"mbId"`
		Title string `json:"title"`
	} `json:"album"`
}

// RecordAlbumRefreshSent owes an album read for each Lidarr import into folder
// that this accepted Plex refresh covers. Every import owes a new read, while
// its evidence keeps the first confirmation for that generation and revision.
func (s *Store) RecordAlbumRefreshSent(ctx context.Context, server Connection, folder string, sentAt, dueAt time.Time) (err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer rollbackConnection(tx, &err)
	if err := currentConnection(ctx, tx, server); err != nil {
		return err
	}
	rt, err := s.runtime(ctx, tx)
	if err != nil || !rt.Allows(groups.Refreshes, server.ID) || !rt.Resolution.AlbumConfirmation {
		return err
	}
	type download struct {
		sourceID               string
		generation             int64
		key, occurred, payload string
	}
	var downloads []download
	// CROSS JOIN fixes the join order: without it SQLite scans the whole event
	// log instead of reading each Lidarr connection's folder through arr_events_title.
	rows, err := tx.QueryContext(ctx, `SELECT c.id, c.arr_generation, e.event_key, e.occurred_at, e.payload
 FROM connections c CROSS JOIN arr_events e
 WHERE e.connection_id = c.id AND c.kind = 'lidarr' AND e.event_type = 'Download' AND e.title_key = ?`, folder)
	if err != nil {
		return err
	}
	for rows.Next() {
		var event download
		if err := rows.Scan(&event.sourceID, &event.generation, &event.key, &event.occurred, &event.payload); err != nil {
			return errors.Join(err, rows.Close())
		}
		downloads = append(downloads, event)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return err
	}
	for _, event := range downloads {
		if !rt.Allows(groups.Refreshes, event.sourceID) {
			continue
		}
		occurred, payload := event.occurred, event.payload
		at, err := time.Parse(time.RFC3339Nano, occurred)
		if err != nil {
			return err
		}
		var imported lidarrImport
		group := ""
		if json.Unmarshal([]byte(payload), &imported) == nil {
			group = strings.ToLower(strings.TrimSpace(imported.Album.MBId))
		}
		// Activity after the send has its own refresh still to come.
		if group == "" || event.key != lidarrEventKey(event.generation, "Download", folder, group) || at.After(sentAt) {
			continue
		}
		importID := albumImportID(event.sourceID, event.generation, occurred, payload)
		current, err := albumImportCurrent(ctx, tx, AlbumCheck{ConnectionID: event.sourceID, ArrGeneration: event.generation, ReleaseGroupID: group, ArtistID: strings.ToLower(strings.TrimSpace(imported.Artist.MBId)), ImportID: importID})
		if err != nil {
			return err
		}
		if !current {
			continue
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO album_checks (server_id, connection_id, release_group, arr_generation, server_revision,
		 artist_id, artist_name, title, folder, import_id, imported_at, sent_at, due_at, expected, reads, revision) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, '', 0, ?)
		 ON CONFLICT (server_id, connection_id, release_group) DO UPDATE SET arr_generation = excluded.arr_generation,
		 server_revision = excluded.server_revision, artist_id = excluded.artist_id, artist_name = excluded.artist_name,
		 title = excluded.title, folder = excluded.folder, import_id = excluded.import_id, sent_at = excluded.sent_at, due_at = excluded.due_at, expected = '', reads = 0, attempts = 0, unavailable_streak = 0, revision = excluded.revision, imported_at = excluded.imported_at, retired = FALSE
		 WHERE album_checks.arr_generation <> excluded.arr_generation OR album_checks.imported_at < excluded.imported_at
		 OR (album_checks.server_revision <> excluded.server_revision AND (album_checks.retired = FALSE OR NOT EXISTS (SELECT 1 FROM album_confirmations a
		 WHERE a.connection_id = excluded.connection_id AND a.release_group = excluded.release_group AND a.server_id = excluded.server_id AND a.arr_generation = excluded.arr_generation)))`,
			server.ID, event.sourceID, group, event.generation, server.Revision, strings.ToLower(strings.TrimSpace(imported.Artist.MBId)),
			imported.Artist.Name, imported.Album.Title, folder, importID, at.UnixNano(), sentAt.UTC().Format(time.RFC3339Nano), dueAt.UTC().Format(time.RFC3339Nano), rand.Text()); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// AlbumChecks returns every owed album read, earliest due first.
func (s *Store) AlbumChecks(ctx context.Context) ([]AlbumCheck, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT server_id, connection_id, release_group, arr_generation, server_revision,
	 artist_id, artist_name, title, folder, import_id, sent_at, due_at, expected, reads, attempts, unavailable_streak, revision,
 (SELECT credential_revision FROM connections WHERE id = server_id),
 (SELECT credential_revision FROM connections WHERE id = connection_id) FROM album_checks WHERE retired = FALSE ORDER BY due_at, server_id, connection_id, release_group`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var checks []AlbumCheck
	for rows.Next() {
		var c AlbumCheck
		var sent, due, expected string
		if err := rows.Scan(&c.ServerID, &c.ConnectionID, &c.ReleaseGroupID, &c.ArrGeneration, &c.ServerRevision,
			&c.ArtistID, &c.ArtistName, &c.Title, &c.Folder, &c.ImportID, &sent, &due, &expected, &c.Reads, &c.Attempts, &c.UnavailableStreak, &c.Revision, &c.ServerCredentialRevision, &c.SourceCredentialRevision); err != nil {
			return nil, err
		}
		if c.SentAt, err = time.Parse(time.RFC3339Nano, sent); err != nil {
			return nil, err
		}
		if c.DueAt, err = time.Parse(time.RFC3339Nano, due); err != nil {
			return nil, err
		}
		if expected != "" {
			if err := json.Unmarshal([]byte(expected), &c.Expected); err != nil {
				return nil, err
			}
		}
		checks = append(checks, c)
	}
	return checks, rows.Err()
}

// SaveAlbumScope shares one Lidarr scope with all currently owed checks for
// this import. A newer import has a different identity and keeps its scope.
func (s *Store) SaveAlbumScope(ctx context.Context, check AlbumCheck, scope AlbumScope) (err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer rollbackConnection(tx, &err)
	if err := currentAlbumConnections(ctx, tx, check); err != nil {
		return err
	}
	encoded, err := json.Marshal(scope)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE album_checks SET expected = ?
	 WHERE retired = FALSE AND import_id = ? AND EXISTS (SELECT 1 FROM album_checks claimed
	 WHERE claimed.server_id = ? AND claimed.connection_id = ? AND claimed.release_group = ? AND claimed.revision = ?)`,
		string(encoded), check.ImportID, check.ServerID, check.ConnectionID, check.ReleaseGroupID, check.Revision)
	if err != nil {
		return err
	}
	return tx.Commit()
}

// DeferAlbumCheck persists the supplied due time, scope, readable count,
// route progress and consecutive-unavailable streak without advancing them.
// A newer import keeps its own scope and counts.
func (s *Store) DeferAlbumCheck(ctx context.Context, check AlbumCheck, due time.Time, expected AlbumScope, reads int) (err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer rollbackConnection(tx, &err)
	if err := currentAlbumConnections(ctx, tx, check); err != nil {
		return err
	}
	encoded := ""
	if expected.Tracks > 0 {
		data, err := json.Marshal(expected)
		if err != nil {
			return err
		}
		encoded = string(data)
	}
	_, err = tx.ExecContext(ctx, `UPDATE album_checks SET due_at = ?, expected = CASE WHEN ? = '' THEN expected ELSE ? END, reads = ?, attempts = ?, unavailable_streak = ?
	 WHERE server_id = ? AND connection_id = ? AND release_group = ? AND revision = ? AND retired = FALSE`,
		due.UTC().Format(time.RFC3339Nano), encoded, encoded, reads, check.Attempts, check.UnavailableStreak, check.ServerID, check.ConnectionID, check.ReleaseGroupID, check.Revision)
	if err != nil {
		return err
	}
	return tx.Commit()
}

// DropAlbumCheck retires a read that can no longer confirm its import.
func (s *Store) DropAlbumCheck(ctx context.Context, check AlbumCheck) error {
	_, err := s.db.ExecContext(ctx, "UPDATE album_checks SET retired = TRUE WHERE server_id = ? AND connection_id = ? AND release_group = ? AND revision = ? AND retired = FALSE",
		check.ServerID, check.ConnectionID, check.ReleaseGroupID, check.Revision)
	return err
}

// ConfirmAlbum records that check's read found the album complete at at. The
// first confirmation time for a generation and server revision stands; a check
// from an older generation or revision retires without writing evidence. The
// link's library, query route, edition and names follow the newest confirmation,
// because an edition retag, a rename or a move between selected libraries leaves
// the old ones unable to find the album.
func (s *Store) ConfirmAlbum(ctx context.Context, check AlbumCheck, at time.Time, observed, expected int, match AlbumMatch) (err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer rollbackConnection(tx, &err)
	if err := currentAlbumConnections(ctx, tx, check); err != nil {
		return err
	}
	var releaseIDs sql.NullString
	err = tx.QueryRowContext(ctx, `UPDATE album_checks SET retired = TRUE, attempts = ?, unavailable_streak = ?
 WHERE server_id = ? AND connection_id = ? AND release_group = ? AND revision = ? AND retired = FALSE
 RETURNING json_extract(NULLIF(expected, ''), '$.releaseIds')`,
		check.Attempts, check.UnavailableStreak, check.ServerID, check.ConnectionID, check.ReleaseGroupID, check.Revision).Scan(&releaseIDs)
	if errors.Is(err, sql.ErrNoRows) {
		return tx.Commit()
	}
	if err != nil {
		return err
	}
	var occurred, payload string
	err = tx.QueryRowContext(ctx, "SELECT occurred_at, payload FROM arr_events WHERE connection_id = ? AND event_key = ?",
		check.ConnectionID, lidarrEventKey(check.ArrGeneration, "Download", check.Folder, check.ReleaseGroupID)).Scan(&occurred, &payload)
	if errors.Is(err, sql.ErrNoRows) {
		return tx.Commit()
	}
	if err != nil {
		return err
	}
	if albumImportID(check.ConnectionID, check.ArrGeneration, occurred, payload) != check.ImportID {
		return tx.Commit()
	}
	latest, err := albumImportCurrent(ctx, tx, check)
	if err != nil {
		return err
	}
	if !latest {
		return tx.Commit()
	}
	var current int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM connections l JOIN connections m ON m.id = ? AND m.revision = ?
	 WHERE l.id = ? AND l.kind = 'lidarr' AND l.arr_generation = ?`, check.ServerID, check.ServerRevision, check.ConnectionID, check.ArrGeneration).Scan(&current); err != nil {
		return err
	}
	if current == 0 {
		return tx.Commit()
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO album_confirmations (connection_id, release_group, server_id, arr_generation, server_revision,
	 artist_id, artist_name, title, confirmed_at, observed_tracks, expected_tracks, library_id, release_ids, query_route, release_id) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, NULLIF(?, ''), ?, ?, ?)
	 ON CONFLICT (connection_id, release_group, server_id) DO UPDATE SET arr_generation = excluded.arr_generation,
	 server_revision = excluded.server_revision, artist_id = excluded.artist_id, artist_name = excluded.artist_name, title = excluded.title,
	 confirmed_at = excluded.confirmed_at, observed_tracks = excluded.observed_tracks, expected_tracks = excluded.expected_tracks,
	 library_id = excluded.library_id, release_ids = excluded.release_ids, query_route = excluded.query_route, release_id = excluded.release_id
	 WHERE album_confirmations.arr_generation <> excluded.arr_generation OR album_confirmations.server_revision <> excluded.server_revision`,
		check.ConnectionID, check.ReleaseGroupID, check.ServerID, check.ArrGeneration, check.ServerRevision, check.ArtistID,
		check.ArtistName, albumTitle(check), at.UTC().Format(time.RFC3339Nano), observed, expected, match.LibraryID, releaseIDs, match.QueryRoute, match.ReleaseID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE album_confirmations SET library_id = NULLIF(?, ''), release_ids = ?, query_route = ?, release_id = ?,
	 artist_id = COALESCE(NULLIF(?, ''), artist_id), artist_name = COALESCE(NULLIF(?, ''), artist_name), title = COALESCE(NULLIF(?, ''), title)
	 WHERE connection_id = ? AND release_group = ? AND server_id = ? AND arr_generation = ? AND server_revision = ?`,
		match.LibraryID, releaseIDs, match.QueryRoute, match.ReleaseID, check.ArtistID, check.ArtistName, albumTitle(check), check.ConnectionID, check.ReleaseGroupID, check.ServerID, check.ArrGeneration, check.ServerRevision); err != nil {
		return err
	}
	if match.LibraryID != "" {
		observation := PlexGUID{LibraryID: match.LibraryID, Identity: "mbid:" + check.ReleaseGroupID, GUID: match.GUID}
		if err := recordPlexGUIDs(ctx, tx, check.ServerID, []PlexGUID{observation}, at); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// AlbumConfirmations returns current-generation and current-revision evidence
// for albums whose first Plex confirmation may be after since. It excludes earlier
// UTC seconds; callers must compare each album's earliest confirmation exactly.
func (s *Store) AlbumConfirmations(ctx context.Context, since time.Time) ([]AlbumConfirmation, error) {
	return albumConfirmations(ctx, s.db, since)
}

// AlbumConfirmations reads candidate Plex album arrivals in this snapshot.
func (r *RequestSnapshot) AlbumConfirmations(ctx context.Context, since time.Time) ([]AlbumConfirmation, error) {
	return albumConfirmations(ctx, r.tx, since)
}

func albumConfirmations(ctx context.Context, db queryer, since time.Time) ([]AlbumConfirmation, error) {
	floor := since.UTC().Format("2006-01-02T15:04:05")
	return readAlbums(ctx, db, `a.confirmed_at >= ? AND NOT EXISTS (SELECT 1 FROM album_confirmations o
 JOIN connections ol ON ol.id = o.connection_id AND ol.arr_generation = o.arr_generation AND ol.kind = 'lidarr'
 JOIN connections om ON om.id = o.server_id AND om.revision = o.server_revision AND om.kind = 'plex'
 WHERE o.connection_id = a.connection_id AND o.release_group = a.release_group AND o.confirmed_at < ?)`, floor, floor)
}

// ArtistConfirmations returns the current album receipts for one artist on one Lidarr.
func (s *Store) ArtistConfirmations(ctx context.Context, source, artist string) ([]AlbumConfirmation, error) {
	return readAlbums(ctx, s.db, "a.connection_id=? AND lower(a.artist_id)=?", source, strings.ToLower(artist))
}

func readAlbums(ctx context.Context, db queryer, where string, args ...any) ([]AlbumConfirmation, error) {
	rows, err := db.QueryContext(ctx, `SELECT a.connection_id, a.release_group, a.server_id, a.arr_generation, a.server_revision,
	 a.artist_id, a.artist_name, a.title, a.confirmed_at, a.observed_tracks, a.expected_tracks, COALESCE(a.library_id, ''), a.query_route, a.release_id FROM album_confirmations a
	 JOIN connections l ON l.id = a.connection_id AND l.arr_generation = a.arr_generation
	 JOIN connections m ON m.id = a.server_id AND m.revision = a.server_revision
	 WHERE `+where+`
 ORDER BY a.confirmed_at, a.connection_id, a.release_group, a.server_id`, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var confirmations []AlbumConfirmation
	for rows.Next() {
		var c AlbumConfirmation
		var at string
		if err := rows.Scan(&c.ConnectionID, &c.ReleaseGroupID, &c.ServerID, &c.ArrGeneration, &c.ServerRevision,
			&c.ArtistID, &c.ArtistName, &c.Title, &at, &c.ObservedTracks, &c.ExpectedTracks, &c.LibraryID, &c.QueryRoute, &c.ReleaseID); err != nil {
			return nil, err
		}
		if c.ConfirmedAt, err = time.Parse(time.RFC3339Nano, at); err != nil {
			return nil, err
		}
		confirmations = append(confirmations, c)
	}
	return confirmations, rows.Err()
}

func albumImportCurrent(ctx context.Context, tx *sql.Tx, check AlbumCheck) (bool, error) {
	rows, err := tx.QueryContext(ctx, `SELECT event_key, title_key, event_type, occurred_at, payload FROM arr_events
 WHERE connection_id = ? AND lidarr_album = ?
 UNION ALL SELECT event_key, title_key, event_type, occurred_at, payload FROM arr_events
 WHERE connection_id = ? AND lidarr_artist = ?`,
		check.ConnectionID, check.ReleaseGroupID, check.ConnectionID, check.ArtistID)
	if err != nil {
		return false, err
	}
	defer func() { _ = rows.Close() }()
	var latest, deleted time.Time
	var importID string
	for rows.Next() {
		var key, folder, eventType, occurred, payload string
		if err := rows.Scan(&key, &folder, &eventType, &occurred, &payload); err != nil {
			return false, err
		}
		var imported lidarrImport
		if json.Unmarshal([]byte(payload), &imported) != nil || key != lidarrEventKey(check.ArrGeneration, eventType, folder, imported.Album.MBId) {
			continue
		}
		at, err := time.Parse(time.RFC3339Nano, occurred)
		if err != nil {
			return false, err
		}
		if eventType != "Download" {
			if at.After(deleted) {
				deleted = at
			}
			continue
		}
		id := albumImportID(check.ConnectionID, check.ArrGeneration, occurred, payload)
		if at.After(latest) {
			latest, importID = at, id
		} else if at.Equal(latest) && importID != id {
			importID = ""
		}
	}
	return importID == check.ImportID && latest.After(deleted), rows.Err()
}

func albumImportID(connectionID string, generation int64, occurred, payload string) string {
	digest := sha256.Sum256([]byte(connectionID + "\x00" + strconv.FormatInt(generation, 10) + "\x00" + occurred + "\x00" + payload))
	return hex.EncodeToString(digest[:])
}

func albumTitle(check AlbumCheck) string {
	if strings.TrimSpace(check.Title) != "" {
		return check.Title
	}
	return check.Expected.Title
}

// AlbumDailyCheckAfter schedules an album read after the next 05:00 scan boundary
// in the configured time zone, using the same boundary as removal confirmation.
func (s *Store) AlbumDailyCheckAfter(now time.Time) time.Time {
	return s.dailyScanAfter(now).Add(time.Nanosecond)
}

// AlbumLink reads the saved names and library for a live native-link lookup.
// Connection edits do not invalidate navigation; the caller checks the current
// server and selected library. Lidarr replacements still invalidate its identity.
func (s *Store) AlbumLink(ctx context.Context, serverID, connectionID, releaseGroup string) (AlbumConfirmation, AlbumScope, error) {
	var album AlbumConfirmation
	var scope AlbumScope
	var releaseIDs string
	err := s.db.QueryRowContext(ctx, `SELECT a.release_group, a.title, a.artist_name, COALESCE(a.library_id, ''), COALESCE(a.release_ids, ''), a.query_route, a.release_id
 FROM album_confirmations a JOIN connections l ON l.id = a.connection_id AND l.kind = 'lidarr' AND l.arr_generation = a.arr_generation
 WHERE a.server_id = ? AND a.connection_id = ? AND a.release_group = ?`, serverID, connectionID, releaseGroup).
		Scan(&album.ReleaseGroupID, &album.Title, &album.ArtistName, &album.LibraryID, &releaseIDs, &album.QueryRoute, &album.ReleaseID)
	if err != nil {
		return album, scope, err
	}
	if releaseIDs != "" {
		err = json.Unmarshal([]byte(releaseIDs), &scope.ReleaseIDs)
	}
	return album, scope, err
}

func currentAlbumConnections(ctx context.Context, tx *sql.Tx, check AlbumCheck) error {
	var stale bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM connections WHERE
 (id = ? AND revision = ? AND credential_revision <> ?) OR
 (id = ? AND arr_generation = ? AND credential_revision <> ?))`,
		check.ServerID, check.ServerRevision, check.ServerCredentialRevision,
		check.ConnectionID, check.ArrGeneration, check.SourceCredentialRevision).Scan(&stale)
	if err != nil {
		return err
	}
	if stale {
		return ErrConnectionChanged
	}
	return nil
}
