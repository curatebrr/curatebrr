// SPDX-License-Identifier: GPL-2.0-or-later

package api_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
)

func TestManagedCollectionTags(t *testing.T) {
	var edits []int64
	var monitors int
	rejectTag := false
	managed := map[int64][]int{1: {42}, 2: {42, 2}}
	f := newMovieAPI(t, requestTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host == "api.themoviedb.org" {
			return radarrResponse(200, `{"id":10,"name":"Pair","parts":[{"id":1,"original_language":"en"},{"id":2,"original_language":"ko"}]}`), nil
		}
		require.Equal(t, "radarr.invalid", r.URL.Host)
		switch r.Method + " " + r.URL.Path {
		case "GET /base/api/v3/tag":
			return radarrResponse(200, `[{"id":2,"label":"shared"},{"id":5,"label":"family"}]`), nil
		case "GET /base/api/v3/movie":
			var id int64
			_, err := fmt.Sscan(r.URL.Query().Get("tmdbId"), &id)
			require.NoError(t, err)
			require.Contains(t, managed, id)
			data, err := json.Marshal([]map[string]any{{"id": id + 30, "tmdbId": id, "tags": managed[id], "hasFile": true}})
			require.NoError(t, err)
			return radarrResponse(200, string(data)), nil
		case "GET /base/api/v3/rootfolder":
			return radarrResponse(200, `[{"id":1,"path":"/movies"}]`), nil
		case "GET /base/api/v3/qualityprofile":
			return radarrResponse(200, `[{"id":4,"name":"Movies"}]`), nil
		case "GET /base/api/v3/collection":
			return radarrResponse(200, `[{"id":8,"tmdbId":10,"monitored":true}]`), nil
		case "PUT /base/api/v3/movie/editor":
			var update struct {
				IDs   []int64 `json:"movieIds"`
				Tags  []int   `json:"tags"`
				Apply string  `json:"applyTags"`
			}
			require.NoError(t, json.NewDecoder(r.Body).Decode(&update))
			require.Equal(t, "add", update.Apply)
			require.Len(t, update.IDs, 1)
			id := update.IDs[0] - 30
			if id == 2 && rejectTag {
				return radarrResponse(503, "unavailable"), nil
			}
			edits = append(edits, id)
			managed[id] = append(managed[id], update.Tags...)
			return radarrResponse(200, "[]"), nil
		case "PUT /base/api/v3/collection":
			monitors++
			return radarrResponse(200, "[]"), nil
		}
		t.Fatalf("unexpected %s %s", r.Method, r.URL)
		return nil, nil
	}))
	require.NoError(t, f.db.SaveTMDBKey(t.Context(), "fixture"))
	one, two := store.RequestTag{ID: 2, Label: "shared"}, store.RequestTag{ID: 5, Label: "family"}
	rule := store.RequestRule{Kind: "movie", Name: "English", OriginalLanguage: "en", ConnectionID: f.connection.ID, Tags: []store.RequestTag{one}}
	f.setRoutes(rule)
	input := map[string]any{"connectionId": f.connection.ID, "tmdbId": 1, "collectionId": 10, "live": true}
	p := f.previewRoute(input)
	require.Contains(t, p.Problem, "tags differ")
	require.Empty(t, p.RouteToken)
	input["overrideConnectionId"], input["tagConnectionId"], input["tagGeneration"] = f.connection.ID, f.connection.ID, 0
	input["tags"] = []store.RequestTag{two, one, one}
	p = f.previewRoute(input)
	require.NotEmpty(t, p.RouteToken, p.Problem)
	delete(input, "live")
	input["routeToken"] = p.RouteToken
	input["tags"] = []store.RequestTag{one}
	require.Equal(t, 409, f.call("POST", "/api/requests", input, true).Code)
	require.Empty(t, edits)
	require.Zero(t, monitors)
	input["tags"] = []store.RequestTag{one, two}
	for range 2 {
		w := f.call("POST", "/api/requests", input, true)
		require.Equal(t, 200, w.Code, w.Body.String())
		require.NotContains(t, w.Body.String(), `"failed"`)
		require.Equal(t, []int64{1, 2}, edits)
		require.Equal(t, []int{42, 2, 5}, managed[1])
		require.Equal(t, managed[1], managed[2])
	}
	require.Equal(t, 2, monitors)
	managed[2] = []int{42}
	rejectTag = true
	w := f.call("POST", "/api/requests", input, true)
	require.Equal(t, 200, w.Code, w.Body.String())
	var result struct {
		Collection struct {
			TagFailures []int64
			Monitoring  string
		}
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &result))
	require.Equal(t, []int64{2}, result.Collection.TagFailures)
	require.Equal(t, "monitored", result.Collection.Monitoring)
	require.Equal(t, 3, monitors)
	rejectTag = false
	w = f.call("POST", "/api/requests", input, true)
	require.Equal(t, 200, w.Code, w.Body.String())
	require.NotContains(t, w.Body.String(), "tagFailures")
	require.Equal(t, []int64{1, 2, 2}, edits)
	require.Equal(t, managed[1], managed[2])
}

func TestManagedSeriesTags(t *testing.T) {
	server := newSonarrFixture(t, true, "standard")
	server.series.Monitored = true
	edits := 0
	f := newMovieAPI(t, requestTransport(func(r *http.Request) (*http.Response, error) {
		if r.Method == "PUT" && r.URL.Path == "/base/api/v3/series/editor" {
			edits++
			data, err := io.ReadAll(r.Body)
			require.NoError(t, err)
			require.JSONEq(t, `{"seriesIds":[31],"tags":[2],"applyTags":"add"}`, string(data))
			server.series.Tags = append(server.series.Tags, 2)
			return radarrResponse(200, "[]"), nil
		}
		return server.remote(r)
	}))
	tv, err := f.db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Requests: true}, Kind: "sonarr", Name: "TV", URL: "http://sonarr.invalid/base"}, "request-secret")
	require.NoError(t, err)
	f.serveTags("sonarr.invalid", "/base/api/v3/tag")
	rule := store.RequestRule{Name: "TV", Kind: "tv", ConnectionID: tv.ID, Tags: []store.RequestTag{{ID: 2, Label: "shared"}}}
	f.setRoutes(rule)
	input := map[string]any{"connectionId": tv.ID, "tvdbId": 1234, "seriesType": "standard", "live": true}
	p := f.previewRoute(input)
	require.True(t, p.Managed)
	delete(input, "live")
	input["routeToken"], input["seasons"] = p.RouteToken, []int{1}
	rule.Tags = nil
	f.setRoutes(rule)
	require.Equal(t, 409, f.call("POST", "/api/requests", input, true).Code)
	require.Zero(t, edits)
	rule.Tags = []store.RequestTag{{ID: 2, Label: "shared"}}
	f.setRoutes(rule)
	for range 2 {
		w := f.call("POST", "/api/requests", input, true)
		require.Equal(t, 200, w.Code, w.Body.String())
		require.Equal(t, 1, edits)
		require.Equal(t, []int{42, 2}, server.series.Tags)
		require.Zero(t, server.adds)
	}
}

func TestManagedArtistTags(t *testing.T) {
	server := &musicRemote{t: t, releaseType: "Album", artist: musicArtist(true)}
	server.artist["tags"] = []int{42}
	f, c := newMusicAPI(t, server)
	f.serveTags("lidarr.invalid", "/base/api/v1/tag")
	f.setRoutes(store.RequestRule{Name: "Artist", Kind: "music", ConnectionID: c.ID, Tags: []store.RequestTag{{ID: 5, Label: "family"}}})
	input := map[string]any{"connectionId": c.ID, "artistMbid": musicArtistID}
	input["routeToken"] = f.previewRoute(input).RouteToken
	for range 2 {
		w := f.call("POST", "/api/requests", input, true)
		require.Equal(t, 200, w.Code, w.Body.String())
		require.Equal(t, []any{float64(42), float64(5)}, server.artist["tags"])
		require.Len(t, server.artistUpdates, 1)
		require.Empty(t, server.artistAdds)
	}
}

func TestWaitingMusicTagRecovery(t *testing.T) {
	for _, outcome := range []string{"retry", "renamed", "replaced"} {
		t.Run(outcome, func(t *testing.T) {
			server := &musicRemote{t: t, releaseType: "Album"}
			f, c := newMusicAPI(t, server)
			id := submitWaitingMusic(t, f, c, "artistMbid", musicArtistID)
			server.artist["tags"] = []int{42}
			edits := 0
			f.transport = requestTransport(func(r *http.Request) (*http.Response, error) {
				if r.URL.Path == "/base/api/v1/artist/editor" {
					edits++
					return radarrResponse(503, "unavailable"), nil
				}
				return server.RoundTrip(r)
			})
			catalog := f.serveTags("lidarr.invalid", "/base/api/v1/tag")
			f.setRoutes(store.RequestRule{Name: "Music", Kind: "music", ConnectionID: c.ID, Tags: []store.RequestTag{{ID: 2, Label: "shared"}}})
			input := map[string]any{"connectionId": c.ID, "artistMbid": musicArtistID, "tags": []store.RequestTag{{ID: 5, Label: "family"}}, "tagConnectionId": c.ID, "tagGeneration": 0}
			input["routeToken"] = f.previewRoute(input).RouteToken
			w := f.call("POST", "/api/requests", input, true)
			require.Equal(t, 502, w.Code, w.Body.String())
			require.Equal(t, 1, edits)
			assertMusicState(t, f, id, "waiting", "503")
			server.completeArtistScan()
			if outcome == "renamed" {
				catalog.body = `[{"id":2,"label":"changed"},{"id":5,"label":"family"}]`
			}
			if outcome == "replaced" {
				c.URL = "http://replacement.invalid/base"
				_, err := f.db.UpdateConnection(t.Context(), c, nil)
				require.NoError(t, err)
			}
			f.restart()
			runMusicTick(t, f)
			runMusicTick(t, f)
			switch outcome {
			case "retry":
				assertMusicState(t, f, id, "accepted", "")
				require.Equal(t, []any{float64(42), float64(2), float64(5)}, server.artist["tags"])
				require.Len(t, server.artistUpdates, 1)
				require.Equal(t, 1, server.artistSearches)
			case "renamed":
				assertMusicState(t, f, id, "failed", "renamed")
			case "replaced":
				assertMusicState(t, f, id, "failed", "connection changed")
			}
			if outcome != "retry" {
				require.Empty(t, server.artistUpdates)
				require.Zero(t, server.artistSearches)
			}
			require.Equal(t, 1, edits)
		})
	}
}

func TestAcceptedArtistSurvivesTagFailure(t *testing.T) {
	server := &musicRemote{t: t, releaseType: "Album", artist: musicArtist(true)}
	f, c := newMusicAPI(t, server)
	input := map[string]any{"connectionId": c.ID, "artistMbid": musicArtistID}
	w := f.call("POST", "/api/requests", input, true)
	require.Equal(t, 200, w.Code, w.Body.String())
	var receipt struct{ ID string }
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &receipt))
	f.transport = requestTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/base/api/v1/artist/editor" {
			return radarrResponse(503, "unavailable"), nil
		}
		return server.RoundTrip(r)
	})
	f.serveTags("lidarr.invalid", "/base/api/v1/tag")
	f.setRoutes(store.RequestRule{Name: "Artist", Kind: "music", ConnectionID: c.ID, Tags: []store.RequestTag{{ID: 2, Label: "shared"}}})
	input["routeToken"] = f.previewRoute(input).RouteToken
	w = f.call("POST", "/api/requests", input, true)
	require.Equal(t, 502, w.Code, w.Body.String())
	assertMusicState(t, f, receipt.ID, "accepted", "")
	require.Len(t, server.artistUpdates, 1)
}

func TestMusicTagsCheckedAfterWaitingForWorker(t *testing.T) {
	server := &musicRemote{t: t, releaseType: "Album"}
	f, c := newMusicAPI(t, server)
	submitWaitingMusic(t, f, c, "artistMbid", musicArtistID)
	f.serveTags("lidarr.invalid", "/base/api/v1/tag")
	f.setRoutes(store.RequestRule{Name: "Artist", Kind: "music", ConnectionID: c.ID, Tags: []store.RequestTag{{ID: 2, Label: "shared"}}})
	input := map[string]any{"connectionId": c.ID, "artistMbid": musicArtistID}
	input["routeToken"] = f.previewRoute(input).RouteToken
	entered, checked := make(chan struct{}), make(chan struct{}, 1)
	var worker, renamed atomic.Bool
	edits := 0
	f.transport = requestTransport(func(r *http.Request) (*http.Response, error) {
		switch r.URL.Path {
		case "/base/api/v1/artist":
			if worker.CompareAndSwap(false, true) {
				close(entered)
				select {
				case <-checked:
					t.Error("submission checked tags before the waiting worker released the music lock")
				case <-time.After(250 * time.Millisecond):
				}
				renamed.Store(true)
			}
		case "/base/api/v1/tag":
			if renamed.Load() {
				return radarrResponse(200, `[{"id":2,"label":"changed"}]`), nil
			}
			checked <- struct{}{}
			return radarrResponse(200, `[{"id":2,"label":"shared"}]`), nil
		case "/base/api/v1/artist/editor":
			edits++
			return radarrResponse(200, "[]"), nil
		}
		return server.RoundTrip(r)
	})
	f.restart()
	done := make(chan struct{})
	go func() { defer close(done); runMusicTick(t, f) }()
	select {
	case <-entered:
	case <-done:
		t.Fatal("worker did not read the waiting artist")
	case <-time.After(5 * time.Second):
		t.Fatal("worker did not start")
	}
	w := f.call("POST", "/api/requests", input, true)
	<-done
	require.Equal(t, 409, w.Code, w.Body.String())
	require.Zero(t, edits)
}
