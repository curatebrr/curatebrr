// SPDX-License-Identifier: GPL-2.0-or-later

package store

import (
	"database/sql"
	"path/filepath"
	"testing"
	"testing/fstest"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/groups"
)

func TestGroupInstallOrigin(t *testing.T) {
	ctx := t.Context()
	for _, tc := range []struct {
		name, origin     string
		owner, connected bool
	}{
		{"empty schema", "fresh", false, false},
		{"between versions without connections", "fresh", true, false},
		{"between versions with connections", "fresh", true, true},
		{"empty old database", "existing", false, false},
		{"previous owner", "existing", true, false},
		{"previous connections", "existing", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "groups.db")
			raw, err := sql.Open("sqlite", path)
			require.NoError(t, err)
			db := &Store{db: raw, now: time.Now}
			before := 54
			if tc.origin == "existing" {
				before = 52
			}
			require.NoError(t, db.migrate(ctx, migrationsBefore(t, before)))
			db.credentials, err = credentialCipher(path, false)
			require.NoError(t, err)
			if tc.owner {
				_, err = db.CreateOwner(ctx, "owner", "owner", "test-hash")
				require.NoError(t, err)
			}
			var arr Connection
			if tc.connected {
				arr = Connection{ID: "old", Kind: "radarr", Name: "Movies", URL: "http://movies.test"}
				url := db.credentials.Seal(nil, nil, []byte(arr.URL), []byte("old:url")) //nolint:gosec // NewGCMWithRandomNonce supplies the nonce internally.
				key := db.credentials.Seal(nil, nil, []byte("test-key"), []byte("old"))  //nolint:gosec // NewGCMWithRandomNonce supplies the nonce internally.
				_, err = db.db.ExecContext(ctx, `INSERT INTO connections(id,kind,name,url,profile_id,mapping_from,mapping_to,credential) VALUES('old','radarr','Movies',?,'','','',?)`, url, key)
				require.NoError(t, err)
				arr, err = db.Connection(ctx, arr.ID)
				require.NoError(t, err)
			}
			require.NoError(t, db.Close())
			providers := groups.Providers{Fanart: true}
			for range 2 {
				db, err = Open(ctx, path, WithProviders(providers))
				require.NoError(t, err)
				require.False(t, db.FreshSchema())
				snap, err := db.GroupSettings(ctx)
				require.NoError(t, err)
				require.Equal(t, tc.origin, snap.Origin)
				require.True(t, snap.View(providers).Chosen)
				require.False(t, snap.SetupPending)
				require.True(t, snap.Settings.Groups[groups.Playback].Enabled)
				require.Len(t, snap.Revisions, 3)
				require.False(t, snap.Settings.Sources[groups.TMDBAPI])
				require.True(t, snap.Settings.Sources[groups.Fanart])
				if tc.connected {
					require.Equal(t, groups.Uses{Requests: true, Refreshes: true}, snap.Settings.Connections[arr.ID])
					saved, err := db.Connection(ctx, arr.ID)
					require.NoError(t, err)
					require.Equal(t, arr, saved)
				}
				require.NoError(t, db.Close())
			}
		})
	}
}

func TestGroupSettingsRetainWorkAndFenceChanges(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "groups.db")
	db, err := openTestStore(ctx, path)
	require.NoError(t, err)
	server, err := db.CreateConnection(ctx, Connection{Uses: &groups.Uses{Requests: true, Playback: true, Refreshes: true}, Kind: "silo", Name: "Silo", URL: "http://silo.test", Libraries: []Library{{ID: "films", Paths: []string{"/Films"}}}, SelectedLibraries: []string{"films"}}, "key")
	require.NoError(t, err)
	require.NoError(t, db.BeginWatchSync(ctx, server, "s"))
	require.NoError(t, db.SaveWatchPage(ctx, server, "s", []ViewerPlay{siloViewerPlay("before", 1)}, nil, true))
	arr, err := db.CreateConnection(ctx, Connection{Uses: &groups.Uses{Requests: true, Refreshes: true}, Kind: "radarr", Name: "Radarr", URL: "http://radarr.test"}, "key")
	require.NoError(t, err)
	_, err = db.db.ExecContext(ctx, "INSERT INTO settings (key,value) VALUES (?,?)", "requests.radarr."+arr.ID, "saved defaults")
	require.NoError(t, err)
	at := time.Now().UTC()
	event := ArrEvent{HistoryID: 1, TitleID: 1, TitleKey: "/Films/One", Type: "downloadFolderImported", Date: at, Payload: []byte(`{"data":{"importedPath":"/Films/One/one.mkv"}}`)}
	require.NoError(t, db.SaveArrPoll(ctx, arr, at, []ArrEvent{event}, []ArrTitle{{ID: 1, Key: "/Films/One", Path: "/Films/One", Name: "One"}}, false))
	pending, err := db.PendingRefreshes(ctx)
	require.NoError(t, err)
	require.Len(t, pending, 1)
	before, err := db.GroupSettings(ctx)
	require.NoError(t, err)
	next := before.Settings
	next.Connections[server.ID] = groups.Uses{Playback: true}
	require.NoError(t, db.SaveGroupSettings(ctx, before, next))
	first, err := db.GroupSettings(ctx)
	require.NoError(t, err)
	next.Groups[groups.Requests].Options[groups.Discover] = false
	next.Connections[server.ID] = groups.Uses{Playback: true, Paused: true}
	next.Sources[groups.TMDBImages] = false
	require.NoError(t, db.SaveGroupSettings(ctx, first, next))
	require.ErrorIs(t, db.SaveGroupSettings(ctx, first, first.Settings), ErrGroupsChanged)
	require.NoError(t, db.Close())
	db, err = openTestStore(ctx, path)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	after, err := db.GroupSettings(ctx)
	require.NoError(t, err)
	require.True(t, after.View(groups.Providers{}).Chosen)
	require.Equal(t, next, after.Settings)
	require.Equal(t, map[groups.Group]int64{groups.Requests: before.Revisions[groups.Requests] + 2, groups.Playback: before.Revisions[groups.Playback] + 1, groups.Refreshes: before.Revisions[groups.Refreshes] + 1}, after.Revisions)
	require.NoError(t, db.SaveGroupSettings(ctx, after, next))
	again, err := db.GroupSettings(ctx)
	require.NoError(t, err)
	require.Equal(t, after, again)
	saved, err := db.Connection(ctx, arr.ID)
	require.NoError(t, err)
	require.Equal(t, arr, saved)
	require.Equal(t, "[saved defaults]", tableRows(t, db, "SELECT value FROM settings"))
	owed, err := db.PendingRefreshes(ctx)
	require.NoError(t, err)
	require.Equal(t, pending, owed)
	plays, err := db.Plays(ctx, 10, nil)
	require.NoError(t, err)
	require.Len(t, plays, 1)
	require.Equal(t, "before", plays[0].NativeID)
}

func TestGroupSourceEditDoesNotOverwriteNewerSettings(t *testing.T) {
	db, _ := siloSyncStore(t)
	ctx := t.Context()
	initial, err := db.GroupSettings(ctx)
	require.NoError(t, err)
	require.NoError(t, db.SaveGroupSettings(ctx, initial, initial.Settings))
	before, err := db.GroupSettings(ctx)
	require.NoError(t, err)
	next := before.Settings
	next.Sources[groups.TMDBImages] = false
	require.NoError(t, db.SaveGroupSettings(ctx, before, next))
	require.ErrorIs(t, db.SaveGroupSettings(ctx, before, initial.Settings), ErrGroupsChanged)
	current, err := db.GroupSettings(ctx)
	require.NoError(t, err)
	require.Equal(t, before.Revisions, current.Revisions)
	require.False(t, current.Settings.Sources[groups.TMDBImages])
}

func TestGroupActivationSurvivesInterruptedSetup(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "groups.db")
	providers := groups.Providers{TMDB: true, Fanart: true, Anchor: true}
	open := func() *Store {
		t.Helper()
		db, err := Open(ctx, path, WithProviders(providers))
		require.NoError(t, err)
		return db
	}
	raw, err := sql.Open("sqlite", path)
	require.NoError(t, err)
	failed := &Store{db: raw, now: time.Now}
	broken := migrationsBefore(t, 55)
	broken["migrations/0055_break.sql"] = &fstest.MapFile{Data: []byte("SELECT * FROM missing_table")}
	require.Error(t, failed.migrate(ctx, broken))
	require.NoError(t, raw.Close())

	db := open()
	first, err := db.OwnerGroups(ctx)
	require.NoError(t, err)
	require.True(t, first.SetupPending)
	require.True(t, first.Active)
	require.True(t, first.Settings.Groups[groups.Refreshes].Enabled)
	require.False(t, first.Settings.Groups[groups.Requests].Enabled)
	require.False(t, first.Settings.Groups[groups.Playback].Enabled)
	require.True(t, first.Settings.Groups[groups.Playback].Options[groups.Recording])
	require.Equal(t, "selected", first.BrowserSources())
	_, err = db.CreateOwner(ctx, "owner", "owner", "test-hash")
	require.NoError(t, err)
	require.NoError(t, db.Close())
	db = open()
	restored, err := db.OwnerGroups(ctx)
	require.NoError(t, err)
	require.Equal(t, first, restored)
	snap, err := db.GroupSettings(ctx)
	require.NoError(t, err)
	require.NoError(t, db.SaveGroupSettings(ctx, snap, snap.Settings))
	require.ErrorIs(t, db.SaveGroupSettings(ctx, snap, groups.Defaults(groups.Requests)), ErrGroupsChanged)
	require.NoError(t, db.Close())
	db = open()
	defer func() { require.NoError(t, db.Close()) }()
	saved, err := db.OwnerGroups(ctx)
	require.NoError(t, err)
	require.Equal(t, first.Settings, saved.Settings)
	require.False(t, saved.SetupPending)
	require.NotEqual(t, first.Version, saved.Version)
}

func TestConnectionUsesAtFirstReadAndAfterRestart(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "connections.db")
	now := time.Now().UTC()
	open := func() *Store {
		t.Helper()
		db, err := Open(ctx, path, WithProviders(groups.Providers{}), WithClock(func() time.Time { return now }))
		require.NoError(t, err)
		return db
	}
	db := open()
	snap, err := db.GroupSettings(ctx)
	require.NoError(t, err)
	require.NoError(t, db.SaveGroupSettings(ctx, snap, groups.Existing(groups.Providers{})))
	arr, err := db.CreateConnection(ctx, Connection{Kind: "radarr", URL: "http://arr.test", Uses: &groups.Uses{Requests: true, Refreshes: true}}, "key")
	require.NoError(t, err)
	for _, tc := range []struct {
		name          string
		uses          *groups.Uses
		play, refresh bool
	}{
		{"omitted", nil, false, false},
		{"sign-in only", &groups.Uses{}, false, false},
		{"paused", &groups.Uses{Playback: true, Refreshes: true, Paused: true}, false, false},
		{"refresh only", &groups.Uses{Refreshes: true}, false, true},
		{"play only", &groups.Uses{Playback: true}, true, false},
		{"mixed", &groups.Uses{Playback: true, Refreshes: true}, true, true},
	} {
		c, err := db.CreateConnection(ctx, Connection{Kind: "silo", Name: tc.name, URL: "http://server.test", Libraries: []Library{{ID: "tv"}}, SelectedLibraries: []string{"tv"}, Uses: tc.uses}, "key")
		require.NoError(t, err)
		for range 2 {
			rt, err := db.Runtime(ctx)
			require.NoError(t, err)
			require.Equal(t, tc.play, rt.Allows(groups.Playback, c.ID), tc.name)
			require.Equal(t, tc.refresh, rt.Allows(groups.Refreshes, c.ID), tc.name)
			require.False(t, rt.Allows(groups.Requests, c.ID))
			require.NoError(t, db.Close())
			db = open()
		}
	}
	defer func() { require.NoError(t, db.Close()) }()
	before, err := db.GroupSettings(ctx)
	require.NoError(t, err)
	arr.Uses = &groups.Uses{Requests: true}
	saved, err := db.UpdateConnection(ctx, arr, nil)
	require.NoError(t, err)
	require.Equal(t, arr.Revision, saved.Revision)
	require.Equal(t, arr.CredentialRevision, saved.CredentialRevision)
	require.Equal(t, arr.ArrGeneration, saved.ArrGeneration)
	during, err := db.Runtime(ctx)
	require.NoError(t, err)
	require.True(t, during.Allows(groups.Requests, arr.ID))
	require.False(t, during.Ready(groups.Refreshes))
	require.Equal(t, before.Revisions[groups.Refreshes]+1, during.Revisions[groups.Refreshes])
	require.Equal(t, before.Revisions[groups.Requests], during.Revisions[groups.Requests])
	require.ErrorIs(t, db.SaveGroupSettings(ctx, before, before.Settings), ErrGroupsChanged)
	now = now.Add(time.Hour)
	arr.Uses.Refreshes = true
	_, err = db.UpdateConnection(ctx, arr, nil)
	require.NoError(t, err)
	after, err := db.RuntimeHistory(ctx)
	require.NoError(t, err)
	require.Equal(t, now, after.Since(groups.Refreshes, arr.ID))
	require.True(t, after.Since(groups.Requests, arr.ID).IsZero())
}

func TestSavedGroupCombinationsOnRestart(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "groups.db")
	providers := groups.Providers{}
	open := func() *Store {
		t.Helper()
		db, err := Open(ctx, path, WithProviders(providers))
		require.NoError(t, err)
		return db
	}
	db := open()
	defer func() { require.NoError(t, db.Close()) }()
	fresh, err := db.OwnerGroups(ctx)
	require.NoError(t, err)
	require.True(t, fresh.SetupPending)
	require.Equal(t, groups.Defaults(), fresh.Settings)
	source, err := db.CreateConnection(ctx, Connection{Kind: "radarr", URL: "http://movies.invalid", Uses: &groups.Uses{Requests: true, Refreshes: true}}, "fixture")
	require.NoError(t, err)
	server, err := db.CreateConnection(ctx, Connection{Kind: "plex", URL: "http://plex.invalid", Uses: &groups.Uses{Playback: true, Refreshes: true}, Libraries: []Library{{ID: "movies", Paths: []string{"/Movies"}}}, SelectedLibraries: []string{"movies"}}, "fixture")
	require.NoError(t, err)
	for _, tc := range []struct{ requests, playback, refreshes bool }{
		{false, false, false}, {true, false, false}, {false, true, false}, {false, false, true},
		{true, true, false}, {true, false, true}, {false, true, true}, {true, true, true},
	} {
		snap, err := db.GroupSettings(ctx)
		require.NoError(t, err)
		next := snap.Settings
		for g, enabled := range map[groups.Group]bool{groups.Requests: tc.requests, groups.Playback: tc.playback, groups.Refreshes: tc.refreshes} {
			choice := next.Groups[g]
			choice.Enabled = enabled
			next.Groups[g] = choice
		}
		require.NoError(t, db.SaveGroupSettings(ctx, snap, next))
		require.NoError(t, db.Close())
		db = open()
		view, err := db.OwnerGroups(ctx)
		require.NoError(t, err)
		require.False(t, view.SetupPending)
		require.Equal(t, next, view.Settings)
		rt, err := db.Runtime(ctx)
		require.NoError(t, err)
		require.Equal(t, view.Resolved, rt.Resolution)
		require.Equal(t, tc.requests, rt.Allows(groups.Requests, source.ID))
		require.False(t, rt.Allows(groups.Requests, server.ID))
		require.Equal(t, tc.playback, rt.Allows(groups.Playback, server.ID))
		require.Equal(t, tc.refreshes, rt.Allows(groups.Refreshes, source.ID))
		require.Equal(t, tc.refreshes, rt.Allows(groups.Refreshes, server.ID))
	}
}

func TestProviderRestartKeepsEditVersion(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "groups.db")
	db, err := Open(ctx, path, WithProviders(groups.Providers{TMDB: true}))
	require.NoError(t, err)
	uses := groups.Uses{Requests: true}
	arr, err := db.CreateConnection(ctx, Connection{Kind: "radarr", Name: "Movies", URL: "http://movies.invalid", Uses: &uses}, "fixture")
	require.NoError(t, err)
	before, err := db.GroupSettings(ctx)
	require.NoError(t, err)
	settings := groups.Defaults(groups.Requests)
	settings.Sources[groups.TMDBAPI] = true
	settings.Connections[arr.ID] = uses
	require.NoError(t, db.SaveGroupSettings(ctx, before, settings))
	saved, err := db.OwnerGroups(ctx)
	require.NoError(t, err)
	require.True(t, saved.Resolved.VideoDiscovery)
	require.NoError(t, db.SaveTMDBKey(ctx, "fixture"))
	require.NoError(t, db.Close())

	for _, configured := range []bool{false, true} {
		db, err = Open(ctx, path, WithProviders(groups.Providers{TMDB: configured}))
		require.NoError(t, err)
		view, err := db.OwnerGroups(ctx)
		require.NoError(t, err)
		require.Equal(t, saved.Version, view.Version)
		require.Equal(t, configured, view.Resolved.VideoDiscovery)
		rt, err := db.Runtime(ctx)
		require.NoError(t, err)
		require.Equal(t, view.Resolved, rt.Resolution)
		require.ErrorIs(t, db.SaveGroupSettings(ctx, before, settings), ErrGroupsChanged)
		require.NoError(t, db.DeleteTMDBKey(ctx))
		require.NoError(t, db.Close())
	}
}
