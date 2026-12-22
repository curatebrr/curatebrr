// SPDX-License-Identifier: GPL-2.0-or-later

package store

import (
	"context"
	"database/sql"
	"time"

	"github.com/curatebrr/curatebrr/internal/groups"
)

const (
	recordingConnection = `(c.use_playback AND NOT c.paused
 AND (c.kind NOT IN ('jellyfin','emby') OR EXISTS (SELECT 1 FROM connection_libraries l WHERE l.connection_id=c.id AND l.selected))
 AND EXISTS (SELECT 1 FROM feature_groups g JOIN group_options o ON o.group_name=g.name
 WHERE g.name='playback' AND g.enabled AND o.name='recording' AND o.enabled))`
	recordedServers = `SELECT c.kind,w.server_id FROM watch_sync w JOIN connections c ON c.id=w.connection_id
 WHERE ` + recordingConnection
	eligiblePlay   = `(p.server_kind,p.server_id) IN (` + recordedServers + `)`
	eligibleViewer = `(v.server_kind,v.server_id) IN (` + recordedServers + `)`
)

func (s *Store) recording(ctx context.Context, tx *sql.Tx, c Connection) (Runtime, error) {
	if err := watchConnection(ctx, tx, c); err != nil {
		return Runtime{}, err
	}
	rt, err := s.runtime(ctx, tx)
	if err != nil {
		return Runtime{}, err
	}
	if !rt.recordingAllowed(ctx, c.ID) {
		return Runtime{}, ErrPaused
	}
	return rt, nil
}

func (s *Store) recordingHistory(ctx context.Context, tx *sql.Tx, c Connection) (RuntimeHistory, error) {
	rt, err := s.recording(ctx, tx, c)
	if err != nil {
		return RuntimeHistory{}, err
	}
	return rt.withHistory(ctx, tx)
}

func recordedPlay(rt RuntimeHistory, id string, p Play) bool {
	start, err := time.Parse(time.RFC3339Nano, p.StartedAt)
	if err != nil {
		return false
	}
	end, err := time.Parse(time.RFC3339Nano, p.EndedAt)
	return err == nil && rt.Recorded(id, start, end)
}

type playbackRevision struct{}

// PlaybackContext fences writes from a poll across a pause and immediate resume.
func (r Runtime) PlaybackContext(ctx context.Context) context.Context {
	return context.WithValue(ctx, playbackRevision{}, r.Revisions[groups.Playback])
}

func (r Runtime) recordingAllowed(ctx context.Context, id string) bool {
	revision, ok := ctx.Value(playbackRevision{}).(int64)
	return (!ok || revision == r.Revisions[groups.Playback]) && r.Allows(groups.Playback, id) && r.Option(groups.Playback, groups.Recording)
}
