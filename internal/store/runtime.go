// SPDX-License-Identifier: GPL-2.0-or-later

package store

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"slices"
	"time"

	"github.com/curatebrr/curatebrr/internal/groups"
)

type use struct {
	group groups.Group
	id    string
}

type pause struct{ start, end time.Time }

// Runtime is a committed snapshot of feature readiness and revisions.
type Runtime struct {
	Version    string
	Resolution groups.Resolution
	Revisions  map[groups.Group]int64
}

// RuntimeHistory includes the pause intervals needed to determine owed work and recorded plays.
type RuntimeHistory struct {
	Runtime
	gaps map[use][]pause
}

// WithProviders supplies the provider configuration from the running server.
func WithProviders(p groups.Providers) Option {
	return func(s *Store) { s.providers = p }
}

// Ready reports whether the group can run its core work.
func (r Runtime) Ready(g groups.Group) bool {
	return r.Resolution.Groups[g].State == groups.Ready
}

// Allows checks both group readiness and the selected connection use.
func (r Runtime) Allows(g groups.Group, id string) bool {
	return r.Resolution.Allows(g, id)
}

// Option checks the resolved option including its dependencies.
func (r Runtime) Option(g groups.Group, o groups.Option) bool {
	return r.Resolution.Groups[g].Options[o] == groups.Ready
}

// Active permits shared reads when at least one use needs this connection.
func (r Runtime) Active(id string) bool {
	return r.Allows(groups.Playback, id) || r.Allows(groups.Requests, id) || r.Allows(groups.Refreshes, id) || r.Resolution.RecentlyAdded[id]
}

// Since returns the latest resume boundary for an active use.
func (r RuntimeHistory) Since(g groups.Group, id string) time.Time {
	gaps := r.gaps[use{g, id}]
	if len(gaps) == 0 {
		return time.Time{}
	}
	return gaps[len(gaps)-1].end
}

// Recorded excludes plays that overlap a recording gap.
func (r RuntimeHistory) Recorded(id string, start, end time.Time) bool {
	return r.outsidePauses(groups.Playback, id, start, end)
}

func (r RuntimeHistory) outsidePauses(g groups.Group, id string, start, end time.Time) bool {
	for _, gap := range r.gaps[use{g, id}] {
		if !end.Before(gap.start) && (gap.end.IsZero() || start.Before(gap.end)) {
			return false
		}
	}
	return true
}

// Runtime reads current settings and connection setup in one transaction.
func (s *Store) Runtime(ctx context.Context) (_ Runtime, err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Runtime{}, err
	}
	defer rollbackConnection(tx, &err)
	rt, err := s.runtime(ctx, tx)
	if err != nil {
		return Runtime{}, err
	}
	return rt, tx.Commit()
}

func (s *Store) resolve(snap GroupSnapshot) groups.Resolution {
	return snap.Settings.Resolve(snap.Connections, s.providers)
}

func (s *Store) runtime(ctx context.Context, tx *sql.Tx) (Runtime, error) {
	snap, err := s.groupSettings(ctx, tx)
	if err != nil {
		return Runtime{}, err
	}
	return Runtime{Version: snap.Version, Revisions: snap.Revisions, Resolution: s.resolve(snap)}, nil
}

// RuntimeHistory reads readiness and pause history in the same transaction.
func (s *Store) RuntimeHistory(ctx context.Context) (_ RuntimeHistory, err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return RuntimeHistory{}, err
	}
	defer rollbackConnection(tx, &err)
	rt, err := s.runtimeHistory(ctx, tx)
	if err != nil {
		return RuntimeHistory{}, err
	}
	return rt, tx.Commit()
}

func (s *Store) runtimeHistory(ctx context.Context, tx *sql.Tx) (RuntimeHistory, error) {
	current, err := s.runtime(ctx, tx)
	if err != nil {
		return RuntimeHistory{}, err
	}
	return current.withHistory(ctx, tx)
}

func (r Runtime) withHistory(ctx context.Context, tx *sql.Tx) (RuntimeHistory, error) {
	rt := RuntimeHistory{Runtime: r, gaps: make(map[use][]pause)}
	err := groupRows(ctx, tx, "SELECT group_name,connection_id,paused_at,resumed_at FROM use_pauses ORDER BY revision", func(rows *sql.Rows) error {
		var key use
		var from string
		var to sql.NullString
		if err := rows.Scan(&key.group, &key.id, &from, &to); err != nil {
			return err
		}
		start, err := time.Parse(time.RFC3339Nano, from)
		if err != nil {
			return err
		}
		gap := pause{start: start}
		if to.Valid {
			gap.end, err = time.Parse(time.RFC3339Nano, to.String)
			if err != nil {
				return err
			}
		}
		rt.gaps[key] = append(rt.gaps[key], gap)
		return nil
	})
	return rt, err
}

func (s *Store) savePauses(ctx context.Context, tx *sql.Tx, snap GroupSnapshot) error {
	after := s.resolve(snap)
	at := s.now().UTC().Format(time.RFC3339Nano)
	for id, c := range snap.Connections {
		// A shared Arr keeps its cursor. If nobody can poll, restore the
		// inventory once on resume, including titles absent from recent history.
		if (c.Kind == "radarr" || c.Kind == "sonarr") && !after.Allows(groups.Refreshes, id) && !after.Allows(groups.Requests, id) {
			if _, err := tx.ExecContext(ctx, "UPDATE arr_progress SET inventory_due=TRUE WHERE connection_id=?", id); err != nil {
				return err
			}
		}
		supported := groups.Supported(c.Kind)
		for g := range snap.Settings.Groups {
			if g == groups.Playback && !supported.Playback || g == groups.Requests && !supported.Requests || g == groups.Refreshes && !supported.Refreshes {
				continue
			}
			if after.Allows(g, id) && (g != groups.Playback || after.Groups[g].Options[groups.Recording] == groups.Ready) {
				if _, err := tx.ExecContext(ctx, "UPDATE use_pauses SET resumed_at=? WHERE connection_id=? AND group_name=? AND resumed_at IS NULL", at, id, g); err != nil {
					return err
				}
				continue
			}
			result, err := tx.ExecContext(ctx, `INSERT INTO use_pauses(connection_id,group_name,revision,paused_at)
 SELECT ?,?,COALESCE(MAX(revision),0)+1,? FROM use_pauses WHERE connection_id=? AND group_name=?
 HAVING COUNT(*)=COUNT(resumed_at)`, id, g, at, id, g)
			if err != nil {
				return err
			}
			count, err := result.RowsAffected()
			if err != nil {
				return err
			}
			if count == 0 {
				continue
			}
			if g == groups.Refreshes {
				if _, err := tx.ExecContext(ctx, `INSERT INTO paused_targets(server_id, connection_id, folder, title_id, files, revision, sent)
 SELECT c.id, t.connection_id, t.folder, t.title_id, a.files, t.revision, EXISTS (
 SELECT 1 FROM refresh_confirmations f WHERE f.server_id=c.id AND f.connection_id=t.connection_id
 AND f.folder=t.folder AND f.title_id=t.title_id AND f.target_revision IN (t.revision, '`+retiredRevision+`' || t.revision) AND f.server_revision=c.revision)
 FROM refresh_targets t JOIN arr_titles a ON a.connection_id=t.connection_id AND a.arr_id=t.title_id
 CROSS JOIN connections c
 WHERE c.kind IN ('silo','plex','jellyfin','emby') AND (t.connection_id=? OR c.id=?)
 AND (EXISTS (SELECT 1 FROM refresh_pending p WHERE p.folder=t.folder AND p.connection_id=t.connection_id)
 OR EXISTS (SELECT 1 FROM refresh_held h WHERE h.folder=t.folder AND h.server_id=c.id))
 ON CONFLICT DO NOTHING`, id, id); err != nil {
					return err
				}
			}
			if g == groups.Playback {
				if _, err := tx.ExecContext(ctx, "DELETE FROM plex_streams WHERE connection_id=?", id); err != nil {
					return err
				}
				if _, err := tx.ExecContext(ctx, `DELETE FROM watch_devices WHERE viewer_id IN
      (SELECT v.id FROM watch_viewers v JOIN watch_sync w ON v.server_id=w.server_id WHERE w.connection_id=? AND v.server_kind=?)`, id, c.Kind); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// RuntimeReader supplies fresh settings before work starts.
type RuntimeReader interface {
	Runtime(context.Context) (Runtime, error)
}

// ErrPaused means the transport declined the call before sending it.
var ErrPaused = errors.New("feature is paused")

type refreshRevision struct{}

// PinRefresh carries one scheduling decision through clients that share a
// transport, including a capability probe, a retry and a Discord batch.
func (r Runtime) PinRefresh(ctx context.Context) context.Context {
	return context.WithValue(ctx, refreshRevision{}, r.Revisions[groups.Refreshes])
}

func (r Runtime) currentRefresh(ctx context.Context) bool {
	revision, pinned := ctx.Value(refreshRevision{}).(int64)
	return !pinned || revision == r.Revisions[groups.Refreshes]
}

type guardedTransport struct {
	db        RuntimeReader
	transport http.RoundTripper
	allowed   func(Runtime) bool
}

// Guard checks every outbound call, including redirects and retries.
func Guard(db RuntimeReader, transport http.RoundTripper, allowed func(Runtime) bool) http.RoundTripper {
	if transport == nil {
		transport = http.DefaultTransport
	}
	return guardedTransport{db, transport, allowed}
}

func (g guardedTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	rt, err := g.db.Runtime(req.Context())
	if err == nil && rt.currentRefresh(req.Context()) && g.allowed(rt) {
		return g.transport.RoundTrip(req)
	}
	if err == nil {
		err = ErrPaused
	}
	if req.Body != nil {
		err = errors.Join(err, req.Body.Close())
	}
	return nil, err
}

// Notify requires a common group for the affected server and destination.
func (r Runtime) Notify(server, destination string) bool {
	for _, g := range []groups.Group{groups.Playback, groups.Requests, groups.Refreshes} {
		if r.Allows(g, server) && r.Allows(g, destination) && r.Option(g, groups.Discord) {
			return true
		}
	}
	return false
}

// Owed preserves work queued before a pause and rejects late history across it.
func (r RuntimeHistory) Owed(server string, row PendingRefresh) bool {
	if slices.Contains(row.retained, server) {
		return true
	}
	if revision, known := row.destinations[server]; known {
		return revision != ""
	}
	// Older rows and destinations added since ingestion have no decision.
	at := row.OccurredAt
	if at.IsZero() {
		at = row.ActivityAt
	}
	return r.outsidePauses(groups.Refreshes, server, at, row.ActivityAt)
}

// RefreshServer applies the Refreshes mapping choice to a copy of the server.
func (r Runtime) RefreshServer(c Connection) Connection {
	if !r.Option(groups.Refreshes, groups.Mapping) {
		c.Mapping = PathMapping{}
	}
	return c
}

// CompareWrites permits comparison to schedule repairs.
func (r Runtime) CompareWrites() bool {
	return r.Option(groups.Refreshes, groups.Comparison) && !r.Option(groups.Refreshes, groups.ReportOnly)
}

// AllowsPending reports whether this source's part of a folder is active.
func (r Runtime) AllowsPending(p PendingRefresh) bool {
	return r.Allows(groups.Refreshes, p.ConnectionID) && (!p.CompareOnly || r.CompareWrites())
}

// AllowsHold checks the destination and the options needed by this delivery.
func (r Runtime) AllowsHold(h HeldRefresh) bool {
	return r.Allows(groups.Refreshes, h.ServerID) && (!h.Retry || r.Option(groups.Refreshes, groups.Retries)) && (!h.CompareOnly || r.CompareWrites())
}
