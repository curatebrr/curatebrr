// SPDX-License-Identifier: GPL-2.0-or-later

package watch

import (
	"encoding/json/v2"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
	"github.com/curatebrr/curatebrr/internal/store/storetest"
)

// siloHistory answers as the Silo installation "server" with items as one complete history page.
func siloHistory(t *testing.T, items ...any) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/system/identity":
			assert.NoError(t, json.MarshalWrite(w, map[string]string{"server_id": "server"}))
		case "/api/v2/admin/playback-history/capabilities":
			assert.NoError(t, json.MarshalWrite(w, map[string]bool{"available": true}))
		default:
			assert.NoError(t, json.MarshalWrite(w, map[string]any{"items": items, "page": map[string]any{"has_more": false}}))
		}
	}
}

func siloStore(t *testing.T, url string) (*store.Store, store.Connection) {
	t.Helper()
	db, err := storetest.Open(t.Context(), filepath.Join(t.TempDir(), "watch.db"))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	c, err := db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Playback: true}, Kind: "silo", Name: "Silo", URL: url}, "fake")
	require.NoError(t, err)
	return db, c
}

func TestHistoryReportedValuesSurviveStorage(t *testing.T) {
	for _, tc := range []struct {
		name, fixture string
		changes       map[string]any
		want          map[string]any
	}{
		{"old end position", "build-1353", nil, map[string]any{"watchedSeconds": nil, "endPositionSeconds": float64(3600), "measured": nil, "pausedSeconds": nil, "startPositionSeconds": nil, "platform": nil, "clientIp": nil, "durationSeconds": 5400.5, "completed": true, "player": nil, "streamLocation": nil, "seriesTitle": nil, "tmdbId": nil, "viewerName": "Laura"}},
		{"measured", "main", nil, map[string]any{"watchedSeconds": float64(120), "endPositionSeconds": float64(3600), "measured": true, "pausedSeconds": float64(15), "startPositionSeconds": float64(3480), "durationSeconds": 5400.5, "completed": true, "platform": "iOS", "clientIp": "2001:db8::7", "player": nil, "streamLocation": nil, "seriesTitle": nil, "tmdbId": nil, "viewerName": "Laura"}},
		{"profile name absent", "main", map[string]any{"profile_id": "p-unnamed", "profile_name": ""}, map[string]any{"viewerName": "laura"}},
		{"unmeasured", "main", map[string]any{"measured": false}, map[string]any{"watchedSeconds": nil, "measured": false}},
		{"measurement absent", "main", map[string]any{"measured": nil}, map[string]any{"watchedSeconds": nil, "measured": nil}},
		{"played seconds null", "main", map[string]any{"played_seconds": nil}, map[string]any{"watchedSeconds": nil, "measured": true}},
		{"removed item", "main", map[string]any{"media_title": "", "media_type": "", "media_item_id": "gone"}, map[string]any{"title": nil, "mediaType": nil}},
		{"no item", "main", map[string]any{"media_type": "", "media_item_id": ""}, map[string]any{"mediaType": nil, "nativeItemId": nil}},
		{"derived type", "main", map[string]any{"media_type": "", "media_item_id": "movie-tmdb-12"}, map[string]any{"mediaType": "movie", "tmdbId": float64(12)}},
		{"TMDB ID out of range", "main", map[string]any{"media_item_id": "movie-tmdb-999999999999999999999999"}, map[string]any{"mediaType": "movie", "tmdbId": nil}},
		{"episode", "main", map[string]any{"media_type": "", "media_item_id": "episode-tvdb-4-0-2"}, map[string]any{"mediaType": "episode", "tvdbId": float64(4), "seasonNumber": float64(0), "episodeNumber": float64(2)}},
		{"series", "main", map[string]any{"media_type": "", "media_item_id": "series-tvdb-4"}, map[string]any{"mediaType": nil, "tvdbId": float64(4), "nativeItemId": "series-tvdb-4"}},
		{"reported series", "main", map[string]any{"media_type": "series", "media_item_id": "series-tvdb-4"}, map[string]any{"mediaType": "other", "tvdbId": float64(4)}},
		{"series with a TMDB ID", "main", map[string]any{"media_type": "series", "media_item_id": "series-tmdb-9"}, map[string]any{"mediaType": "other"}},
		{"movie with an IMDb ID", "main", map[string]any{"media_type": "movie", "media_item_id": "movie-imdb-tt123"}, map[string]any{"mediaType": "movie"}},
		{"track", "main", map[string]any{"media_type": "track", "media_item_id": "track-7"}, map[string]any{"mediaType": "track"}},
		{"audio", "main", map[string]any{"media_type": "audio"}, map[string]any{"mediaType": "track"}},
		{"unknown type", "main", map[string]any{"media_type": "audiobook"}, map[string]any{"mediaType": "other"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data, err := os.ReadFile("../silo/testdata/watch/" + tc.fixture + ".json")
			require.NoError(t, err)
			var fixture struct {
				Items []map[string]any `json:"items"`
			}
			require.NoError(t, json.Unmarshal(data, &fixture))
			item := fixture.Items[0]
			for key, value := range tc.changes {
				item[key] = value
			}
			remote := httptest.NewServer(siloHistory(t, item))
			defer remote.Close()
			db, c := siloStore(t, remote.URL)
			service := New(db, zerolog.Nop(), nil, WithSiloReadInterval(0))
			for range 2 {
				require.NoError(t, service.Poll(t.Context(), c.ID))
			}
			plays, err := db.Plays(t.Context(), 50, nil)
			require.NoError(t, err)
			require.Len(t, plays, 1)
			viewer, err := db.ResolveStreamViewer(t.Context(), store.ViewerKey{ServerKind: "silo", ServerID: "server", NativeID: "9007199254740993/" + item["profile_id"].(string)})
			require.NoError(t, err)
			require.Equal(t, new(plays[0].ViewerID), viewer.ID)
			data, err = json.Marshal(plays[0])
			require.NoError(t, err)
			var actual map[string]any
			require.NoError(t, json.Unmarshal(data, &actual))
			// Every title identity field a row does not name stays unreported, and a
			// reported item ID is kept as the native ID.
			want := map[string]any{"tmdbId": nil, "tvdbId": nil, "seasonNumber": nil, "episodeNumber": nil, "nativeItemId": nil}
			if id, _ := item["media_item_id"].(string); id != "" {
				want["nativeItemId"] = id
			}
			maps.Copy(want, tc.want)
			for key, value := range want {
				require.Contains(t, actual, key)
				require.Equal(t, value, actual[key], key)
			}
		})
	}
}

func TestMalformedRowsDoNotBlockHistory(t *testing.T) {
	for _, field := range []string{"session_id", "user_id", "started_at", "reversed times"} {
		t.Run(field, func(t *testing.T) {
			data, err := json.Marshal(historyEntry("bad", 1))
			require.NoError(t, err)
			var bad map[string]any
			require.NoError(t, json.Unmarshal(data, &bad))
			if field == "reversed times" {
				bad["ended_at"] = "2025-01-01T00:00:00Z"
			} else {
				bad[field] = ""
			}
			remote := httptest.NewServer(siloHistory(t, bad, historyEntry("good", 2)))
			defer remote.Close()
			db, c := siloStore(t, remote.URL)
			require.NoError(t, New(db, zerolog.Nop(), nil, WithSiloReadInterval(0)).Poll(t.Context(), c.ID))
			plays, err := db.Plays(t.Context(), 50, nil)
			require.NoError(t, err)
			require.Len(t, plays, 1)
			require.Equal(t, "good", plays[0].NativeID)
			state, err := db.WatchSync(t.Context(), c.ID)
			require.NoError(t, err)
			require.Equal(t, "OK, 1 malformed row skipped", state.LastStatus)
			require.Nil(t, state.LastError)
			require.NotNil(t, state.BackfilledAt)
		})
	}
}

func TestIdentityFailureUpdatesStatusWithConnectionFence(t *testing.T) {
	for _, mode := range []string{"first poll", "previous OK", "connection changed"} {
		t.Run(mode, func(t *testing.T) {
			var db *store.Store
			var c store.Connection
			var recovered atomic.Bool
			answer := siloHistory(t)
			remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if recovered.Load() {
					answer(w, r)
					return
				}
				if mode == "connection changed" {
					changed := c
					changed.URL = "http://changed.test"
					_, err := db.UpdateConnection(t.Context(), changed, nil)
					assert.NoError(t, err)
				}
				w.WriteHeader(http.StatusServiceUnavailable)
			}))
			defer remote.Close()
			db, c = siloStore(t, remote.URL)
			if mode != "first poll" {
				require.NoError(t, db.BeginWatchSync(t.Context(), c, "server"))
				require.NoError(t, db.SaveWatchStatus(t.Context(), c, "OK", nil))
			}
			service := New(db, zerolog.Nop(), nil, WithSiloReadInterval(0))
			err := service.Poll(t.Context(), c.ID)
			require.Error(t, err)
			state, readErr := db.WatchSync(t.Context(), c.ID)
			require.NoError(t, readErr)
			if mode == "connection changed" {
				require.ErrorIs(t, err, store.ErrConnectionChanged)
				require.Equal(t, "OK", state.LastStatus)
				return
			}
			require.Equal(t, "Error", state.LastStatus)
			require.NotNil(t, state.LastError)
			if mode == "first poll" {
				require.Nil(t, state.ServerID)
			}

			recovered.Store(true)
			require.NoError(t, service.Poll(t.Context(), c.ID))
			state, readErr = db.WatchSync(t.Context(), c.ID)
			require.NoError(t, readErr)
			require.Equal(t, "OK", state.LastStatus)
			require.Equal(t, new("server"), state.ServerID)
			require.NotNil(t, state.BackfilledAt)
		})
	}
}
