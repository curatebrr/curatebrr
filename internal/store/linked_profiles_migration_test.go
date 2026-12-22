// SPDX-License-Identifier: GPL-2.0-or-later

package store

import (
	"database/sql"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/groups"
)

func TestLinkedProfileMigration(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	path := filepath.Join(dir, "existing.db")
	backup := filepath.Join(dir, "backup.db")
	db, err := sql.Open("sqlite", path+"?_pragma=foreign_keys(1)")
	require.NoError(t, err)
	s := &Store{db: db, now: time.Now}
	require.NoError(t, s.migrate(ctx, migrationsBefore(t, 48)))
	owner, err := s.CreateOwner(ctx, "owner", "Sam", "hash")
	require.NoError(t, err)
	id, err := s.CreateRequester(ctx, "Alex", "hash", RequestPermissions{Enabled: true, Movies: true})
	require.NoError(t, err)
	requester, err := s.UserByID(ctx, id)
	require.NoError(t, err)

	seedTitlePlays(t, s, []seededPlay{
		{viewer: 1, server: "silo", media: "movie", ended: "2026-12-18T10:00:00Z", completed: true},
		{viewer: 2, server: "plex", media: "movie", ended: "2026-12-18T11:00:00Z"},
		{viewer: 3, server: "plex", media: "track", ended: "2026-12-18T12:00:00Z", source: "tautulli"},
	})
	require.NoError(t, s.syncPlayTimes(ctx))
	require.NoError(t, s.LinkAccount(ctx, owner, LinkedAccount{Kind: "silo", ServerID: "silo-install", AccountID: "s", Name: "Sam",
		Viewers: []LinkedViewer{{ServerID: "silo-install", NativeID: "mara", Name: "Mara", ServerName: "Home"}}}))
	require.NoError(t, s.LinkAccount(ctx, owner, LinkedAccount{Kind: "plex", AccountID: "p", Name: "Sam",
		Viewers: []LinkedViewer{{ServerID: "plex-machine", NativeID: "theo", Name: "Theo", ServerName: "Cinema"},
			{ServerID: "plex-other", NativeID: "sam", Name: "Sam", ServerName: "Other"}}}))
	require.Equal(t, personOf(t, s, 1), personOf(t, s, 2))
	require.NotNil(t, personOf(t, s, 1))
	_, err = db.ExecContext(ctx, `INSERT INTO linked_accounts(id, user_id, server_kind, server_id, account_id, name, created_at)
		VALUES (99, ?, 'plex', '', 'former', 'Alex', '2026-12-18T13:00:00Z'); DELETE FROM linked_accounts WHERE id=99`, requester.ID)
	require.NoError(t, err)
	snapshot := func(store *Store) []string {
		t.Helper()
		require.Empty(t, tableRows(t, store, "PRAGMA foreign_key_check"))
		return []string{
			tableRows(t, store, "SELECT * FROM users ORDER BY id"),
			tableRows(t, store, "SELECT * FROM linked_accounts ORDER BY id"),
			tableRows(t, store, "SELECT * FROM linked_viewers ORDER BY server_kind, server_id, native_id"),
			tableRows(t, store, "SELECT * FROM watch_people ORDER BY id"),
			tableRows(t, store, "SELECT * FROM watch_viewers ORDER BY id"),
			tableRows(t, store, "SELECT * FROM watch_plays ORDER BY id"),
		}
	}
	before := snapshot(s)
	_, err = db.ExecContext(ctx, "VACUUM INTO ?", backup)
	require.NoError(t, err)
	broken := migrationsBefore(t, 49)
	script := broken["migrations/0048_linked_profiles.sql"]
	script.Data = append(script.Data, []byte("SELECT * FROM missing_table;")...)
	require.ErrorContains(t, s.migrate(ctx, broken), "missing_table")
	require.Equal(t, "[47]", tableRows(t, s, "SELECT MAX(version) FROM schema_migrations"))
	require.Equal(t, before, snapshot(s))
	require.NoError(t, s.Close())

	current, err := openTestStore(ctx, path)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, current.Close()) })
	require.Equal(t, before, snapshot(current))
	require.Empty(t, tableRows(t, current, "SELECT * FROM profile_providers"))
	const insertLink = `INSERT INTO linked_accounts(user_id, server_kind, server_id, account_id, name, created_at)
		VALUES (?, ?, ?, 'profile', 'Alex', '2026-12-19T00:00:00Z') RETURNING id`
	for _, kind := range []string{"plex", "silo"} {
		_, err := current.db.ExecContext(ctx, insertLink, owner.ID, kind, "other")
		require.ErrorContains(t, err, "UNIQUE", "only one %s account per user", kind)
	}
	for _, kind := range []string{"jellyfin", "emby"} {
		for _, server := range []string{"home", "cabin"} {
			var linkID int64
			require.NoError(t, current.db.QueryRowContext(ctx, insertLink, requester.ID, kind, server).Scan(&linkID))
			_, err := current.db.ExecContext(ctx, `INSERT INTO linked_viewers(account_id, server_kind, server_id, native_id, server_name, name)
				VALUES (?, ?, ?, 'profile', ?, 'Alex')`, linkID, kind, server, server)
			require.NoError(t, err)
			got, err := current.UserByLinkedAccount(ctx, kind, server, "profile")
			require.NoError(t, err)
			require.Equal(t, requester, got)
			_, err = current.db.ExecContext(ctx, insertLink, owner.ID, kind, server)
			require.ErrorContains(t, err, "UNIQUE", "only one user per profile")
		}
	}
	links, err := current.ProfileLinks(ctx, requester.ID)
	require.NoError(t, err)
	require.Len(t, links, 4)
	require.Equal(t, int64(100), links[0].ID, "a deleted link ID must not be reused")
	require.Empty(t, tableRows(t, current, "PRAGMA foreign_key_check"))
	for _, tc := range []struct{ name, statement, constraint string }{
		{"one account per installation", "UPDATE linked_accounts SET server_id='home', account_id='other' WHERE server_id='cabin'", "UNIQUE"},
		{"one link per viewer", "UPDATE linked_viewers SET server_kind='jellyfin' WHERE server_kind='emby'", "UNIQUE"},
		{"account must exist", "UPDATE linked_viewers SET account_id=99", "FOREIGN KEY"},
		{"user must exist", "UPDATE linked_accounts SET user_id='missing' WHERE server_kind='emby'", "FOREIGN KEY"},
		{"unknown account provider", "UPDATE linked_accounts SET server_kind='unknown' WHERE server_kind='emby'", "CHECK"},
		{"unknown viewer provider", "UPDATE linked_viewers SET server_kind='unknown' WHERE server_kind='emby'", "CHECK"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := current.db.ExecContext(t.Context(), tc.statement)
			require.ErrorContains(t, err, tc.constraint)
		})
	}
	require.ErrorIs(t, current.UnlinkProfile(ctx, owner, links[0].ID), ErrAccountNotLinked)
	for i, link := range links {
		require.NoError(t, current.UnlinkProfile(ctx, requester, link.ID))
		remaining, err := current.ProfileLinks(ctx, requester.ID)
		require.NoError(t, err)
		require.ElementsMatch(t, links[i+1:], remaining)
	}
	require.Equal(t, before, snapshot(current))

	old, err := sql.Open("sqlite", "file:"+backup+"?mode=ro")
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, old.Close()) })
	restored := &Store{db: old}
	require.Equal(t, "[47]", tableRows(t, restored, "SELECT MAX(version) FROM schema_migrations"))
	require.Equal(t, before, snapshot(restored))
}

func TestProfileProviderFollowsItsConnection(t *testing.T) {
	ctx := t.Context()
	s, err := openTestStore(ctx, filepath.Join(t.TempDir(), "providers.db"))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, s.Close()) })
	const insert = `INSERT INTO profile_providers(connection_id, revision, server_id, label, public_id, allow_http, label_key)
		VALUES (?, ?, ?, ?, ?, FALSE, ?)`
	_, err = s.db.ExecContext(ctx, insert, "missing", "rev", "unknown", "Missing", "unused", "missing")
	require.ErrorContains(t, err, "FOREIGN KEY")
	var first string
	for _, name := range []string{"Home", "Cabin"} {
		c, err := s.CreateConnection(ctx, Connection{Uses: &groups.Uses{Requests: true, Playback: true, Refreshes: true}, Kind: "jellyfin", Name: name, URL: "https://" + name + ".test"}, "token")
		require.NoError(t, err)
		if first == "" {
			first = c.ID
		} else {
			_, err = s.db.ExecContext(ctx, insert, c.ID, c.Revision, name, "hOMe", "public-"+name, "home")
			require.ErrorContains(t, err, "UNIQUE")
			_, err = s.db.ExecContext(ctx, insert, c.ID, c.Revision, name, name, "public-Home", "cabin")
			require.ErrorContains(t, err, "UNIQUE")
		}
		_, err = s.db.ExecContext(ctx, insert, c.ID, c.Revision, name, name, "public-"+name, strings.ToLower(name))
		require.NoError(t, err)
	}
	_, err = s.db.ExecContext(ctx, insert, first, "other", "server", "duplicate", "unique-id", "other")
	require.ErrorContains(t, err, "UNIQUE")
	require.NoError(t, s.DeleteConnection(ctx, first))
	require.Equal(t, "[Cabin]", tableRows(t, s, "SELECT label FROM profile_providers"))
	require.Empty(t, tableRows(t, s, "PRAGMA foreign_key_check"))
}
