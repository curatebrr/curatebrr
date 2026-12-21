// SPDX-License-Identifier: GPL-2.0-or-later

package store

import (
	"context"
	"database/sql"
	"errors"
	"maps"

	"github.com/curatebrr/curatebrr/internal/groups"
)

// GroupSnapshot is one consistent read of the settings and their local prerequisites.
// Until Chosen, Settings describes the upgrade candidate and existing behavior continues.
type GroupSnapshot struct {
	Origin       string
	Chosen       bool
	Settings     groups.Settings
	Revisions    map[groups.Group]int64
	Connections  map[string]groups.Connection
	savedSources map[groups.Source]bool
	savedUses    map[string]groups.Uses
}

// FreshSchema reports whether this Open started without an applied migration.
// A previous launch can have a fresh install origin but already contain owner data.
func (s *Store) FreshSchema() bool { return s.freshSchema }

// GroupSettings reads only local configuration, without testing any connections.
func (s *Store) GroupSettings(ctx context.Context, p groups.Providers) (_ GroupSnapshot, err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return GroupSnapshot{}, err
	}
	defer rollbackConnection(tx, &err)
	snapshot, err := s.groupSettings(ctx, tx, p)
	if err != nil {
		return GroupSnapshot{}, err
	}
	return snapshot, tx.Commit()
}

func groupRows(ctx context.Context, tx *sql.Tx, query string, read func(*sql.Rows) error, args ...any) error {
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return err
	}
	for rows.Next() {
		if err := read(rows); err != nil {
			return errors.Join(err, rows.Close())
		}
	}
	return errors.Join(rows.Err(), rows.Close())
}

func (s *Store) groupSettings(ctx context.Context, tx *sql.Tx, p groups.Providers) (GroupSnapshot, error) {
	snap := GroupSnapshot{Revisions: make(map[groups.Group]int64), Connections: make(map[string]groups.Connection)}
	if err := tx.QueryRowContext(ctx, "SELECT origin FROM install_origin WHERE singleton = 1").Scan(&snap.Origin); err != nil {
		return snap, err
	}
	settings := groups.Settings{Groups: make(map[groups.Group]groups.Choice), Sources: make(map[groups.Source]bool), Connections: make(map[string]groups.Uses)}
	err := groupRows(ctx, tx, "SELECT name, enabled, revision FROM feature_groups", func(rows *sql.Rows) error {
		var g groups.Group
		var revision int64
		c := groups.Choice{Options: make(map[groups.Option]bool)}
		if err := rows.Scan(&g, &c.Enabled, &revision); err != nil {
			return err
		}
		settings.Groups[g] = c
		snap.Revisions[g] = revision
		return nil
	})
	if err != nil {
		return snap, err
	}
	snap.Chosen = len(settings.Groups) > 0
	if !snap.Chosen {
		settings = groups.Existing(p)
	} else {
		err = groupRows(ctx, tx, "SELECT group_name, name, enabled FROM group_options", func(rows *sql.Rows) error {
			var g groups.Group
			var o groups.Option
			var enabled bool
			if err := rows.Scan(&g, &o, &enabled); err != nil {
				return err
			}
			settings.Groups[g].Options[o] = enabled
			return nil
		})
		if err != nil {
			return snap, err
		}
		err = groupRows(ctx, tx, "SELECT name, enabled FROM outside_sources", func(rows *sql.Rows) error {
			var src groups.Source
			var enabled bool
			if err := rows.Scan(&src, &enabled); err != nil {
				return err
			}
			settings.Sources[src] = enabled
			return nil
		})
		if err != nil {
			return snap, err
		}
	}
	err = groupRows(ctx, tx, `SELECT id, kind, webhook_auth, mapping_from <> '' AND mapping_to <> '',
        EXISTS (SELECT 1 FROM connection_libraries WHERE connection_id = connections.id AND selected),
        use_requests, use_playback, use_refreshes, use_recently_added, paused FROM connections`, func(rows *sql.Rows) error {
		var id string
		var webhook []byte
		var c groups.Connection
		var u groups.Uses
		if err := rows.Scan(&id, &c.Kind, &webhook, &c.Mapped, &c.Selected, &u.Requests, &u.Playback, &u.Refreshes, &u.RecentlyAdded, &u.Paused); err != nil {
			return err
		}
		if c.Kind == "lidarr" || c.Kind == "radarr" || c.Kind == "sonarr" {
			pair, err := s.readWebhookCredentials(id, webhook)
			if err != nil {
				return err
			}
			c.Webhook = pair != nil && pair.Username != "" && pair.PasswordHash != ""
		}
		snap.Connections[id] = c
		allowed := groups.Supported(c.Kind)
		u.Requests = u.Requests && allowed.Requests
		u.Playback = u.Playback && allowed.Playback
		u.Refreshes = u.Refreshes && allowed.Refreshes
		u.RecentlyAdded = u.RecentlyAdded && allowed.RecentlyAdded
		settings.Connections[id] = u
		return nil
	})
	if err != nil {
		return snap, err
	}
	snap.Settings = settings
	if snap.Chosen {
		snap.savedSources = maps.Clone(settings.Sources)
		snap.savedUses = maps.Clone(settings.Connections)
	}
	return snap, settings.Validate(snap.Connections)
}

// ErrGroupsChanged indicates another writer changed the settings.
var ErrGroupsChanged = errors.New("group settings changed")

// SaveGroupSettings commits a full selection without replacing connection identities.
func (s *Store) SaveGroupSettings(ctx context.Context, expected GroupSnapshot, next groups.Settings) (err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer rollbackConnection(tx, &err)
	old, err := s.groupSettings(ctx, tx, groups.Providers{})
	if err != nil {
		return err
	}
	if !maps.Equal(old.Revisions, expected.Revisions) || !maps.Equal(old.Connections, expected.Connections) ||
		!maps.Equal(old.savedSources, expected.savedSources) || !maps.Equal(old.savedUses, expected.savedUses) {
		return ErrGroupsChanged
	}
	if err := next.Validate(old.Connections); err != nil {
		return err
	}
	for g, choice := range next.Groups {
		if old.Chosen && !old.Settings.Changed(next, g) {
			continue
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO feature_groups (name,enabled,revision) VALUES (?,?,?)
            ON CONFLICT(name) DO UPDATE SET enabled=excluded.enabled,revision=excluded.revision`, g, choice.Enabled, old.Revisions[g]+1)
		if err != nil {
			return err
		}
		for o, enabled := range choice.Options {
			if _, err := tx.ExecContext(ctx, `INSERT INTO group_options (group_name,name,enabled) VALUES (?,?,?)
                ON CONFLICT(group_name,name) DO UPDATE SET enabled=excluded.enabled`, g, o, enabled); err != nil {
				return err
			}
		}
	}
	for source, enabled := range next.Sources {
		if old.Chosen && old.Settings.Sources[source] == enabled {
			continue
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO outside_sources (name,enabled) VALUES (?,?)
            ON CONFLICT(name) DO UPDATE SET enabled=excluded.enabled`, source, enabled); err != nil {
			return err
		}
	}
	for id, u := range next.Connections {
		if old.Chosen && old.Settings.Connections[id] == u {
			continue
		}
		if _, err := tx.ExecContext(ctx, `UPDATE connections SET use_requests=?,use_playback=?,use_refreshes=?,use_recently_added=?,paused=? WHERE id=?`, u.Requests, u.Playback, u.Refreshes, u.RecentlyAdded, u.Paused, id); err != nil {
			return err
		}
	}
	if err := s.savePauses(ctx, tx); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.signalRefresh()
	return nil
}
