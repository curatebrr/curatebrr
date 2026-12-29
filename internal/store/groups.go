// SPDX-License-Identifier: GPL-2.0-or-later

package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"maps"

	"github.com/curatebrr/curatebrr/internal/groups"
)

// GroupSnapshot is one consistent read of the settings and their local prerequisites.
type GroupSnapshot struct {
	Origin       string
	Version      string
	SetupPending bool
	Settings     groups.Settings
	Revisions    map[groups.Group]int64
	Connections  map[string]groups.Connection
}

// FreshSchema reports whether this Open started without an applied migration.
// A previous launch can have a fresh install origin but already contain owner data.
func (s *Store) FreshSchema() bool { return s.freshSchema }

// GroupSettings reads only local configuration, without testing any connections.
func (s *Store) GroupSettings(ctx context.Context) (_ GroupSnapshot, err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return GroupSnapshot{}, err
	}
	defer rollbackConnection(tx, &err)
	snapshot, err := s.groupSettings(ctx, tx)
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

func (s *Store) groupSettings(ctx context.Context, tx *sql.Tx) (GroupSnapshot, error) {
	snap := GroupSnapshot{Revisions: make(map[groups.Group]int64), Connections: make(map[string]groups.Connection)}
	if err := tx.QueryRowContext(ctx, "SELECT origin, settings_version, setup_pending FROM install_origin WHERE singleton = 1").Scan(&snap.Origin, &snap.Version, &snap.SetupPending); err != nil {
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
	snap.Settings = settings
	if err := s.groupConnections(ctx, tx, &snap); err != nil {
		return snap, err
	}
	return snap, settings.Validate(snap.Connections)
}

func (s *Store) groupConnections(ctx context.Context, tx *sql.Tx, snap *GroupSnapshot) error {
	return groupRows(ctx, tx, `SELECT id, kind, webhook_auth, mapping_from <> '' AND mapping_to <> '',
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
		snap.Settings.Connections[id] = u
		return nil
	})
}

func (s *Store) upgradeGroups(ctx context.Context) (err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer rollbackConnection(tx, &err)
	var upgrade bool
	if err := tx.QueryRowContext(ctx, `SELECT settings_version='initial' AND NOT EXISTS (SELECT 1 FROM feature_groups)
 FROM install_origin WHERE singleton=1`).Scan(&upgrade); err != nil {
		return err
	}
	if upgrade {
		snap := GroupSnapshot{Settings: groups.Existing(s.providers), Connections: make(map[string]groups.Connection)}
		if err := s.groupConnections(ctx, tx, &snap); err != nil {
			return err
		}
		for id, c := range snap.Connections {
			snap.Settings.Connections[id] = groups.Supported(c.Kind)
		}
		if err := s.writeGroups(ctx, tx, GroupSnapshot{Connections: snap.Connections}, snap.Settings, false); err != nil {
			return err
		}
	} else if _, err := s.groupSettings(ctx, tx); err != nil {
		return err
	}
	return tx.Commit()
}

// Group settings write errors distinguish stale edits from invalid choices.
var (
	ErrGroupsChanged        = errors.New("group settings changed")
	ErrInvalidGroupSettings = errors.New("invalid group settings")
)

// SaveGroupSettings commits a full selection without replacing connection identities.
func (s *Store) SaveGroupSettings(ctx context.Context, expected GroupSnapshot, next groups.Settings) (err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer rollbackConnection(tx, &err)
	old, err := s.groupSettings(ctx, tx)
	if err != nil {
		return err
	}
	if expected.Version != old.Version {
		return ErrGroupsChanged
	}
	if err := next.Validate(old.Connections); err != nil {
		return errors.Join(ErrInvalidGroupSettings, err)
	}
	if err := s.writeGroups(ctx, tx, old, next, false); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.signalRefresh()
	return nil
}

func (s *Store) writeGroups(ctx context.Context, tx *sql.Tx, old GroupSnapshot, next groups.Settings, pending bool) error {
	changed := old.SetupPending != pending || !maps.Equal(old.Settings.Sources, next.Sources) || !maps.Equal(old.Settings.Connections, next.Connections)
	for g, choice := range next.Groups {
		if old.Revisions[g] != 0 && !old.Settings.Changed(next, g) {
			continue
		}
		changed = true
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
		if previous, ok := old.Settings.Sources[source]; ok && previous == enabled {
			continue
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO outside_sources (name,enabled) VALUES (?,?)
            ON CONFLICT(name) DO UPDATE SET enabled=excluded.enabled`, source, enabled); err != nil {
			return err
		}
	}
	for id, u := range next.Connections {
		if previous, ok := old.Settings.Connections[id]; ok && previous == u {
			continue
		}
		if _, err := tx.ExecContext(ctx, `UPDATE connections SET use_requests=?,use_playback=?,use_refreshes=?,use_recently_added=?,paused=? WHERE id=?`, u.Requests, u.Playback, u.Refreshes, u.RecentlyAdded, u.Paused, id); err != nil {
			return err
		}
	}
	if !changed {
		return nil
	}
	if _, err := tx.ExecContext(ctx, "UPDATE install_origin SET settings_version=?, setup_pending=? WHERE singleton=1", rand.Text(), pending); err != nil {
		return err
	}
	if next.Groups[groups.Refreshes].Options[groups.ReportOnly] && !old.Settings.Groups[groups.Refreshes].Options[groups.ReportOnly] {
		if err := cancelCompareReservations(ctx, tx); err != nil {
			return err
		}
	}
	return s.savePauses(ctx, tx, GroupSnapshot{Settings: next, Connections: old.Connections})
}

func (s *Store) saveConnectionGroups(ctx context.Context, tx *sql.Tx, old GroupSnapshot) error {
	if _, err := tx.ExecContext(ctx, "UPDATE install_origin SET settings_version=? WHERE singleton=1", rand.Text()); err != nil {
		return err
	}
	after, err := s.groupSettings(ctx, tx)
	if err != nil {
		return err
	}
	for g := range after.Settings.Groups {
		if old.Settings.Changed(after.Settings, g) {
			if _, err := tx.ExecContext(ctx, "UPDATE feature_groups SET revision=revision+1 WHERE name=?", g); err != nil {
				return err
			}
		}
	}
	return s.savePauses(ctx, tx, after)
}

// GroupView is the owner's local configuration without provider or connection secrets.
type GroupView struct {
	Active       bool                   `json:"active"`
	Chosen       bool                   `json:"chosen"`
	Origin       string                 `json:"origin"`
	Settings     groups.Settings        `json:"settings"`
	Revisions    map[groups.Group]int64 `json:"revisions"`
	Resolved     groups.Resolution      `json:"resolved"`
	SetupPending bool                   `json:"setupPending"`
	Version      string                 `json:"version"`
	Kinds        map[string]string      `json:"kinds"`
}

// GroupView resolves the selection and its prerequisites from the same read.
func (s *Store) GroupView(snap GroupSnapshot) GroupView {
	kinds := make(map[string]string, len(snap.Connections))
	for id, c := range snap.Connections {
		kinds[id] = c.Kind
	}
	return GroupView{
		Active: true, Chosen: true, Origin: snap.Origin,
		Settings: snap.Settings, Revisions: snap.Revisions, Resolved: s.resolve(snap),
		SetupPending: snap.SetupPending, Version: snap.Version, Kinds: kinds,
	}
}

// OwnerGroups uses the running server's provider configuration.
func (s *Store) OwnerGroups(ctx context.Context) (GroupView, error) {
	snap, err := s.GroupSettings(ctx)
	if err != nil {
		return GroupView{}, err
	}
	return s.GroupView(snap), nil
}

// BrowserSources returns the permissions in this view without a second settings read.
func (v GroupView) BrowserSources() string {
	return groups.SourceAccess{Resolution: v.Resolved}.BrowserSources(false)
}
