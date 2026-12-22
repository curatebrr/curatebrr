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
	"github.com/curatebrr/curatebrr/internal/store/storetest"
)

func TestFullyStoppedPollRestoresInventoryOnceAcrossRestart(t *testing.T) {
	for _, tc := range []struct {
		name                     string
		offset                   time.Duration
		pauseSource, pauseServer bool
		owed                     bool
	}{
		{"uninterrupted", -2 * time.Minute, false, false, true},
		{"source before pause", -2 * time.Minute, true, false, false},
		{"source during pause", -30 * time.Second, true, false, false},
		{"source at resume", 0, true, false, true},
		{"server before pause", -2 * time.Minute, false, true, false},
		{"server during pause", -30 * time.Second, false, true, false},
		{"server at resume", 0, false, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			file := filepath.Join(t.TempDir(), "test.db")
			now := time.Now().UTC().Add(-time.Hour)
			resume := now.Add(3 * time.Minute)
			imported := resume.Add(tc.offset)
			var snapshots int
			remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var response any
				switch r.URL.Path {
				case "/api/v3/movie":
					snapshots++
					response = []any{movie()}
				case "/api/v3/history/since":
					response = []any{map[string]any{"id": 12, "movieId": 7, "eventType": "downloadFolderImported", "date": imported, "movie": movie(), "data": map[string]any{"importedPath": "/Movies/Movie/current.mkv"}}}
				case "/api/v3/movie/7":
					response = movie()
				default:
					t.Errorf("unexpected read %s", r.URL)
					response = []any{}
				}
				assert.NoError(t, json.NewEncoder(w).Encode(response))
			}))
			defer remote.Close()
			db, err := storetest.Open(ctx, file, store.WithClock(func() time.Time { return now }))
			require.NoError(t, err)
			source, err := db.CreateConnection(ctx, store.Connection{Uses: &groups.Uses{Requests: true, Refreshes: true}, Kind: "radarr", Name: "Movies", URL: remote.URL}, "key")
			require.NoError(t, err)
			server, err := db.CreateConnection(ctx, store.Connection{Uses: &groups.Uses{Requests: true, Refreshes: true}, Kind: "silo", Name: "Movies server", URL: "http://silo.test", SelectedLibraries: []string{"1"}, Libraries: []store.Library{{ID: "1", Paths: []string{"/Movies"}}}}, "key")
			require.NoError(t, err)
			require.NoError(t, db.SaveArrPoll(ctx, source, now, nil, nil, true))
			other, err := db.CreateConnection(ctx, store.Connection{Uses: &groups.Uses{Requests: true, Refreshes: true}, Kind: "silo", Name: "Other server", URL: "http://other.test", SelectedLibraries: server.SelectedLibraries, Libraries: server.Libraries}, "other")
			require.NoError(t, err)
			choose := func(paused bool) {
				snap, err := db.GroupSettings(ctx, groups.Providers{})
				require.NoError(t, err)
				snap.Settings.Connections[source.ID] = groups.Uses{Refreshes: true, Paused: paused && tc.pauseSource}
				snap.Settings.Connections[server.ID] = groups.Uses{Refreshes: true, Paused: paused && tc.pauseServer}
				require.NoError(t, db.SaveGroupSettings(ctx, snap, snap.Settings))
			}
			choose(false)
			now = resume.Add(-time.Minute)
			choose(true)
			if tc.pauseSource {
				require.NoError(t, arr.New(db, zerolog.Nop(), nil).Poll(ctx, source.ID))
				require.Zero(t, snapshots)
			}
			now = resume
			choose(false)
			require.NoError(t, db.Close())
			db, err = storetest.Open(ctx, file)
			require.NoError(t, err)
			t.Cleanup(func() { require.NoError(t, db.Close()) })
			service := arr.New(db, zerolog.Nop(), nil)
			for range 2 {
				require.NoError(t, service.Poll(ctx, source.ID))
			}
			wantSnapshots := 0
			if tc.pauseSource {
				wantSnapshots = 1
			}
			require.Equal(t, wantSnapshots, snapshots)
			titles, err := db.ArrTitles(ctx, source.ID)
			require.NoError(t, err)
			require.Len(t, titles, 1)
			pending, err := db.PendingRefreshes(ctx)
			require.NoError(t, err)
			events, err := db.ArrEvents(ctx, source.ID)
			require.NoError(t, err)
			require.Len(t, events, 1)
			require.Equal(t, int64(12), events[0].HistoryID)
			if tc.pauseSource && !tc.owed {
				require.Empty(t, pending)
				return
			}
			require.Len(t, pending, 1)
			rt, err := db.Runtime(ctx)
			require.NoError(t, err)
			require.Equal(t, tc.owed, rt.Owed(server.ID, pending[0]))
			require.True(t, rt.Owed(other.ID, pending[0]))
		})
	}
}
