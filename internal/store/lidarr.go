// SPDX-License-Identifier: GPL-2.0-or-later

package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json/v2"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/curatebrr/curatebrr/internal/groups"
)

// lidarrEventKey names the latest event of one type for a folder and, when the
// payload carries one, its album. Source replacement gets new identities while
// preserving previous rows.
func lidarrEventKey(generation int64, eventType, folder, albumMBID string) string {
	identity := strconv.FormatInt(generation, 10) + "\x00" + eventType + "\x00" + folder
	if group := strings.ToLower(strings.TrimSpace(albumMBID)); group != "" {
		identity += "\x00" + group
	}
	digest := sha256.Sum256([]byte(identity))
	return "lidarr:" + hex.EncodeToString(digest[:])
}

// SaveLidarrWebhook coalesces events for each album and queues its folder.
func (s *Store) SaveLidarrWebhook(ctx context.Context, source Connection, event ArrEvent, folders []string) (err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer rollbackConnection(tx, &err)
	rt, err := s.runtimeHistory(ctx, tx)
	if err != nil || !rt.Allows(groups.Refreshes, source.ID) || event.Date.Before(rt.Since(groups.Refreshes, source.ID)) {
		return err
	}
	var generation int64
	if err := tx.QueryRowContext(ctx, "SELECT arr_generation FROM connections WHERE id = ?", source.ID).Scan(&generation); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrArrPollStale
		}
		return err
	}
	if generation != source.ArrGeneration {
		return ErrArrPollStale
	}
	var imported lidarrImport
	parsed := json.Unmarshal(event.Payload, &imported) == nil
	if event.Type == "Download" && parsed {
		group := strings.ToLower(strings.TrimSpace(imported.Album.MBId))
		importID := albumImportID(source.ID, generation, event.Date.UTC().Format(time.RFC3339Nano), string(event.Payload))
		if _, err := tx.ExecContext(ctx, `UPDATE album_checks SET retired = TRUE
		 WHERE connection_id = ? AND arr_generation = ? AND release_group = ? AND imported_at <= ? AND import_id <> ?`,
			source.ID, generation, group, event.Date.UnixNano(), importID); err != nil {
			return err
		}
	}
	if (event.Type == "AlbumDelete" || event.Type == "ArtistDelete") && parsed {
		group := strings.ToLower(strings.TrimSpace(imported.Album.MBId))
		artist := strings.ToLower(strings.TrimSpace(imported.Artist.MBId))
		if _, err := tx.ExecContext(ctx, `UPDATE album_checks SET retired = TRUE
        WHERE connection_id = ? AND arr_generation = ? AND imported_at <= ?
        AND ((? = 'AlbumDelete' AND release_group = ? AND ? <> '') OR (? = 'ArtistDelete' AND artist_id = ? AND ? <> ''))`,
			source.ID, generation, event.Date.UnixNano(), event.Type, group, group, event.Type, artist, artist); err != nil {
			return err
		}
	}
	for _, folder := range folders {
		event.Key = lidarrEventKey(generation, event.Type, folder, imported.Album.MBId)
		event.TitleKey = folder
		var previous string
		err := tx.QueryRowContext(ctx, "SELECT occurred_at FROM arr_events WHERE connection_id = ? AND event_key = ?", source.ID, event.Key).Scan(&previous)
		if errors.Is(err, sql.ErrNoRows) {
			if err := writeArrEvent(ctx, tx, source.ID, event.Key, event); err != nil {
				return err
			}
			if err := s.queueFolder(ctx, tx, rt, source.ID, folder, event.Key, event.Date); err != nil {
				return err
			}
			continue
		}
		if err != nil {
			return err
		}
		latest, err := time.Parse(time.RFC3339Nano, previous)
		if err != nil {
			return err
		}
		// Parsing can finish out of order. An older request must not shorten the
		// quiet period or replace the payload belonging to the latest activity.
		if event.Date.Before(latest) {
			continue
		}
		if _, err := tx.ExecContext(ctx, `UPDATE arr_events SET occurred_at = ?, payload = ?
			WHERE connection_id = ? AND event_key = ?`,
			event.Date.UTC().Format(time.RFC3339Nano), string(event.Payload), source.ID, event.Key); err != nil {
			return err
		}
		if err := s.queueFolder(ctx, tx, rt, source.ID, folder, event.Key, event.Date); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.signalRefresh()
	return nil
}

func migrateLidarrAlbumEvents(ctx context.Context, tx *sql.Tx) error {
	rows, err := tx.QueryContext(ctx, `SELECT e.connection_id, c.arr_generation, e.event_key, e.event_type, e.title_key, e.payload
 FROM arr_events e JOIN connections c ON c.id = e.connection_id AND c.kind = 'lidarr'`)
	if err != nil {
		return err
	}
	type rekey struct{ connectionID, previous, current string }
	var changes []rekey
	for rows.Next() {
		var id, key, eventType, folder, payload string
		var generation int64
		if err := rows.Scan(&id, &generation, &key, &eventType, &folder, &payload); err != nil {
			return errors.Join(err, rows.Close())
		}
		if key == lidarrEventKey(generation, eventType, folder, "") {
			var imported lidarrImport
			if json.Unmarshal([]byte(payload), &imported) == nil {
				changes = append(changes, rekey{id, key, lidarrEventKey(generation, eventType, folder, imported.Album.MBId)})
			}
		}
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return err
	}
	for _, change := range changes {
		if _, err := tx.ExecContext(ctx, "UPDATE arr_events SET event_key = ? WHERE connection_id = ? AND event_key = ?", change.current, change.connectionID, change.previous); err != nil {
			return err
		}
	}
	return nil
}

// LidarrActivity is one Lidarr event to recheck before refreshing its folder.
type LidarrActivity struct {
	ConnectionID, Kind, Album, Artist string
	Generation                        int64
	At                                time.Time
	key                               string
}

// OwedAlbums reads the events behind owed work in a folder. It returns false
// when the refresh stays due without a recheck. That happens once a source is
// removed or replaced, because no current Lidarr can answer for its albums.
// Work that names no source falls back to every event in the folder.
func (s *Store) OwedAlbums(ctx context.Context, folder string, owed AlbumWork) ([]LidarrActivity, bool, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT c.id,c.arr_generation,e.event_key,e.event_type,e.occurred_at,e.payload
 FROM connections c CROSS JOIN arr_events e
 WHERE c.kind='lidarr' AND e.connection_id=c.id AND e.title_key=?`, folder)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	var events []LidarrActivity
	for rows.Next() {
		var e LidarrActivity
		var date, payload string
		if err := rows.Scan(&e.ConnectionID, &e.Generation, &e.key, &e.Kind, &date, &payload); err != nil {
			return nil, false, err
		}
		if len(owed) > 0 && !owed.covers(e.ConnectionID, e.key) {
			continue
		}
		var imp lidarrImport
		if err := json.Unmarshal([]byte(payload), &imp); err != nil {
			return nil, false, err
		}
		e.Album, e.Artist = imp.Album.MBId, imp.Artist.MBId
		if lidarrEventKey(e.Generation, e.Kind, folder, e.Album) != e.key {
			return nil, false, nil
		}
		e.At, err = time.Parse(time.RFC3339Nano, date)
		if err != nil {
			return nil, false, err
		}
		events = append(events, e)
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	for source, keys := range owed {
		for key := range keys {
			if !slices.ContainsFunc(events, func(e LidarrActivity) bool {
				return (source == unknownSource || source == e.ConnectionID) && (key == unknownAlbums || key == e.key)
			}) {
				return nil, false, nil
			}
		}
	}
	return events, len(events) > 0, nil
}
