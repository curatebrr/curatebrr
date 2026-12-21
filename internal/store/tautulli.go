// SPDX-License-Identifier: GPL-2.0-or-later

package store

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/json/v2"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/curatebrr/curatebrr/internal/groups"
)

// TautulliImport is the committed page boundary and safe, public import result.
type TautulliImport struct {
	RunID            string `json:"runId"`
	DatasetID        string `json:"datasetId"`
	Offset           int    `json:"offset"`
	Pass             int    `json:"pass"`
	PassNew          int    `json:"passNew"`
	PassTotal        int    `json:"passTotal"`
	PassChanged      bool   `json:"passChanged"`
	RowsFetched      int    `json:"rowsFetched"`
	Existing         int    `json:"existing"`
	ConnectionID     string `json:"connectionId"`
	PlexID           string `json:"plexConnectionId"`
	ServerID         string `json:"serverId"`
	Status           string `json:"status"`
	Error            string `json:"error"`
	BeganAt          string `json:"beganAt"`
	Cutoff           string `json:"cutoff"`
	RecorderBoundary bool   `json:"recorderBoundary"`
	RowsRead         int    `json:"rowsRead"`
	Total            int    `json:"total"`
	Imported         int    `json:"imported"`
	SkippedCutoff    int    `json:"skippedCutoff"`
	SkippedOverlap   int    `json:"skippedOverlap"`
	SkippedMalformed int    `json:"skippedMalformed"`
	CompletedTrue    int    `json:"completedTrue"`
	CompletedFalse   int    `json:"completedFalse"`
	CompletedUnknown int    `json:"completedUnknown"`
	SiloOverlap      *int   `json:"siloOverlap"`
	SiloOverlapNote  string `json:"siloOverlapNote"`
}

// TautulliImport returns idle when no import has been requested.
func (s *Store) TautulliImport(ctx context.Context, id string) (TautulliImport, error) {
	state := TautulliImport{ConnectionID: id, Status: "idle"}
	var raw string
	err := s.db.QueryRowContext(ctx, `SELECT progress FROM tautulli_imports WHERE connection_id=?`, id).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return state, nil
	}
	if err != nil {
		return state, err
	}
	err = json.Unmarshal([]byte(raw), &state)
	return state, err
}
func writeTautulli(ctx context.Context, tx *sql.Tx, state TautulliImport) error {
	raw, err := json.Marshal(state)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO tautulli_imports(connection_id,progress) VALUES(?,?) ON CONFLICT(connection_id) DO UPDATE SET progress=excluded.progress`, state.ConnectionID, string(raw))
	return err
}

// TautulliTargetPaused holds a known import until an eligible connection covers that Plex installation.
func (s *Store) TautulliTargetPaused(ctx context.Context, state TautulliImport) (bool, error) {
	return tautulliTargetPaused(ctx, s.db, state)
}

func tautulliTargetPaused(ctx context.Context, db requestQueryer, state TautulliImport) (bool, error) {
	if state.PlexID == "" {
		return false, nil
	}
	var paused bool
	err := db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM connections c WHERE c.id=? AND NOT `+recordingConnection+`)
 AND NOT EXISTS(SELECT 1 FROM connections c JOIN watch_sync w ON w.connection_id=c.id
 WHERE c.kind='plex' AND w.server_id=? AND w.server_revision=c.revision AND w.credential_revision=c.credential_revision AND `+recordingConnection+`)`, state.PlexID, state.ServerID).Scan(&paused)
	return paused, err
}

// StartTautulli persists the request before waking the background worker.
func (s *Store) StartTautulli(ctx context.Context, c Connection) (err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer rollbackConnection(tx, &err)
	if _, err = s.recording(ctx, tx, c); err != nil {
		return err
	}
	var raw string
	err = tx.QueryRowContext(ctx, `SELECT progress FROM tautulli_imports WHERE connection_id=?`, c.ID).Scan(&raw)
	state := TautulliImport{ConnectionID: c.ID, Status: "running", BeganAt: s.now().UTC().Format(WatchTimeFormat)}
	if err == nil {
		if err = json.Unmarshal([]byte(raw), &state); err != nil {
			return err
		}
	} else if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	dataset := fmt.Sprintf("%x", sha256.Sum256([]byte(c.URL)))
	if state.RunID == "" || state.Status == "done" || state.DatasetID != dataset {
		old := state
		state = TautulliImport{ConnectionID: c.ID, Status: "running", RunID: rand.Text(), DatasetID: dataset, BeganAt: s.now().UTC().Format(WatchTimeFormat)}
		if old.DatasetID == dataset || old.DatasetID == "" {
			state.BeganAt = old.BeganAt
			state.Cutoff = old.Cutoff
			state.ServerID = old.ServerID
			state.PlexID = old.PlexID
			state.RecorderBoundary = old.RecorderBoundary
			state.SiloOverlap = old.SiloOverlap
			state.SiloOverlapNote = old.SiloOverlapNote
		}
		if _, err = tx.ExecContext(ctx, `DELETE FROM tautulli_import_rows WHERE connection_id=?`, c.ID); err != nil {
			return err
		}
	}
	paused, err := tautulliTargetPaused(ctx, tx, state)
	if err != nil {
		return err
	}
	if paused {
		return ErrPaused
	}
	state.Offset, state.PassNew, state.PassTotal, state.PassChanged = 0, 0, 0, false
	state.Status, state.Error = "running", ""
	state.Pass++
	if err = writeTautulli(ctx, tx, state); err != nil {
		return err
	}
	return tx.Commit()
}

// TautulliRow records one source row or a counted skip.
type TautulliRow struct {
	VerifiedIdentity Play
	Key              string
	Entry            *ViewerPlay
	Skip             string
}

// TautulliPage pairs source-page progress with rows not yet observed in this run.
type TautulliPage struct {
	Rows                 []TautulliRow
	Fetched, Total, Next int
	Last                 bool
}

// KnownTautulliRows avoids repeating media-server reads during reconciliation.
func (s *Store) KnownTautulliRows(ctx context.Context, id, run string, keys []string) (map[string]bool, error) {
	known := map[string]bool{}
	if len(keys) == 0 {
		return known, nil
	}
	encoded, err := json.Marshal(keys)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT row_key FROM tautulli_import_rows WHERE connection_id=? AND run_id=? AND row_key IN (SELECT value FROM json_each(?))`, id, run, string(encoded))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var key string
		if err = rows.Scan(&key); err != nil {
			return nil, err
		}
		known[key] = true
	}
	return known, rows.Err()
}

// FailTautulli reports a stopped run even when its source connection was edited.
func (s *Store) FailTautulli(ctx context.Context, id, run, message string) (err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer rollbackConnection(tx, &err)
	var raw string
	err = tx.QueryRowContext(ctx, `SELECT progress FROM tautulli_imports WHERE connection_id=?`, id).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return tx.Commit()
	}
	if err != nil {
		return err
	}
	var state TautulliImport
	if err = json.Unmarshal([]byte(raw), &state); err != nil {
		return err
	}
	rt, err := s.runtime(ctx, tx)
	if err != nil {
		return err
	}
	if state.RunID == run && state.Status == "running" && rt.recordingAllowed(ctx, id) {
		state.Status, state.Error = "error", message
		if err = writeTautulli(ctx, tx, state); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// SaveTautulli commits observed rows, plays and page progress together.
func (s *Store) SaveTautulli(ctx context.Context, source, plex Connection, state TautulliImport, page *TautulliPage) (err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer rollbackConnection(tx, &err)
	rt, err := s.recording(ctx, tx, source)
	if err != nil {
		return err
	}
	if plex.ID != "" {
		if !rt.Allows(groups.Playback, plex.ID) {
			return ErrPaused
		}
		if err = watchConnection(ctx, tx, plex); err != nil {
			return err
		}
	}
	if page != nil {
		seen, err := tx.PrepareContext(ctx, `INSERT OR IGNORE INTO tautulli_import_rows(connection_id,run_id,row_key) VALUES(?,?,?)`)
		if err != nil {
			return err
		}
		defer seen.Close()
		kept := []ViewerPlay{}
		for _, row := range page.Rows {
			result, err := seen.ExecContext(ctx, source.ID, state.RunID, row.Key)
			if err != nil {
				return err
			}
			added, err := result.RowsAffected()
			if err != nil {
				return err
			}
			if added == 0 {
				continue
			}
			state.RowsRead++
			state.PassNew++
			switch row.Skip {
			case "cutoff":
				state.SkippedCutoff++
				continue
			case "malformed":
				state.SkippedMalformed++
				continue
			}
			entry := *row.Entry
			p := &entry.Play
			if !recordedPlay(rt, source.ID, *p) || !recordedPlay(rt, plex.ID, *p) {
				state.SkippedCutoff++
				continue
			}
			overlap := false
			if p.EndedAt >= state.Cutoff {
				overlap, err = tautulliOverlap(ctx, tx, state.ServerID, entry)
				if err != nil {
					return err
				}
			}

			if overlap {
				state.SkippedOverlap++
				continue
			}
			var stored Play
			err = tx.QueryRowContext(ctx, `SELECT completed,tmdb_id,tvdb_id,musicbrainz_id,plex_guid,library_id,library_name FROM watch_plays WHERE server_kind='plex' AND server_id=? AND native_id=?`, state.ServerID, p.NativeID).Scan(&stored.Completed, &stored.TMDBID, &stored.TVDBID, &stored.MusicBrainzID, &stored.PlexGUID, &stored.LibraryID, &stored.LibraryName)
			switch {
			case errors.Is(err, sql.ErrNoRows):
				state.Imported++
			case err != nil:
				return err
			default:
				state.Existing++
			}
			if p.LibraryID == nil && p.LibraryName == nil && stored.LibraryID == nil && stored.LibraryName == nil {
				p.LibraryID, p.LibraryName = row.VerifiedIdentity.LibraryID, row.VerifiedIdentity.LibraryName
			}
			p.Completed = cmp.Or(p.Completed, stored.Completed)
			p.TMDBID = cmp.Or(row.VerifiedIdentity.TMDBID, stored.TMDBID, p.TMDBID)
			p.TVDBID = cmp.Or(row.VerifiedIdentity.TVDBID, stored.TVDBID, p.TVDBID)
			p.MusicBrainzID = cmp.Or(row.VerifiedIdentity.MusicBrainzID, stored.MusicBrainzID, p.MusicBrainzID)
			p.PlexGUID = cmp.Or(row.VerifiedIdentity.PlexGUID, stored.PlexGUID, p.PlexGUID)
			kept = append(kept, entry)

			switch {
			case p.Completed == nil:
				state.CompletedUnknown++
			case *p.Completed:
				state.CompletedTrue++
			default:
				state.CompletedFalse++
			}
		}
		if len(kept) > 0 {
			if rt.Chosen {
				if _, err = tx.ExecContext(ctx, `INSERT INTO watch_sync(connection_id,server_id,last_status,updated_at) VALUES(?,?,?,?) ON CONFLICT(connection_id) DO NOTHING`, plex.ID, state.ServerID, "Imported", s.now().UTC().Format(WatchTimeFormat)); err != nil {
					return err
				}
			}
			if err = saveWatchPlays(ctx, tx, plex, state.ServerID, kept); err != nil {
				return err
			}
		}
		if state.Offset == 0 {
			state.PassTotal = page.Total
		} else if state.PassTotal != page.Total {
			state.PassChanged = true
		}
		state.RowsFetched += page.Fetched
		state.Offset = page.Next
		state.Total = page.Total
		if page.Last {
			if state.PassNew == 0 && !state.PassChanged {
				state.Status = "done"
			} else {
				state.Offset, state.PassNew, state.PassTotal, state.PassChanged = 0, 0, 0, false
				state.Pass++
			}
		}
	}
	if err = writeTautulli(ctx, tx, state); err != nil {
		return err
	}
	return tx.Commit()
}

// RecorderCutoff derives the boundary from retained recorder evidence, never a new marker.
func (s *Store) RecorderCutoff(ctx context.Context, serverID string, began time.Time) (string, bool, error) {
	var cutoff *string
	err := s.db.QueryRowContext(ctx, `SELECT MIN(started_at) FROM (SELECT started_at FROM watch_plays WHERE server_kind='plex' AND server_id=? AND source='recorder' UNION ALL SELECT started_at FROM plex_streams WHERE server_id=?)`, serverID, serverID).Scan(&cutoff)
	if err != nil {
		return "", false, err
	}
	if cutoff != nil {
		return *cutoff, true, nil
	}
	return began.UTC().Format(WatchTimeFormat), false, nil
}

// PlexImportGUIDs includes current connections to the same Plex installation.
func (s *Store) PlexImportGUIDs(ctx context.Context, id, serverID string) (map[string]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT g.guid, MIN(g.identity) FROM plex_guids g JOIN connections c ON c.id=g.server_id LEFT JOIN watch_sync w ON w.connection_id=c.id WHERE c.kind='plex' AND `+recordingConnection+` AND (c.id=? OR (w.server_id=? AND w.server_revision=c.revision AND w.credential_revision=c.credential_revision)) GROUP BY g.guid HAVING COUNT(DISTINCT g.identity)=1`, id, serverID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := map[string]string{}
	for rows.Next() {
		var guid, identity string
		if err = rows.Scan(&guid, &identity); err != nil {
			return nil, err
		}
		result[guid] = identity
	}
	return result, rows.Err()
}

func tautulliOverlap(ctx context.Context, tx *sql.Tx, server string, entry ViewerPlay) (bool, error) {
	p := entry.Play
	rows, err := tx.QueryContext(ctx, `SELECT p.native_id,p.native_item_id,p.started_at FROM watch_plays p JOIN watch_viewers v ON v.id=p.viewer_id WHERE p.source='recorder' AND p.server_id=? AND v.native_id=? AND p.started_at<=? AND p.ended_at>=? UNION ALL SELECT '',rating_key,started_at FROM plex_streams WHERE server_id=? AND viewer_native_id=? AND started_at<=? AND last_seen_at>=?`, server, entry.Viewer.NativeID, p.EndedAt, p.StartedAt, server, entry.Viewer.NativeID, p.EndedAt, p.StartedAt)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	if p.NativeItemID == nil {
		return false, nil
	}
	for rows.Next() {
		var native, start string
		var key *string
		if err = rows.Scan(&native, &key, &start); err != nil {
			return false, err
		}
		if key != nil {
			if *key == *p.NativeItemID {
				return true, nil
			}
			continue
		}
		at, err := time.Parse(time.RFC3339Nano, start)
		if err != nil {
			return false, err
		}
		if strings.HasSuffix(native, ":"+*p.NativeItemID+":"+strconv.FormatInt(at.Unix(), 10)) {
			return true, nil
		}
	}
	return false, rows.Err()
}
