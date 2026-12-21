// SPDX-License-Identifier: GPL-2.0-or-later

package arr_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/arr"
	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
)

func TestFullyStoppedPollRestoresInventoryOnceAcrossRestart(t *testing.T) {
	ctx := t.Context()
	file := filepath.Join(t.TempDir(), "test.db")
	now := time.Now().UTC().Add(-time.Hour)
	gap := now.Add(time.Minute)
	var snapshots int
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var response any
		switch r.URL.Path {
		case "/api/v3/movie":
			snapshots++
			response = []any{movie()}
		case "/api/v3/history/since":
			response = []any{map[string]any{"id": 12, "movieId": 7, "eventType": "downloadFolderImported", "date": gap, "movie": movie(), "data": map[string]any{"importedPath": "/Movies/Movie/current.mkv"}}}
		case "/api/v3/movie/7":
			response = movie()
		default:
			t.Errorf("unexpected read %s", r.URL)
			response = []any{}
		}
		assert.NoError(t, json.NewEncoder(w).Encode(response))
	}))
	defer remote.Close()
	db, err := store.Open(ctx, file, store.WithClock(func() time.Time { return now }))
	require.NoError(t, err)
	source, err := db.CreateConnection(ctx, store.Connection{Kind: "radarr", Name: "Movies", URL: remote.URL}, "key")
	require.NoError(t, err)
	_, err = db.CreateConnection(ctx, store.Connection{Kind: "silo", Name: "Movies server", URL: "http://silo.test", SelectedLibraries: []string{"1"}, Libraries: []store.Library{{ID: "1", Paths: []string{"/Movies"}}}}, "key")
	require.NoError(t, err)
	require.NoError(t, db.SaveArrPoll(ctx, source, now, nil, nil, true))
	choose := func(active bool) {
		snap, err := db.GroupSettings(ctx, groups.Providers{})
		require.NoError(t, err)
		snap.Settings.Connections[source.ID] = groups.Uses{Refreshes: active}
		require.NoError(t, db.SaveGroupSettings(ctx, snap, snap.Settings))
	}
	choose(false)
	require.NoError(t, arr.New(db, zerolog.Nop(), nil).Poll(ctx, source.ID))
	require.Zero(t, snapshots)
	now = gap.Add(time.Minute)
	choose(true)
	require.NoError(t, db.Close())
	db, err = store.Open(ctx, file)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	service := arr.New(db, zerolog.Nop(), nil)
	for range 2 {
		require.NoError(t, service.Poll(ctx, source.ID))
	}
	require.Equal(t, 1, snapshots)
	titles, err := db.ArrTitles(ctx, source.ID)
	require.NoError(t, err)
	require.Len(t, titles, 1)
	pending, err := db.PendingRefreshes(ctx)
	require.NoError(t, err)
	require.Empty(t, pending)
}
