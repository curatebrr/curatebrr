// SPDX-License-Identifier: GPL-2.0-or-later

package store

import (
	"database/sql"
	"path/filepath"
	"testing"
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
			var db *Store
			var err error
			if tc.origin == "existing" {
				raw, e := sql.Open("sqlite", path)
				require.NoError(t, e)
				db = &Store{db: raw, now: time.Now}
				require.NoError(t, db.migrate(ctx, migrationsBefore(t, 52)))
				db.credentials, err = credentialCipher(path, false)
				require.NoError(t, err)
			} else {
				db, err = Open(ctx, path)
				require.NoError(t, err)
				require.True(t, db.FreshSchema())
			}
			if tc.owner {
				_, err = db.CreateOwner(ctx, "owner", "owner", "test-hash")
				require.NoError(t, err)
			}
			var arr Connection
			if tc.connected && tc.origin == "existing" {
				arr = Connection{ID: "old", Kind: "radarr", Name: "Movies", URL: "http://movies.test"}
				url := db.credentials.Seal(nil, nil, []byte(arr.URL), []byte("old:url")) //nolint:gosec // NewGCMWithRandomNonce supplies the nonce internally.
				key := db.credentials.Seal(nil, nil, []byte("test-key"), []byte("old"))  //nolint:gosec // NewGCMWithRandomNonce supplies the nonce internally.
				_, err = db.db.ExecContext(ctx, `INSERT INTO connections(id,kind,name,url,profile_id,mapping_from,mapping_to,credential) VALUES('old','radarr','Movies',?,'','','',?)`, url, key)
				require.NoError(t, err)
				arr, err = db.Connection(ctx, arr.ID)
				require.NoError(t, err)
			} else if tc.connected {
				arr, err = db.CreateConnection(ctx, Connection{Kind: "radarr", Name: "Movies", URL: "http://movies.test"}, "test-key")
				require.NoError(t, err)
			}
			require.NoError(t, db.Close())
			for range 2 {
				db, err = Open(ctx, path)
				require.NoError(t, err)
				require.False(t, db.FreshSchema())
				snap, err := db.GroupSettings(ctx, groups.Providers{Fanart: true})
				require.NoError(t, err)
				require.Equal(t, tc.origin, snap.Origin)
				require.False(t, snap.Chosen)
				require.Empty(t, snap.Revisions)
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
	db, err := Open(ctx, path)
	require.NoError(t, err)
	server, err := db.CreateConnection(ctx, Connection{Kind: "silo", Name: "Silo", URL: "http://silo.test"}, "key")
	require.NoError(t, err)
	require.NoError(t, db.BeginWatchSync(ctx, server, "s"))
	require.NoError(t, db.SaveWatchPage(ctx, server, "s", []ViewerPlay{siloViewerPlay("before", 1)}, nil, true))
	arr, err := db.CreateConnection(ctx, Connection{Kind: "radarr", Name: "Radarr", URL: "http://radarr.test"}, "key")
	require.NoError(t, err)
	_, err = db.db.ExecContext(ctx, "INSERT INTO settings (key,value) VALUES (?,?)", "requests.radarr."+arr.ID, "saved defaults")
	require.NoError(t, err)
	at := time.Now().UTC()
	event := ArrEvent{HistoryID: 1, TitleID: 1, TitleKey: "/Films/One", Type: "downloadFolderImported", Date: at, Payload: []byte(`{"data":{"importedPath":"/Films/One/one.mkv"}}`)}
	require.NoError(t, db.SaveArrPoll(ctx, arr, at, []ArrEvent{event}, []ArrTitle{{ID: 1, Key: "/Films/One", Path: "/Films/One", Name: "One"}}, false))
	pending, err := db.PendingRefreshes(ctx)
	require.NoError(t, err)
	require.Len(t, pending, 1)
	before, err := db.GroupSettings(ctx, groups.Providers{})
	require.NoError(t, err)
	next := before.Settings
	next.Connections[server.ID] = groups.Uses{Playback: true}
	require.NoError(t, db.SaveGroupSettings(ctx, before, next))
	first, err := db.GroupSettings(ctx, groups.Providers{})
	require.NoError(t, err)
	next.Groups[groups.Requests].Options[groups.Discover] = false
	next.Connections[server.ID] = groups.Uses{Playback: true, Paused: true}
	next.Sources[groups.TMDBImages] = false
	require.NoError(t, db.SaveGroupSettings(ctx, first, next))
	require.ErrorIs(t, db.SaveGroupSettings(ctx, first, first.Settings), ErrGroupsChanged)
	require.NoError(t, db.Close())
	db, err = Open(ctx, path)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	after, err := db.GroupSettings(ctx, groups.Providers{TMDB: true, Fanart: true})
	require.NoError(t, err)
	require.True(t, after.Chosen)
	require.Equal(t, next, after.Settings)
	require.Equal(t, map[groups.Group]int64{groups.Requests: 2, groups.Playback: 2, groups.Refreshes: 1}, after.Revisions)
	require.NoError(t, db.SaveGroupSettings(ctx, after, next))
	again, err := db.GroupSettings(ctx, groups.Providers{})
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
	initial, err := db.GroupSettings(ctx, groups.Providers{})
	require.NoError(t, err)
	require.NoError(t, db.SaveGroupSettings(ctx, initial, initial.Settings))
	before, err := db.GroupSettings(ctx, groups.Providers{})
	require.NoError(t, err)
	next := before.Settings
	next.Sources[groups.TMDBImages] = false
	require.NoError(t, db.SaveGroupSettings(ctx, before, next))
	require.ErrorIs(t, db.SaveGroupSettings(ctx, before, initial.Settings), ErrGroupsChanged)
	current, err := db.GroupSettings(ctx, groups.Providers{})
	require.NoError(t, err)
	require.Equal(t, before.Revisions, current.Revisions)
	require.False(t, current.Settings.Sources[groups.TMDBImages])
}
