// SPDX-License-Identifier: GPL-2.0-or-later

package store

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

// Play is an ended stream or a native observation through EndedAt. Nil means unknown.
type Play struct {
	ID                   int64    `json:"id"`
	ServerKind           string   `json:"serverKind"`
	ServerID             string   `json:"serverId"`
	NativeID             string   `json:"nativeId"`
	Source               string   `json:"source"`
	ViewerID             int64    `json:"viewerId"`
	MediaType            *string  `json:"mediaType"`
	TMDBID               *int64   `json:"tmdbId"`
	TVDBID               *int64   `json:"tvdbId"`
	SeasonNumber         *int64   `json:"seasonNumber"`
	EpisodeNumber        *int64   `json:"episodeNumber"`
	MusicBrainzID        *string  `json:"musicBrainzId"`
	PlexGUID             *string  `json:"plexGuid"`
	LibraryID            *string  `json:"libraryId"`
	LibraryName          *string  `json:"libraryName"`
	NativeItemID         *string  `json:"nativeItemId"`
	Title                *string  `json:"title"`
	SeriesTitle          *string  `json:"seriesTitle"`
	StartedAt            string   `json:"startedAt"`
	EndedAt              string   `json:"endedAt"`
	Measured             *bool    `json:"measured"`
	WatchedSeconds       *float64 `json:"watchedSeconds"`
	PausedSeconds        *float64 `json:"pausedSeconds"`
	DurationSeconds      *float64 `json:"durationSeconds"`
	StartPositionSeconds *float64 `json:"startPositionSeconds"`
	EndPositionSeconds   *float64 `json:"endPositionSeconds"`
	Completed            *bool    `json:"completed"`
	PlayMethod           *string  `json:"playMethod"`
	Player               *string  `json:"player"`
	Platform             *string  `json:"platform"`
	ClientIP             *string  `json:"clientIp"`
	StreamLocation       *string  `json:"streamLocation"`
	ViewerName           string   `json:"viewerName"`
}

// Viewer identifies one account or profile within a media server installation.
type Viewer struct {
	NativeID string
	Name     string
}

// ViewerPlay supplies a play and the native viewer identity used to upsert it.
type ViewerPlay struct {
	Viewer Viewer
	Play   Play
}

// WatchSync keeps committed progress separately from completed backfill state.
type WatchSync struct {
	ConnectionID string
	ServerID     *string
	Cursor       *string
	BackfilledAt *string
	LastStatus   string
	LastError    *string
	UpdatedAt    string
}

// WatchTimeFormat normalizes UTC instants to fixed precision for database ordering.
const WatchTimeFormat = "2006-01-02T15:04:05.000000000Z"

func watchConnection(ctx context.Context, tx *sql.Tx, c Connection) error {
	var revision, credentialRevision string
	err := tx.QueryRowContext(ctx, `SELECT revision, credential_revision FROM connections WHERE id=?`, c.ID).Scan(&revision, &credentialRevision)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && (revision != c.Revision || credentialRevision != c.CredentialRevision)) {
		return ErrConnectionChanged
	}
	return err
}

// WatchSync returns empty progress when a connection has never synced.
func (s *Store) WatchSync(ctx context.Context, id string) (WatchSync, error) {
	state := WatchSync{ConnectionID: id}
	err := s.db.QueryRowContext(ctx, `SELECT server_id, cursor, backfilled_at, last_status, last_error, updated_at FROM watch_sync WHERE connection_id=?`, id).Scan(&state.ServerID, &state.Cursor, &state.BackfilledAt, &state.LastStatus, &state.LastError, &state.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return state, nil
	}
	return state, err
}

// BeginWatchSync resets progress for a different installation without deleting plays.
func (s *Store) BeginWatchSync(ctx context.Context, c Connection, serverID string) (err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer rollbackConnection(tx, &err)
	if _, err := s.recording(ctx, tx, c); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO watch_sync(connection_id,server_id,last_status,updated_at) VALUES(?,?,?,?)
 ON CONFLICT(connection_id) DO UPDATE SET server_id=excluded.server_id, cursor=NULL, backfilled_at=NULL, last_status=excluded.last_status, last_error=NULL, updated_at=excluded.updated_at
 WHERE watch_sync.server_id IS NOT excluded.server_id`, c.ID, serverID, "Syncing", s.now().UTC().Format(WatchTimeFormat))
	if err != nil {
		return err
	}
	return tx.Commit()
}

// SaveWatchStatus updates diagnostics only while the connection snapshot is current.
func (s *Store) SaveWatchStatus(ctx context.Context, c Connection, status string, failure *string) (err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer rollbackConnection(tx, &err)
	if _, err := s.recording(ctx, tx, c); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO watch_sync(connection_id,last_status,last_error,updated_at) VALUES(?,?,?,?)
 ON CONFLICT(connection_id) DO UPDATE SET last_status=excluded.last_status,last_error=excluded.last_error,updated_at=excluded.updated_at`, c.ID, status, failure, s.now().UTC().Format(WatchTimeFormat))
	if err != nil {
		return err
	}
	return tx.Commit()
}

// SaveWatchPage commits a page and its cursor together, rejecting replaced connections.
// Incomplete backfills retain their plays but must restart from the first page.
func (s *Store) SaveWatchPage(ctx context.Context, c Connection, serverID string, plays []ViewerPlay, cursor *string, complete bool) (err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer rollbackConnection(tx, &err)
	rt, err := s.recording(ctx, tx, c)
	if err != nil {
		return err
	}
	if rt.Chosen {
		plays = slices.DeleteFunc(slices.Clone(plays), func(entry ViewerPlay) bool { return !recordedPlay(rt, c.ID, entry.Play) })
	}
	if err := saveWatchPlays(ctx, tx, c, serverID, plays); err != nil {
		return err
	}

	now := s.now().UTC().Format(WatchTimeFormat)
	var backfilled *string
	if complete {
		backfilled = &now
	}
	_, err = tx.ExecContext(ctx, `UPDATE watch_sync SET cursor=CASE WHEN ? OR backfilled_at IS NULL THEN CASE WHEN cursor IS NULL OR cursor<? THEN ? ELSE cursor END ELSE cursor END,
 backfilled_at=COALESCE(backfilled_at,?), last_status=?,last_error=NULL,updated_at=? WHERE connection_id=? AND server_id=?`, complete, cursor, cursor, backfilled, "Syncing", now, c.ID, serverID)
	if err != nil {
		return err
	}
	return tx.Commit()
}

func saveWatchPlays(ctx context.Context, tx *sql.Tx, c Connection, serverID string, plays []ViewerPlay) (err error) {
	viewer, err := tx.PrepareContext(ctx, `INSERT INTO watch_viewers(server_kind,server_id,native_id,name,first_seen_at,last_seen_at,person_id) VALUES(?,?,?,?,?,?,
 (SELECT p.id FROM linked_viewers lv JOIN linked_accounts la ON la.id=lv.account_id JOIN watch_people p ON p.user_id=la.user_id WHERE lv.server_kind=? AND lv.server_id=? AND lv.native_id=?))
 ON CONFLICT(server_kind,server_id,native_id) DO UPDATE SET
 name=CASE WHEN ? AND excluded.last_seen_at>=watch_viewers.last_seen_at THEN excluded.name ELSE watch_viewers.name END,
 first_seen_at=CASE WHEN excluded.first_seen_at<watch_viewers.first_seen_at THEN excluded.first_seen_at ELSE watch_viewers.first_seen_at END, last_seen_at=CASE WHEN ? AND excluded.last_seen_at>watch_viewers.last_seen_at THEN excluded.last_seen_at ELSE watch_viewers.last_seen_at END RETURNING id`)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, viewer.Close()) }()
	play, err := tx.PrepareContext(ctx, `INSERT INTO watch_plays(server_kind, server_id, native_id, source, viewer_id, media_type, tmdb_id, tvdb_id, season_number, episode_number, musicbrainz_id, plex_guid, native_item_id, title, series_title, started_at, ended_at, started_unix, ended_unix, measured, watched_seconds, paused_seconds, duration_seconds, start_position_seconds, end_position_seconds, completed, play_method, player, platform, client_ip, stream_location, library_id, library_name) VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
 ON CONFLICT(server_kind,server_id,native_id) DO UPDATE SET source=excluded.source, viewer_id=excluded.viewer_id,
 library_id=COALESCE(excluded.library_id,watch_plays.library_id),
 library_name=CASE WHEN excluded.library_id<>watch_plays.library_id THEN excluded.library_name
                   ELSE COALESCE(excluded.library_name,watch_plays.library_name) END,
 media_type=CASE WHEN watch_plays.source='tautulli' AND excluded.source='tautulli' THEN COALESCE(excluded.media_type,watch_plays.media_type) ELSE excluded.media_type END, tmdb_id=CASE WHEN watch_plays.source='tautulli' AND excluded.source='tautulli' THEN COALESCE(excluded.tmdb_id,watch_plays.tmdb_id) ELSE excluded.tmdb_id END, tvdb_id=CASE WHEN watch_plays.source='tautulli' AND excluded.source='tautulli' THEN COALESCE(excluded.tvdb_id,watch_plays.tvdb_id) ELSE excluded.tvdb_id END, season_number=CASE WHEN watch_plays.source='tautulli' AND excluded.source='tautulli' THEN COALESCE(excluded.season_number,watch_plays.season_number) ELSE excluded.season_number END, episode_number=CASE WHEN watch_plays.source='tautulli' AND excluded.source='tautulli' THEN COALESCE(excluded.episode_number,watch_plays.episode_number) ELSE excluded.episode_number END, musicbrainz_id=CASE WHEN watch_plays.source='tautulli' AND excluded.source='tautulli' THEN COALESCE(excluded.musicbrainz_id,watch_plays.musicbrainz_id) ELSE excluded.musicbrainz_id END, plex_guid=CASE WHEN watch_plays.source='tautulli' AND excluded.source='tautulli' THEN COALESCE(excluded.plex_guid,watch_plays.plex_guid) ELSE excluded.plex_guid END, native_item_id=CASE WHEN watch_plays.source='tautulli' AND excluded.source='tautulli' THEN COALESCE(excluded.native_item_id,watch_plays.native_item_id) ELSE excluded.native_item_id END, title=CASE WHEN watch_plays.source='tautulli' AND excluded.source='tautulli' THEN COALESCE(excluded.title,watch_plays.title) ELSE excluded.title END, series_title=CASE WHEN watch_plays.source='tautulli' AND excluded.source='tautulli' THEN COALESCE(excluded.series_title,watch_plays.series_title) ELSE excluded.series_title END, started_at=excluded.started_at, ended_at=excluded.ended_at, started_unix=excluded.started_unix, ended_unix=excluded.ended_unix, measured=CASE WHEN watch_plays.source='tautulli' AND excluded.source='tautulli' THEN COALESCE(excluded.measured,watch_plays.measured) ELSE excluded.measured END, watched_seconds=CASE WHEN watch_plays.source='tautulli' AND excluded.source='tautulli' THEN COALESCE(excluded.watched_seconds,watch_plays.watched_seconds) ELSE excluded.watched_seconds END, paused_seconds=CASE WHEN watch_plays.source='tautulli' AND excluded.source='tautulli' THEN COALESCE(excluded.paused_seconds,watch_plays.paused_seconds) ELSE excluded.paused_seconds END, duration_seconds=CASE WHEN watch_plays.source='tautulli' AND excluded.source='tautulli' THEN COALESCE(excluded.duration_seconds,watch_plays.duration_seconds) ELSE excluded.duration_seconds END, start_position_seconds=CASE WHEN watch_plays.source='tautulli' AND excluded.source='tautulli' THEN COALESCE(excluded.start_position_seconds,watch_plays.start_position_seconds) ELSE excluded.start_position_seconds END, end_position_seconds=CASE WHEN watch_plays.source='tautulli' AND excluded.source='tautulli' THEN COALESCE(excluded.end_position_seconds,watch_plays.end_position_seconds) ELSE excluded.end_position_seconds END, completed=CASE WHEN watch_plays.source='tautulli' AND excluded.source='tautulli' THEN COALESCE(excluded.completed,watch_plays.completed) ELSE excluded.completed END, play_method=CASE WHEN watch_plays.source='tautulli' AND excluded.source='tautulli' THEN COALESCE(excluded.play_method,watch_plays.play_method) ELSE excluded.play_method END, player=CASE WHEN watch_plays.source='tautulli' AND excluded.source='tautulli' THEN COALESCE(excluded.player,watch_plays.player) ELSE excluded.player END, platform=CASE WHEN watch_plays.source='tautulli' AND excluded.source='tautulli' THEN COALESCE(excluded.platform,watch_plays.platform) ELSE excluded.platform END, client_ip=CASE WHEN watch_plays.source='tautulli' AND excluded.source='tautulli' THEN COALESCE(excluded.client_ip,watch_plays.client_ip) ELSE excluded.client_ip END, stream_location=CASE WHEN watch_plays.source='tautulli' AND excluded.source='tautulli' THEN COALESCE(excluded.stream_location,watch_plays.stream_location) ELSE excluded.stream_location END`)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, play.Close()) }()
	title, err := tx.PrepareContext(ctx, `INSERT INTO watch_titles(name) VALUES(LOWER(?)) ON CONFLICT(name) DO NOTHING`)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, title.Close()) }()

	type pageViewer struct {
		NativeID    string
		Name        string
		FirstSeenAt string
		LastSeenAt  string
		ID          int64
	}
	viewers := make(map[string]*pageViewer)
	for _, entry := range plays {
		p := entry.Play
		if p.ServerID != serverID || p.ServerKind != c.Kind {
			return ErrConnectionChanged
		}
		v := viewers[entry.Viewer.NativeID]
		if v == nil {
			v = &pageViewer{NativeID: entry.Viewer.NativeID, Name: entry.Viewer.Name, FirstSeenAt: p.StartedAt, LastSeenAt: p.EndedAt}
			viewers[v.NativeID] = v
		}
		if p.StartedAt < v.FirstSeenAt {
			v.FirstSeenAt = p.StartedAt
		}
		if p.EndedAt >= v.LastSeenAt {
			v.LastSeenAt = p.EndedAt
			v.Name = entry.Viewer.Name
		}
	}
	for _, v := range viewers {
		if plays[0].Play.Source == "tautulli" {
			v.LastSeenAt = time.Time{}.UTC().Format(WatchTimeFormat)
		}
		if err := viewer.QueryRowContext(ctx, c.Kind, serverID, v.NativeID, v.Name, v.FirstSeenAt, v.LastSeenAt, c.Kind, serverID, v.NativeID, plays[0].Play.Source != "tautulli", plays[0].Play.Source != "tautulli").Scan(&v.ID); err != nil {
			return err
		}
	}
	for _, entry := range plays {
		p := entry.Play
		p.ViewerID = viewers[entry.Viewer.NativeID].ID
		if _, err := play.ExecContext(ctx, p.ServerKind, p.ServerID, p.NativeID, p.Source, p.ViewerID, p.MediaType, p.TMDBID, p.TVDBID, p.SeasonNumber, p.EpisodeNumber, p.MusicBrainzID, p.PlexGUID, p.NativeItemID, p.Title, p.SeriesTitle, p.StartedAt, p.EndedAt, unixSeconds(p.StartedAt), unixSeconds(p.EndedAt), p.Measured, p.WatchedSeconds, p.PausedSeconds, p.DurationSeconds, p.StartPositionSeconds, p.EndPositionSeconds, p.Completed, p.PlayMethod, p.Player, p.Platform, p.ClientIP, p.StreamLocation, p.LibraryID, p.LibraryName); err != nil {
			return err
		}
	}
	names := map[string]bool{}
	for _, entry := range plays {
		for _, name := range []*string{entry.Play.Title, entry.Play.SeriesTitle} {
			if name == nil || names[*name] {
				continue
			}
			names[*name] = true
			if _, err := title.ExecContext(ctx, *name); err != nil {
				return err
			}
		}
	}
	return nil
}

// PlayBefore is an exclusive boundary in the descending time and ID ordering.
type PlayBefore struct {
	EndedAt string `json:"endedAt"`
	ID      int64  `json:"id"`
}

// ShortPlaySeconds is the watched time under which a video play is short and hidden by default.
const ShortPlaySeconds = 120

// PlayTitle selects plays of one title: a movie by TMDB ID, a series by TVDB ID or an artist by name.
type PlayTitle struct {
	Kind   string // "movie", "series" or "artist"
	ID     int64  // TMDB ID for a movie, TVDB ID for a series
	Artist string // the artist name track plays carry
}

// PlayFilter narrows plays. Zero fields match every play; EndedTo is exclusive.
type PlayFilter struct {
	ViewerID   int64
	PersonID   int64
	ServerKind string
	MediaType  string
	EndedFrom  string
	EndedTo    string
	Title      *PlayTitle
	Search     string
	ShowShort  bool
	// matches holds every play a resolved search matched, or nil while the search is unresolved.
	matches []searchMatch
}

// searchMatch is a play a resolved title search matched.
type searchMatch struct {
	id      int64
	endedAt string
	short   bool
}

// searchMatchLimit is the most plays ResolveSearch keeps. A search that matches more is common
// enough that testing plays newest first soon fills a page.
const searchMatchLimit = 5000

// shortTerms match a video play known to be under ShortPlaySeconds; music and unknown times never do.
// Counting with these plain terms lets watch_plays_short answer from the index.
const shortTerms = `p.media_type IN ('movie','episode','other') AND p.watched_seconds < 120`

// shortPlay is shortTerms as a boolean that is never NULL.
const shortPlay = `COALESCE(` + shortTerms + `, FALSE)`

func (f PlayFilter) where(includeShort bool) (string, []any) {
	clauses := []string{eligiblePlay}
	var args []any
	add := func(clause string, values ...any) {
		clauses = append(clauses, clause)
		args = append(args, values...)
	}
	if f.ViewerID != 0 {
		add(`p.viewer_id=?`, f.ViewerID)
	}
	if f.PersonID != 0 {
		add(`p.viewer_id IN (SELECT id FROM watch_viewers WHERE person_id=?)`, f.PersonID)
	}
	if f.ServerKind != "" {
		add(`p.server_kind=?`, f.ServerKind)
	}
	if f.MediaType != "" {
		add(`p.media_type=?`, f.MediaType)
	}
	if f.EndedFrom != "" {
		add(`p.ended_at>=?`, f.EndedFrom)
	}
	if f.EndedTo != "" {
		add(`p.ended_at<?`, f.EndedTo)
	}
	if f.Title != nil {
		switch f.Title.Kind {
		case "movie":
			add(`p.tmdb_id=? AND p.media_type='movie'`, f.Title.ID)
		case "series":
			add(`p.tvdb_id=? AND p.media_type='episode'`, f.Title.ID)
		case "artist":
			// Matches watch_plays_track_artist, as the artist page's plays do.
			add(`p.media_type='track' AND lower(p.series_title)=lower(?)`, f.Title.Artist)
		}
	}
	if f.Search != "" {
		// SQLite's LOWER folds ASCII letters only, so there a non-ASCII search matches its exact
		// case; Postgres folds Unicode. watch_plays_titles stores the lowered titles,
		// so a full-history scan need not recompute them.
		pattern := searchPattern(f.Search)
		add(`(LOWER(p.title) LIKE LOWER(?) ESCAPE '\' OR LOWER(p.series_title) LIKE LOWER(?) ESCAPE '\')`, pattern, pattern)
	}
	if !f.ShowShort && !includeShort {
		add(`NOT ` + shortPlay)
	}
	return ` WHERE ` + strings.Join(clauses, " AND "), args
}

func searchPattern(search string) string {
	return "%" + strings.NewReplacer(`\`, `\\`, "%", `\%`, "_", `\_`).Replace(search) + "%"
}

// idsIn selects the given plays, or none.
func idsIn(ids []int64) (string, []any) {
	if len(ids) == 0 {
		return ` WHERE FALSE`, nil
	}
	args := make([]any, len(ids))
	for i, id := range ids {
		args[i] = id
	}
	return ` WHERE p.id IN (` + strings.Repeat("?,", len(ids)-1) + `?)`, args
}

const playViewerName = `CASE WHEN pp.user_id IS NULL THEN v.name ELSE pp.name END`

const playColumns = `p.id, p.server_kind, p.server_id, p.native_id, p.source, p.viewer_id, p.media_type, p.tmdb_id, p.tvdb_id, p.season_number, p.episode_number, p.musicbrainz_id, p.plex_guid, p.native_item_id, p.title, p.series_title, p.started_at, p.ended_at, p.measured, p.watched_seconds, p.paused_seconds, p.duration_seconds, p.start_position_seconds, p.end_position_seconds, p.completed, p.play_method, p.player, p.platform, p.client_ip, p.stream_location, p.library_id, p.library_name, ` + playViewerName

const playViewerJoin = ` JOIN watch_viewers v ON v.id=p.viewer_id
 LEFT JOIN watch_people pp ON pp.id=v.person_id`

// Plays reads retained plays with current viewer names, without contacting media servers.
func (s *Store) Plays(ctx context.Context, limit int, before *PlayBefore) ([]Play, error) {
	return s.readPlays(ctx, " WHERE TRUE", nil, limit, before)
}

// FilteredPlays reads matching plays newest first. A cursor stays stable while newer plays arrive.
func (s *Store) FilteredPlays(ctx context.Context, filter PlayFilter, limit int, before *PlayBefore) ([]Play, error) {
	if filter.PersonID != 0 && filter.matches == nil {
		return s.personPlays(ctx, filter, limit, before)
	}
	where, args := filter.where(false)
	if filter.matches != nil {
		var page []int64
		for _, m := range filter.shown() {
			if len(page) == limit {
				break
			}
			if before == nil || m.endedAt < before.EndedAt || (m.endedAt == before.EndedAt && m.id < before.ID) {
				page = append(page, m.id)
			}
		}
		where, args = idsIn(page)
		where += " AND " + eligiblePlay
	}
	return s.readPlays(ctx, where, args, limit, before)
}

func (s *Store) readPlays(ctx context.Context, where string, args []any, limit int, before *PlayBefore) (_ []Play, err error) {
	if before != nil {
		where += ` AND (p.ended_at<? OR (p.ended_at=? AND p.id<?))`
		args = append(args, before.EndedAt, before.EndedAt, before.ID)
	}
	args = append(args, limit)
	rows, err := s.db.QueryContext(ctx, `SELECT `+playColumns+` FROM watch_plays p`+playViewerJoin+where+` ORDER BY p.ended_at DESC,p.id DESC LIMIT ?`, args...) //nolint:gosec // where joins constant fragments; every value is a bound argument.
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, rows.Close()) }()
	plays := []Play{}
	for rows.Next() {
		var p Play
		if err := rows.Scan(&p.ID, &p.ServerKind, &p.ServerID, &p.NativeID, &p.Source, &p.ViewerID, &p.MediaType, &p.TMDBID, &p.TVDBID, &p.SeasonNumber, &p.EpisodeNumber, &p.MusicBrainzID, &p.PlexGUID, &p.NativeItemID, &p.Title, &p.SeriesTitle, &p.StartedAt, &p.EndedAt, &p.Measured, &p.WatchedSeconds, &p.PausedSeconds, &p.DurationSeconds, &p.StartPositionSeconds, &p.EndPositionSeconds, &p.Completed, &p.PlayMethod, &p.Player, &p.Platform, &p.ClientIP, &p.StreamLocation, &p.LibraryID, &p.LibraryName, &p.ViewerName); err != nil {
			return nil, err
		}
		plays = append(plays, p)
	}
	return plays, rows.Err()
}

// personPlays reads a page of each of the person's viewers and keeps the newest. Each viewer's
// page walks its own newest-first index and stops at the limit, where one query over all of
// them would read and sort every play the person has before the cursor.
func (s *Store) personPlays(ctx context.Context, filter PlayFilter, limit int, before *PlayBefore) ([]Play, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id FROM watch_viewers WHERE person_id = ?`, filter.PersonID)
	if err != nil {
		return nil, err
	}
	var viewers []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, errors.Join(err, rows.Close())
		}
		viewers = append(viewers, id)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, err
	}
	plays := []Play{}
	for _, viewer := range viewers {
		one := filter
		one.PersonID, one.ViewerID = 0, viewer
		page, err := s.FilteredPlays(ctx, one, limit, before)
		if err != nil {
			return nil, err
		}
		plays = append(plays, page...)
	}
	slices.SortFunc(plays, func(a, b Play) int {
		return cmp.Or(cmp.Compare(b.EndedAt, a.EndedAt), cmp.Compare(b.ID, a.ID))
	})
	return plays[:min(len(plays), limit)], nil
}

// listMissingTitles adds to watch_titles any play title it lacks. A binary older than the
// table writes plays without listing their titles, and after a rollback and upgrade the
// migration's backfill does not run again, so every start lists what was missed.
func (s *Store) listMissingTitles(ctx context.Context) error {
	if _, err := s.db.ExecContext(ctx, `INSERT INTO watch_titles(name)
SELECT t.name FROM (
	SELECT LOWER(title) AS name FROM watch_plays WHERE title IS NOT NULL
	UNION
	SELECT LOWER(series_title) FROM watch_plays WHERE series_title IS NOT NULL
) t WHERE NOT EXISTS (SELECT 1 FROM watch_titles n WHERE n.name = t.name)`); err != nil {
		return fmt.Errorf("list play titles: %w", err)
	}
	return nil
}

func unixSeconds(value string) *int64 {
	at, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		return nil
	}
	return new(at.Unix())
}

func (s *Store) syncPlayTimes(ctx context.Context) (err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("sync play times: %w", err)
	}
	defer rollbackConnection(tx, &err)
	var changed []any
	for after := int64(0); ; {
		batch, err := storedPlayTimes(ctx, tx, after)
		if err != nil {
			return fmt.Errorf("sync play times: %w", err)
		}
		if len(batch) == 0 {
			break
		}
		for _, p := range batch {
			started, ended := unixSeconds(p.started), unixSeconds(p.ended)
			if !sameUnix(started, p.startedUnix) || !sameUnix(ended, p.endedUnix) {
				changed = append(changed, p.id, started, ended)
			}
		}
		after = batch[len(batch)-1].id
	}
	if len(changed) > 0 {
		if err := updatePlayTimes(ctx, tx, changed); err != nil {
			return fmt.Errorf("sync play times: %w", err)
		}
	}
	return tx.Commit()
}

func updatePlayTimes(ctx context.Context, tx *sql.Tx, changed []any) (err error) {
	update, err := tx.PrepareContext(ctx, `UPDATE watch_plays SET started_unix = ?, ended_unix = ? WHERE id = ?`)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, update.Close()) }()
	for play := range slices.Chunk(changed, 3) {
		if _, err := update.ExecContext(ctx, play[1], play[2], play[0]); err != nil {
			return err
		}
	}
	return nil
}

func sameUnix(a, b *int64) bool {
	return (a == nil && b == nil) || (a != nil && b != nil && *a == *b)
}

type storedTimes struct {
	id                     int64
	started, ended         string
	startedUnix, endedUnix *int64
}

func storedPlayTimes(ctx context.Context, tx *sql.Tx, after int64) (_ []storedTimes, err error) {
	rows, err := tx.QueryContext(ctx, `SELECT id, started_at, ended_at, started_unix, ended_unix FROM watch_plays WHERE id > ? ORDER BY id LIMIT 5000`, after)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, rows.Close()) }()
	var batch []storedTimes
	for rows.Next() {
		var p storedTimes
		if err := rows.Scan(&p.id, &p.started, &p.ended, &p.startedUnix, &p.endedUnix); err != nil {
			return nil, err
		}
		batch = append(batch, p)
	}
	return batch, rows.Err()
}

// ResolveSearch matches a title search against watch_titles, the distinct lowered titles,
// and reads only those titles' plays. When they number at most searchMatchLimit, the page,
// count and day totals come from them; a more common search tests plays as before.
func (s *Store) ResolveSearch(ctx context.Context, filter *PlayFilter) (err error) {
	if filter.Search == "" {
		return nil
	}
	pattern := searchPattern(filter.Search)
	// CROSS JOIN keeps watch_titles outside, so each name reads its plays through a lowered-title index.
	byName := func(column string) string {
		return `SELECT p.id FROM watch_titles n CROSS JOIN watch_plays p WHERE n.name LIKE LOWER(?) ESCAPE '\' AND LOWER(p.` + column + `)=LOWER(n.name)`
	}
	rows, err := s.db.QueryContext(ctx, byName("title")+` UNION ALL `+byName("series_title")+` LIMIT ?`, pattern, pattern, searchMatchLimit+1)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, rows.Close()) }()
	// A play whose title and series both match reads twice, so this may stop short of the limit.
	var ids []int64
	seen := map[int64]bool{}
	read := 0
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return err
		}
		read++
		if !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if read > searchMatchLimit {
		return nil
	}
	// The other filters apply to the matched plays by ID, so no index of theirs competes with the name lookup.
	plain := *filter
	plain.Search, plain.ShowShort = "", true
	where, args := plain.where(true)
	in, idArgs := idsIn(ids)
	in += " AND " + strings.TrimPrefix(where, " WHERE ")
	matched, err := s.db.QueryContext(ctx, `SELECT p.id, p.ended_at, `+shortPlay+` FROM watch_plays p`+in, append(idArgs, args...)...) //nolint:gosec // in joins constant fragments; every value is a bound argument.
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, matched.Close()) }()
	matches := []searchMatch{}
	for matched.Next() {
		var m searchMatch
		if err := matched.Scan(&m.id, &m.endedAt, &m.short); err != nil {
			return err
		}
		matches = append(matches, m)
	}
	if err := matched.Err(); err != nil {
		return err
	}
	slices.SortFunc(matches, func(a, b searchMatch) int {
		return cmp.Or(cmp.Compare(b.endedAt, a.endedAt), cmp.Compare(b.id, a.id))
	})
	filter.matches = matches
	return nil
}

// shown is the resolved matches the filter shows, newest first.
func (f PlayFilter) shown() []searchMatch {
	if f.ShowShort {
		return f.matches
	}
	shown := make([]searchMatch, 0, len(f.matches))
	for _, m := range f.matches {
		if !m.short {
			shown = append(shown, m)
		}
	}
	return shown
}

// PlayCount counts matching plays and, separately, the short video plays the filter hides or shows.
// Both counts read one snapshot, so a play committed meanwhile cannot make the total negative.
func (s *Store) PlayCount(ctx context.Context, filter PlayFilter) (total, short int, err error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return 0, 0, err
	}
	defer func() { err = errors.Join(err, tx.Rollback()) }()
	where, args := filter.where(true)
	if filter.matches != nil {
		ids := make([]int64, len(filter.matches))
		for i, match := range filter.matches {
			ids[i] = match.id
		}
		where, args = idsIn(ids)
		where += " AND " + eligiblePlay
	}
	if err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM watch_plays p`+where, args...).Scan(&total); err != nil { //nolint:gosec // where joins constant fragments; every value is a bound argument.
		return 0, 0, err
	}
	where += ` AND ` + shortTerms
	if err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM watch_plays p`+where, args...).Scan(&short); err != nil { //nolint:gosec // where joins constant fragments; every value is a bound argument.
		return 0, 0, err
	}
	if !filter.ShowShort {
		total -= short
	}
	return total, short, nil
}

// PlayDay totals the matching plays that ended on one local calendar day.
// WatchedSeconds sums known watch time; UnknownWatched counts plays without one.
type PlayDay struct {
	Date           string  `json:"date"`
	Plays          int     `json:"plays"`
	WatchedSeconds float64 `json:"watchedSeconds"`
	UnknownWatched int     `json:"unknownWatched"`
}

// PlayDays totals every matching play on the local days from first to last, newest day first.
func (s *Store) PlayDays(ctx context.Context, filter PlayFilter, location *time.Location, first, last time.Time) (_ []PlayDay, err error) {
	firstDay := time.Date(first.In(location).Year(), first.In(location).Month(), first.In(location).Day(), 0, 0, 0, 0, location)
	lastDay := time.Date(last.In(location).Year(), last.In(location).Month(), last.In(location).Day(), 0, 0, 0, 0, location).AddDate(0, 0, 1)
	filter.EndedFrom = maxString(filter.EndedFrom, firstDay.UTC().Format(WatchTimeFormat))
	to := lastDay.UTC().Format(WatchTimeFormat)
	if filter.EndedTo == "" || to < filter.EndedTo {
		filter.EndedTo = to
	}
	where, args := filter.where(false)
	if filter.matches != nil {
		var ids []int64
		for _, m := range filter.shown() {
			if m.endedAt >= filter.EndedFrom && m.endedAt < filter.EndedTo {
				ids = append(ids, m.id)
			}
		}
		where, args = idsIn(ids)
		where += " AND " + eligiblePlay
	}
	rows, err := s.db.QueryContext(ctx, `SELECT p.ended_at, p.watched_seconds FROM watch_plays p`+where+` ORDER BY p.ended_at DESC,p.id DESC`, args...) //nolint:gosec // where joins constant fragments; every value is a bound argument.
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, rows.Close()) }()
	days := []PlayDay{}
	for rows.Next() {
		var ended string
		var watched *float64
		if err := rows.Scan(&ended, &watched); err != nil {
			return nil, err
		}
		at, err := time.Parse(time.RFC3339Nano, ended)
		if err != nil {
			return nil, err
		}
		date := at.In(location).Format(time.DateOnly)
		if len(days) == 0 || days[len(days)-1].Date != date {
			days = append(days, PlayDay{Date: date})
		}
		day := &days[len(days)-1]
		day.Plays++
		if watched == nil {
			day.UnknownWatched++
		} else {
			day.WatchedSeconds += *watched
		}
	}
	return days, rows.Err()
}

func maxString(a, b string) string {
	if a > b {
		return a
	}
	return b
}

// ViewerKey is a viewer's native identity on one media server installation.
type ViewerKey struct {
	ServerKind, ServerID, NativeID string
}

// StreamViewer can have a linked username before any play gives it a viewer ID.
type StreamViewer struct {
	ID       *int64
	Username string
}

// ResolveStreamViewer returns the recorded viewer ID and linked username, if known, for this installation.
func (s *Store) ResolveStreamViewer(ctx context.Context, key ViewerKey) (StreamViewer, error) {
	var viewer StreamViewer
	err := s.db.QueryRowContext(ctx, `WITH stream(server_kind,server_id,native_id) AS (VALUES(?,?,?))
 SELECT CASE WHEN `+eligibleViewer+` THEN v.id END, COALESCE(p.name,'') FROM stream
 LEFT JOIN watch_viewers v USING(server_kind,server_id,native_id)
 LEFT JOIN linked_viewers lv USING(server_kind,server_id,native_id)
 LEFT JOIN linked_accounts la ON la.id=lv.account_id
 LEFT JOIN watch_people p ON p.user_id=la.user_id`, key.ServerKind, key.ServerID, key.NativeID).Scan(&viewer.ID, &viewer.Username)
	return viewer, err
}

// WatchViewer is a stored viewer for choosing plays by viewer.
type WatchViewer struct {
	ID         int64  `json:"id"`
	Name       string `json:"name"`
	ServerKind string `json:"serverKind"`
	LastSeenAt string `json:"lastSeenAt"`
	PersonID   *int64 `json:"personId"`
}

// WatchViewers lists stored viewers by name.
func (s *Store) WatchViewers(ctx context.Context) (_ []WatchViewer, err error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, name, server_kind, last_seen_at, person_id FROM watch_viewers v WHERE `+eligibleViewer+` ORDER BY LOWER(name), server_kind, id`)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, rows.Close()) }()
	viewers := []WatchViewer{}
	for rows.Next() {
		var v WatchViewer
		if err := rows.Scan(&v.ID, &v.Name, &v.ServerKind, &v.LastSeenAt, &v.PersonID); err != nil {
			return nil, err
		}
		viewers = append(viewers, v)
	}
	return viewers, rows.Err()
}
