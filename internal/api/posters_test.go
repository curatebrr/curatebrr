// SPDX-License-Identifier: GPL-2.0-or-later

package api_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/api"
	"github.com/curatebrr/curatebrr/internal/auth"
	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
	"github.com/curatebrr/curatebrr/internal/store/storetest"
	"github.com/curatebrr/curatebrr/internal/watch"
)

// Plays and streams carry the arr poster of a matched movie or episode, and null for a title no
// arr has, a title whose arr offered no poster, a track without an artwork source and an unmatched item.
func TestPlaysAndStreamsCarryArrPosters(t *testing.T) {
	const moviePoster = "https://image.tmdb.org/t/p/w342/arrival.jpg"
	const seriesPoster = "https://artworks.thetvdb.com/banners/posters/371980-1.jpg"
	db, err := storetest.Open(t.Context(), filepath.Join(t.TempDir(), "posters.db"))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	_, err = db.CreateOwner(t.Context(), "owner", "owner", "unused")
	require.NoError(t, err)
	hash := sha256.Sum256([]byte("poster-key"))
	require.NoError(t, db.RotateAPIKey(t.Context(), "owner", hex.EncodeToString(hash[:])))
	at := time.Date(2026, 12, 11, 6, 0, 0, 0, time.UTC)
	for kind, titles := range map[string][]store.ArrTitle{
		"radarr": {
			{ID: 1, Key: "/Movies/Arrival", Name: "Arrival", Path: "/Movies/Arrival", ExternalID: "tmdb:329865", PosterURL: moviePoster, Files: []store.ArrFile{}},
			{ID: 2, Key: "/Movies/Bare", Name: "Bare", Path: "/Movies/Bare", ExternalID: "tmdb:2", Files: []store.ArrFile{}},
		},
		"sonarr": {{ID: 1, Key: "/TV/Severance", Name: "Severance", Path: "/TV/Severance", ExternalID: "tvdb:371980", PosterURL: seriesPoster, Files: []store.ArrFile{}}},
	} {
		source, err := db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Requests: true, Refreshes: true}, Kind: kind, URL: "http://" + kind}, "arr-token")
		require.NoError(t, err)
		require.NoError(t, db.SaveArrPoll(t.Context(), source, at, nil, titles, true))
	}
	silo, err := db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Playback: true}, Kind: "silo", Name: "Silo", URL: "http://example.test"}, "fake")
	require.NoError(t, err)
	require.NoError(t, db.BeginWatchSync(t.Context(), silo, "server"))

	type item struct {
		title     string
		mediaType string
		tmdbID    *int64
		tvdbID    *int64
		want      *string
	}
	items := []item{
		{"Arrival", "movie", new(int64(329865)), nil, new(moviePoster)},
		{"Chikhai Bardo", "episode", nil, new(int64(371980)), new(seriesPoster)},
		{"Bare", "movie", new(int64(2)), nil, nil},           // the arr offered no poster
		{"Not in an arr", "movie", new(int64(99)), nil, nil}, // no arr has it
		{"Reckoner", "track", nil, nil, nil},
		{"Home video", "movie", nil, nil, nil}, // unmatched
	}
	plays := make([]store.ViewerPlay, len(items))
	streams := make([]watch.Stream, len(items))
	for i, it := range items {
		plays[i] = store.ViewerPlay{Viewer: store.Viewer{NativeID: "u/p", Name: "Mara"}, Play: store.Play{
			ServerKind: "silo", ServerID: "server", NativeID: strconv.Itoa(i), Source: "silo", MediaType: new(it.mediaType),
			TMDBID: it.tmdbID, TVDBID: it.tvdbID, Title: new(it.title),
			StartedAt: "2026-12-05T00:00:00.000000000Z", EndedAt: "2026-12-05T0" + strconv.Itoa(len(items)-i) + ":00:00.000000000Z",
		}}
		streams[i] = watch.Stream{ID: "silo:" + strconv.Itoa(i), MediaType: new(it.mediaType), TMDBID: it.tmdbID, TVDBID: it.tvdbID, Title: new(it.title)}
	}
	require.NoError(t, db.SaveWatchPage(t.Context(), silo, "server", plays, nil, true))

	router, err := api.NewRouter(auth.New(db, false), nil, api.WithPlays(db, nil),
		api.WithStreams(fakeStreams{watch.StreamList{Items: streams, Servers: []watch.StreamServer{}, Count: new(len(streams))}}, nil, db))
	require.NoError(t, err)
	for _, path := range []string{"/api/plays?limit=8", "/api/streams"} {
		t.Run(path, func(t *testing.T) {
			req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil)
			req.Header.Set("X-API-Key", "poster-key")
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)
			require.Equal(t, http.StatusOK, w.Code, w.Body.String())
			var got struct {
				Items []map[string]any `json:"items"`
			}
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &got))
			require.Len(t, got.Items, len(items))
			for i, it := range items {
				poster, present := got.Items[i]["posterUrl"]
				require.True(t, present, "%s always carries posterUrl", it.title)
				if it.want == nil {
					require.Nil(t, poster, it.title)
				} else {
					require.Equal(t, *it.want, poster, it.title)
				}
			}
		})
	}

	chooseSources(t, db, groups.TVDBImages)
	for _, path := range []string{"/api/plays?limit=8", "/api/streams"} {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil)
		req.Header.Set("X-API-Key", "poster-key")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		require.Equal(t, 200, w.Code, w.Body.String())
		require.NotContains(t, w.Body.String(), moviePoster)
		require.Contains(t, w.Body.String(), seriesPoster)
	}
}
