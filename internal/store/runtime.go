// SPDX-License-Identifier: GPL-2.0-or-later

package store

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"time"

	"github.com/curatebrr/curatebrr/internal/groups"
)

type use struct {
	group groups.Group
	id    string
}

type pause struct{ start, end time.Time }

type Runtime struct {
	Chosen     bool
	Resolution groups.Resolution
	Revisions  map[groups.Group]int64
	gaps       map[use][]pause
}

func WithProviders(p groups.Providers) Option {
	return func(s *Store) { s.providers = p }
}

func (r Runtime) Ready(g groups.Group) bool {
	return !r.Chosen || r.Resolution.Groups[g].State == groups.Ready
}

func (r Runtime) Allows(g groups.Group, id string) bool {
	return !r.Chosen || r.Resolution.Allows(g, id)
}

func (r Runtime) Option(g groups.Group, o groups.Option) bool {
	if !r.Chosen {
		return o != groups.ReportOnly
	}
	return r.Resolution.Groups[g].Options[o] == groups.Ready
}

func (r Runtime) Active(id string) bool {
	return r.Allows(groups.Playback, id) || r.Allows(groups.Requests, id) || r.Allows(groups.Refreshes, id) || r.Resolution.RecentlyAdded[id]
}

func (r Runtime) Since(g groups.Group, id string) time.Time {
	gaps := r.gaps[use{g, id}]
	if len(gaps) == 0 {
		return time.Time{}
	}
	return gaps[len(gaps)-1].end
}

func (r Runtime) Recorded(id string, start, end time.Time) bool {
	for _, gap := range r.gaps[use{groups.Playback, id}] {
		if !end.Before(gap.start) && (gap.end.IsZero() || start.Before(gap.end)) {
			return false
		}
	}
	return true
}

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

func (s *Store) runtime(ctx context.Context, tx *sql.Tx) (Runtime, error) {
	var chosen bool
	if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM feature_groups)").Scan(&chosen); err != nil || !chosen {
		return Runtime{}, err
	}
	p := s.providers
	if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM application_secrets WHERE name='tmdb')").Scan(&p.TMDB); err != nil {
		return Runtime{}, err
	}
	snap, err := s.groupSettings(ctx, tx, p)
	if err != nil {
		return Runtime{}, err
	}
	rt := Runtime{Chosen: true, Revisions: snap.Revisions, Resolution: snap.Settings.Resolve(snap.Connections, p), gaps: make(map[use][]pause)}
	err = groupRows(ctx, tx, "SELECT group_name,connection_id,paused_at,resumed_at FROM use_pauses ORDER BY revision", func(rows *sql.Rows) error {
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

func (s *Store) savePauses(ctx context.Context, tx *sql.Tx, old GroupSnapshot, next groups.Settings) error {
	before := old.Settings.Resolve(old.Connections, s.providers)
	after := next.Resolve(old.Connections, s.providers)
	at := s.now().UTC().Format(time.RFC3339Nano)
	for id, c := range old.Connections {
		supported := groups.Supported(c.Kind)
		for g := range next.Groups {
			if g == groups.Playback && !supported.Playback || g == groups.Requests && !supported.Requests || g == groups.Refreshes && !supported.Refreshes {
				continue
			}
			active := func(r groups.Resolution) bool {
				return r.Allows(g, id) && (g != groups.Playback || r.Groups[g].Options[groups.Recording] == groups.Ready)
			}
			if active(after) {
				if _, err := tx.ExecContext(ctx, "UPDATE use_pauses SET resumed_at=? WHERE connection_id=? AND group_name=? AND resumed_at IS NULL", at, id, g); err != nil {
					return err
				}
				continue
			}
			if old.Chosen && !active(before) {
				continue
			}
			if _, err := tx.ExecContext(ctx, "INSERT INTO use_pauses(connection_id,group_name,revision,paused_at) VALUES (?,?,?,?)", id, g, old.Revisions[g]+1, at); err != nil {
				return err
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

type RuntimeReader interface {
	Runtime(context.Context) (Runtime, error)
}

var ErrPaused = errors.New("feature is paused")

type guardedTransport struct {
	db        RuntimeReader
	transport http.RoundTripper
	allowed   func(Runtime) bool
}

func Guard(db RuntimeReader, transport http.RoundTripper, allowed func(Runtime) bool) http.RoundTripper {
	if transport == nil {
		transport = http.DefaultTransport
	}
	return guardedTransport{db, transport, allowed}
}

func (g guardedTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	rt, err := g.db.Runtime(req.Context())
	if err == nil && g.allowed(rt) {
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
