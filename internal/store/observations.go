// SPDX-License-Identifier: GPL-2.0-or-later

package store

import (
	"context"
	"database/sql"
	"errors"
)

// Observation identifies a device's current item. An excluded item can only
// end a different play. Its ID is never saved.
type Observation struct {
	Device         string
	ExcludedItemID string
	Ended          bool // Keep the verified play, but do not resume it on the next poll.
	ViewerPlay
}

// ObservingItem reports whether this device could resume the saved play.
func (s *Store) ObservingItem(ctx context.Context, viewer ViewerKey, device, item string) (bool, error) {
	var linked bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS(
 SELECT 1 FROM watch_viewers v JOIN watch_devices d ON v.id=d.viewer_id JOIN watch_plays p ON p.id=d.play_id
 WHERE v.server_kind=? AND v.server_id=? AND v.native_id=? AND d.device_id=? AND p.native_item_id=?)`,
		viewer.ServerKind, viewer.ServerID, viewer.NativeID, device, item).Scan(&linked)
	return linked, err
}

// RecordObservations reconciles each profile's devices against their last saved plays.
// Missing devices preserve continuity but are never returned as live samples.
func (s *Store) RecordObservations(ctx context.Context, c Connection, server string, samples []Observation, advance func(*Play, Play)) (err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer rollbackConnection(tx, &err)
	rt, err := s.recordingHistory(ctx, tx, c)
	if err != nil {
		return err
	}
	if server == "" {
		return tx.Commit()
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO watch_sync(connection_id,server_id,server_revision,credential_revision,last_status,updated_at)
 VALUES(?,?,?,?,?,?) ON CONFLICT(connection_id) DO UPDATE SET server_id=excluded.server_id, server_revision=excluded.server_revision,credential_revision=excluded.credential_revision,last_status=excluded.last_status,updated_at=excluded.updated_at
 WHERE watch_sync.server_id IS DISTINCT FROM excluded.server_id OR watch_sync.credential_revision IS DISTINCT FROM excluded.credential_revision`, c.ID, server, c.Revision, c.CredentialRevision, "Observing", s.now().UTC().Format(WatchTimeFormat))
	if err != nil {
		return err
	}
	var plays []ViewerPlay
	for i := range samples {
		sample := &samples[i]
		var old Play
		err = tx.QueryRowContext(ctx, `SELECT p.viewer_id,p.native_id,p.native_item_id,p.library_id,p.started_at,p.ended_at,p.start_position_seconds,p.end_position_seconds,p.watched_seconds,p.paused_seconds,p.completed
 FROM watch_viewers v JOIN watch_devices d ON v.id=d.viewer_id JOIN watch_plays p ON p.id=d.play_id
 WHERE v.server_kind=? AND v.server_id=? AND v.native_id=? AND d.device_id=?`, c.Kind, server, sample.Viewer.NativeID, sample.Device).
			Scan(&old.ViewerID, &old.NativeID, &old.NativeItemID, &old.LibraryID, &old.StartedAt, &old.EndedAt, &old.StartPositionSeconds, &old.EndPositionSeconds, &old.WatchedSeconds, &old.PausedSeconds, &old.Completed)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if sample.Ended || sample.Play.NativeItemID == nil {
			if old.NativeItemID != nil && *old.NativeItemID != sample.ExcludedItemID {
				if _, err = tx.ExecContext(ctx, "DELETE FROM watch_devices WHERE viewer_id=? AND device_id=?", old.ViewerID, sample.Device); err != nil {
					return err
				}
			}
		}
		if sample.Play.NativeItemID == nil {
			continue
		}
		if sample.Viewer.NativeID == "" || !recordedPlay(rt, c.ID, sample.Play) {
			return ErrConnectionChanged
		}
		if old.NativeItemID != nil && *old.NativeItemID == *sample.Play.NativeItemID && old.LibraryID != nil && *old.LibraryID == *sample.Play.LibraryID {
			advance(&sample.Play, old)
		}
		plays = append(plays, sample.ViewerPlay)
	}
	if len(plays) > 0 {
		if err = saveWatchPlays(ctx, tx, c, server, plays); err != nil {
			return err
		}
		for _, sample := range samples {
			if sample.Ended || sample.Play.NativeItemID == nil {
				continue
			}
			_, err = tx.ExecContext(ctx, `INSERT INTO watch_devices(viewer_id,device_id,play_id)
 SELECT viewer_id,?,id FROM watch_plays WHERE server_kind=? AND server_id=? AND native_id=?
 ON CONFLICT(viewer_id,device_id) DO UPDATE SET play_id=excluded.play_id WHERE watch_devices.play_id<>excluded.play_id`, sample.Device, c.Kind, server, sample.Play.NativeID)
			if err != nil {
				return err
			}
		}
	}
	return tx.Commit()
}
