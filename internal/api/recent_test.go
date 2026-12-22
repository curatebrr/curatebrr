// SPDX-License-Identifier: GPL-2.0-or-later

package api_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/v2"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/api"
	"github.com/curatebrr/curatebrr/internal/auth"
	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
	"github.com/curatebrr/curatebrr/internal/store/storetest"
	"github.com/curatebrr/curatebrr/internal/watch"
)

type unavailablePosters struct{ *store.Store }

func (unavailablePosters) TitlePosters(context.Context, []string) (map[string]string, error) {
	return nil, errors.New("poster read failed")
}

func TestRecentlyAdded(t *testing.T) {
	ctx := t.Context()
	db, err := storetest.Open(ctx, filepath.Join(t.TempDir(), "recent.db"))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	_, err = db.CreateOwner(ctx, "owner", "owner", "unused")
	require.NoError(t, err)
	hash := sha256.Sum256([]byte("test"))
	require.NoError(t, db.RotateAPIKey(ctx, "owner", hex.EncodeToString(hash[:])))

	var mu sync.Mutex
	var reads []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodGet, r.Method)
		q := r.URL.Query()
		path := r.URL.Path
		if path == "/api/v2/catalog" {
			assert.Equal(t, "Bearer fake", r.Header.Get("Authorization"))
			assert.Equal(t, "-added_at", q.Get("sort"))
			assert.Equal(t, "20", q.Get("limit"))
			path += "/" + q.Get("library_id")
		} else {
			assert.Equal(t, "fake", r.Header.Get("X-Plex-Token"))
			assert.Equal(t, "20", q.Get("X-Plex-Container-Size"))
			assert.Equal(t, "1", q.Get("includeGuids"))
			assert.Equal(t, "addedAt:desc", q.Get("sort"))
			assert.Equal(t, "0", q.Get("X-Plex-Container-Start"))
		}
		mu.Lock()
		reads = append(reads, path)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch path {
		case "/api/v2/catalog/movies":
			assert.Equal(t, "movie", q.Get("type"))
			_, _ = fmt.Fprint(w, `{"items":[{"content_id":"movie-tmdb-4","type":"movie","title":"Arrival","added_at":"2026-12-12T12:00:00Z"}]}`)
		case "/api/v2/catalog/tv":
			assert.Equal(t, "episode", q.Get("type"))
			_, _ = fmt.Fprint(w, `{"items":[{"content_id":"episode-tvdb-42-2-7","type":"episode","series_title":"Severance","title":"Chikhai Bardo","added_at":"2026-12-12T13:00:00Z"},{"content_id":"other","series_id":"series-tvdb-42","type":"episode","season_number":0,"episode_number":8,"tvdb_id":"12345"}]}`)
		case "/library/sections/1/all":
			assert.Equal(t, "1", q.Get("type"))
			movies := make([]map[string]any, 20)
			for i := range movies {
				movies[i] = map[string]any{"ratingKey": strconv.Itoa(i), "type": "movie", "guid": "tmdb://" + strconv.Itoa(i+4), "addedAt": 1700000000 - i}
			}
			assert.NoError(t, json.MarshalWrite(w, map[string]any{"MediaContainer": map[string]any{"Metadata": movies}}))
		case "/library/sections/2/all":
			assert.Equal(t, "4", q.Get("type"))
			_, _ = fmt.Fprint(w, `{"MediaContainer":{"Metadata":[{"ratingKey":"91","type":"episode","grandparentGuid":"plex://show/severance","parentIndex":2,"index":7,"Guid":[{"id":"tvdb://999"}]}]}}`)
		case "/library/sections/3/all":
			assert.Equal(t, "9", q.Get("type"))
			_, _ = fmt.Fprint(w, `{"MediaContainer":{"Metadata":[{"ratingKey":"92","type":"album","parentTitle":"Radiohead","title":"In Rainbows","addedAt":1760000000}]}}`)
		case "/library/sections/down/all":
			w.WriteHeader(http.StatusServiceUnavailable)
		default:
			t.Errorf("unexpected upstream call %s", r.URL)
		}
	}))
	defer server.Close()
	plex, err := db.CreateConnection(ctx, store.Connection{Uses: &groups.Uses{Requests: true, Playback: true, Refreshes: true, RecentlyAdded: true}, Kind: "plex", URL: server.URL, Libraries: []store.Library{
		{ID: "1", Type: "movie"}, {ID: "2", Type: "show"}, {ID: "3", Type: "artist"}, {ID: "down", Type: "movie"}, {ID: "private", Type: "movie"},
	}, SelectedLibraries: []string{"1", "2", "3", "down"}}, "fake")
	require.NoError(t, err)
	require.NoError(t, db.RecordPlexGUIDs(ctx, plex.ID, []store.PlexGUID{{LibraryID: "2", Identity: "tvdb:42", GUID: "plex://show/severance"}}, time.Now()))
	_, err = db.CreateConnection(ctx, store.Connection{Uses: &groups.Uses{Requests: true, Playback: true, Refreshes: true, RecentlyAdded: true}, Kind: "silo", URL: server.URL, ProfileID: "1", Libraries: []store.Library{
		{ID: "movies", Type: "movies"}, {ID: "tv", Type: "series"}, {ID: "private", Type: "movies"},
	}, SelectedLibraries: []string{"movies", "tv"}}, "fake")
	require.NoError(t, err)
	artists := &fakeArtists{ids: map[string]string{"radiohead": "radiohead-id"}}
	router, err := api.NewRouter(auth.New(db, false), nil, api.WithRecentlyAdded(watch.New(db, zerolog.Nop(), nil), artists, db, zerolog.Nop()))
	require.NoError(t, err)
	for _, tc := range []struct {
		name, filter, key    string
		status, count, calls int
	}{
		{"signed out", "", "", 401, 0, 0},
		{"invalid filter", "track", "test", 400, 0, 0},
		{"newest across selected libraries", "", "test", 200, 20, 6},
		{"movies", "movie", "test", 200, 20, 3},
		{"episodes", "episode", "test", 200, 2, 2},
		{"albums", "album", "test", 200, 1, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/recently-added?mediaType="+tc.filter, nil)
			req.Header.Set("X-API-Key", tc.key)
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)
			require.Equal(t, tc.status, w.Code, w.Body.String())
			mu.Lock()
			assert.Len(t, reads, tc.calls)
			reads = nil
			mu.Unlock()
			if tc.status != 200 {
				return
			}
			var body struct {
				Items []struct {
					watch.Addition `json:",inline"`
					ArtistID       *string `json:"artistId"`
				} `json:"items"`
				Unavailable []string `json:"unavailable"`
			}
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
			require.Len(t, body.Items, tc.count)
			first := body.Items[0]
			switch tc.filter {
			case "":
				assert.Equal(t, new("Chikhai Bardo"), first.Title)
				assert.Equal(t, new("Arrival"), body.Items[1].Title)
				assert.Equal(t, new("In Rainbows"), body.Items[2].Title)
				assert.Equal(t, []string{"plex"}, body.Unavailable)
			case "movie":
				assert.Equal(t, new(int64(4)), first.TMDBID)
				assert.ElementsMatch(t, []string{"silo", "plex"}, first.Servers)
				assert.Equal(t, new(int64(23)), body.Items[19].TMDBID)
			case "episode":
				assert.Equal(t, new(int64(42)), first.TVDBID)
				assert.ElementsMatch(t, []string{"silo", "plex"}, first.Servers)
				assert.Equal(t, new(int64(0)), body.Items[1].SeasonNumber)
				assert.Equal(t, new(int64(42)), body.Items[1].TVDBID)
				assert.Nil(t, body.Items[1].AddedAt)
				assert.Nil(t, body.Items[1].Title)
			case "album":
				assert.Equal(t, new("radiohead-id"), first.ArtistID)
				assert.Equal(t, new("Radiohead"), first.Artist)
			}
		})
	}
	t.Run("poster failure preserves additions", func(t *testing.T) {
		handler, err := api.NewRouter(auth.New(db, false), nil, api.WithRecentlyAdded(watch.New(db, zerolog.Nop(), nil), artists, unavailablePosters{db}, zerolog.Nop()))
		require.NoError(t, err)
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/recently-added?mediaType=movie", nil)
		req.Header.Set("X-API-Key", "test")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		assert.Contains(t, w.Body.String(), `"title":"Arrival"`)
		assert.Contains(t, w.Body.String(), `"posterUrl":null`)
		assert.NotContains(t, w.Body.String(), "poster read failed")
	})
}
