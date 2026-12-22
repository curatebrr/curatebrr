// SPDX-License-Identifier: GPL-2.0-or-later

package api_test

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/api"
	"github.com/curatebrr/curatebrr/internal/auth"
	"github.com/curatebrr/curatebrr/internal/connections"
	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
)

func TestReturnVideoDiscoveryOptions(t *testing.T) {
	for _, row := range []struct {
		name                                         string
		movieManaged, seriesManaged                  bool
		missingKey, revokedKey, tmdbFailure          bool
		arrFailure, unmapped, withoutArrs            bool
		secondRadarr, connectionsFailure             bool
		wantMovieManaged, wantMovieTarget, wantTV    bool
		wantTVManaged, wantTVTarget, wantUnavailable bool
		wantMovieReason, wantTVReason                string
	}{
		{name: "Titles no arr has are offered", wantMovieTarget: true, wantTV: true, wantTVTarget: true},
		{name: "Movie Radarr already has", movieManaged: true, wantMovieManaged: true, wantTV: true, wantTVTarget: true},
		{name: "Movie one of two Radarrs has", movieManaged: true, secondRadarr: true, wantMovieManaged: true, wantTV: true, wantTVTarget: true},
		{name: "Series Sonarr already has", seriesManaged: true, wantMovieTarget: true, wantTV: true, wantTVManaged: true},
		{name: "Arr list read fails", arrFailure: true, wantMovieTarget: true, wantTV: true, wantTVTarget: true},
		{name: "TVDB mapping absent", unmapped: true, wantMovieTarget: true, wantTVReason: "TVDB"},
		{name: "Connection list unavailable", connectionsFailure: true, wantTV: true, wantMovieReason: "Connection list unavailable", wantTVReason: "Connection list unavailable"},
		{name: "No arr connection", withoutArrs: true, wantTV: true, wantMovieReason: "Radarr", wantTVReason: "Sonarr"},
		{name: "TMDB discovery fails", tmdbFailure: true, wantUnavailable: true},
		{name: "Application credential missing", missingKey: true, wantUnavailable: true},
		{name: "Application credential revoked", missingKey: true, revokedKey: true, wantUnavailable: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			series := []int{77, 78, 79}
			var arrived sync.WaitGroup
			arrived.Add(len(series))
			fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, "fixture-tmdb-key", r.URL.Query().Get("api_key"))
				w.Header().Set("Content-Type", "application/json")
				if row.tmdbFailure {
					w.WriteHeader(503)
					return
				}
				switch r.URL.Path {
				case "/3/configuration":
					_, err := w.Write([]byte(`{"images":{"secure_base_url":"https://image.tmdb.org/t/p/","poster_sizes":["w342"]}}`))
					assert.NoError(t, err)
				case "/3/tv/77/external_ids", "/3/tv/78/external_ids", "/3/tv/79/external_ids":
					arrived.Done()
					concurrent := make(chan struct{})
					go func() { arrived.Wait(); close(concurrent) }()
					select {
					case <-concurrent:
					case <-time.After(5 * time.Second):
						t.Errorf("TVDB mappings must be read concurrently, not one card at a time")
					}
					id := 123
					if row.unmapped || r.URL.Path != "/3/tv/77/external_ids" {
						id = 0
					}
					assert.NoError(t, json.NewEncoder(w).Encode(map[string]int{"tvdb_id": id}))
				case "/3/trending/tv/day":
					assert.Equal(t, "1", r.URL.Query().Get("page"))
					_, err := w.Write([]byte(`{"results":[{"id":77,"name":"Exact series"},{"id":78,"name":"Second series"},{"id":79,"name":"Third series"}]}`))
					assert.NoError(t, err)
				case "/3/trending/movie/day", "/3/movie/upcoming":
					assert.Equal(t, "1", r.URL.Query().Get("page"))
					_, err := w.Write([]byte(`{"results":[{"id":329865,"title":"Arrival","poster_path":"/arrival.jpg"}]}`))
					assert.NoError(t, err)
				default:
					t.Errorf("unexpected TMDB endpoint %s", r.URL.Path)
					w.WriteHeader(404)
				}
			}))
			defer fake.Close()
			base, err := url.Parse(fake.URL)
			require.NoError(t, err)
			var mu sync.Mutex
			reads := map[string]int{}
			discovering := true
			f := newMovieAPI(t, requestTransport(func(r *http.Request) (*http.Response, error) {
				if r.URL.Host == "api.themoviedb.org" {
					forwarded := r.Clone(r.Context())
					address := *r.URL
					address.Scheme = base.Scheme
					address.Host = base.Host
					forwarded.URL = &address
					return http.DefaultTransport.RoundTrip(forwarded)
				}
				mu.Lock()
				if discovering {
					reads[r.Method+" "+r.URL.Host+r.URL.Path]++
				}
				mu.Unlock()
				switch {
				case strings.HasSuffix(r.URL.Path, "/movie/lookup"):
					return radarrResponse(200, `[{"tmdbId":329865,"title":"Arrival"}]`), nil
				case strings.HasSuffix(r.URL.Path, "/series/lookup"):
					return radarrResponse(200, `[{"tvdbId":123,"title":"Exact series","seriesType":"standard","seasons":[{"seasonNumber":1}]}]`), nil
				case strings.HasSuffix(r.URL.Path, "/series") && r.Method == "POST":
					return radarrResponse(201, `{"id":31,"tvdbId":123,"title":"Exact series","seriesType":"standard","seasons":[{"seasonNumber":1}]}`), nil
				case strings.HasSuffix(r.URL.Path, "/movie") && r.Method == "POST":
					return radarrResponse(201, `{"id":31,"tmdbId":329865,"title":"Arrival"}`), nil
				case strings.HasSuffix(r.URL.Path, "/series"):
					if row.arrFailure {
						return radarrResponse(503, `{}`), nil
					}
					if row.seriesManaged {
						return radarrResponse(200, `[{"id":31,"tvdbId":123}]`), nil
					}
					return radarrResponse(200, `[]`), nil
				case strings.HasSuffix(r.URL.Path, "/movie"):
					if row.arrFailure {
						return radarrResponse(503, `{}`), nil
					}
					if row.movieManaged && r.URL.Host == "radarr.invalid" {
						return radarrResponse(200, `[{"id":31,"tmdbId":329865,"hasFile":false}]`), nil
					}
					return radarrResponse(200, `[]`), nil
				default:
					t.Errorf("discovery must not read %s", r.URL)
					return radarrResponse(404, `{}`), nil
				}
			}))
			if !row.missingKey || row.revokedKey {
				require.NoError(t, f.db.SaveTMDBKey(t.Context(), "fixture-tmdb-key"))
			}
			if row.missingKey {
				f.restart(store.WithProviders(groups.Providers{}))
			}
			if row.revokedKey {
				require.NoError(t, f.db.DeleteTMDBKey(t.Context()))
				require.NoError(t, f.db.DeleteTMDBKey(t.Context()))
			}
			sonarr, err := f.db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Requests: true}, Kind: "sonarr", Name: "TV", URL: "http://sonarr.invalid"}, "arr-secret")
			require.NoError(t, err)
			var second store.Connection
			if row.secondRadarr {
				second, err = f.db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Requests: true}, Kind: "radarr", Name: "Movies 4K", URL: "http://radarr4k.invalid"}, "arr-secret")
				require.NoError(t, err)
			}
			if row.withoutArrs {
				require.NoError(t, f.db.DeleteConnection(t.Context(), f.connection.ID))
				require.NoError(t, f.db.DeleteConnection(t.Context(), sonarr.ID))
			}
			if row.connectionsFailure {
				broken, err := sql.Open("sqlite", f.path)
				require.NoError(t, err)
				t.Cleanup(func() { require.NoError(t, broken.Close()) })
				_, err = broken.ExecContext(t.Context(), "ALTER TABLE connections RENAME COLUMN name TO unreadable_name")
				require.NoError(t, err)
			}
			f.router, err = api.NewRouter(auth.New(f.db, false), connections.New(f.db, nil, zerolog.Nop()), api.WithRequests(f.requests.Routes()), api.WithDiscover(f.requests.Discovery()))
			require.NoError(t, err)
			w := f.call("GET", "/api/discover", nil, true)
			mu.Lock()
			discovering = false
			mu.Unlock()
			require.Equal(t, http.StatusOK, w.Code, w.Body.String())
			type arrRef struct {
				ConnectionID string `json:"connectionId"`
				Name         string `json:"name"`
			}
			var result struct {
				Status string `json:"status"`
				Rows   []struct {
					Kind   string `json:"kind"`
					Row    string `json:"row"`
					Status string `json:"status"`
					Cards  []struct {
						TMDBID    int64    `json:"tmdbId"`
						TVDBID    int64    `json:"tvdbId"`
						Title     string   `json:"title"`
						PosterURL string   `json:"posterUrl"`
						Reason    string   `json:"reason"`
						ManagedBy []arrRef `json:"managedBy"`
						Targets   []arrRef `json:"targets"`
					} `json:"cards"`
				} `json:"rows"`
			}
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &result))
			require.NotContains(t, w.Body.String(), "fixture-tmdb-key")
			keys := make([][2]string, 0, len(result.Rows))
			for _, r := range result.Rows {
				keys = append(keys, [2]string{r.Kind, r.Row})
			}
			if row.missingKey || row.withoutArrs {
				require.Empty(t, keys)
				require.Equal(t, http.StatusOK, w.Code)
				require.Equal(t, "available", result.Status)
				require.Empty(t, reads)
				if row.missingKey {
					request := f.call("POST", "/api/requests", map[string]any{"connectionId": f.connection.ID, "tmdbId": 329865, "qualityProfileId": 4, "rootFolderPath": "/movies"}, true)
					require.Equal(t, 201, request.Code, request.Body.String())
				}
				return
			}
			require.Equal(t, [][2]string{{"movie", "trending"}, {"tv", "trending"}, {"movie", "upcoming"}}, keys)
			if row.wantUnavailable {
				require.Equal(t, "unavailable", result.Status)
				for _, r := range result.Rows[:3] {
					require.Equal(t, "unknown", r.Status)
					require.Empty(t, r.Cards)
				}
			} else {
				require.Equal(t, "available", result.Status)
				for _, r := range result.Rows[:3] {
					require.Equal(t, "available", r.Status)
				}
				movie := result.Rows[0].Cards[0]
				require.Equal(t, "Arrival", movie.Title)
				require.Equal(t, "https://image.tmdb.org/t/p/w342/arrival.jpg", movie.PosterURL)
				want := []arrRef{}
				if row.wantMovieManaged {
					want = []arrRef{{f.connection.ID, f.connection.Name}}
				}
				require.Equal(t, want, movie.ManagedBy)
				want = []arrRef{}
				if row.wantMovieTarget {
					want = []arrRef{{f.connection.ID, f.connection.Name}}
				}
				if row.secondRadarr {
					want = append(want, arrRef{second.ID, second.Name})
				}
				require.Equal(t, want, movie.Targets)
				if row.wantMovieReason != "" {
					require.Contains(t, movie.Reason, row.wantMovieReason)
				} else {
					require.Empty(t, movie.Reason)
				}
				require.Len(t, result.Rows[1].Cards, 3)
				tv := result.Rows[1].Cards[0]
				if row.unmapped {
					require.Zero(t, tv.TVDBID)
				} else {
					require.EqualValues(t, 123, tv.TVDBID)
				}
				want = []arrRef{}
				if row.wantTVManaged {
					want = []arrRef{{sonarr.ID, sonarr.Name}}
				}
				require.Equal(t, want, tv.ManagedBy)
				want = []arrRef{}
				if row.wantTVTarget {
					want = []arrRef{{sonarr.ID, sonarr.Name}}
				}
				require.Equal(t, want, tv.Targets)
				if row.wantTVReason != "" {
					require.Contains(t, tv.Reason, row.wantTVReason)
				} else {
					require.Empty(t, tv.Reason)
				}
			}
			if row.connectionsFailure {
				for _, resultRow := range result.Rows[:3] {
					for _, card := range resultRow.Cards {
						require.Equal(t, "Connection list unavailable", card.Reason)
						require.Empty(t, card.Targets)
					}
				}
			}
			mu.Lock()
			for endpoint, count := range reads {
				require.Contains(t, []string{"GET radarr.invalid/base/api/v3/movie", "GET radarr4k.invalid/api/v3/movie", "GET sonarr.invalid/api/v3/series"}, endpoint, "discovery reads only each arr's title list")
				require.Equal(t, 1, count, endpoint)
			}
			mu.Unlock()
			if row.wantTVTarget && !row.arrFailure {
				request := f.call("POST", "/api/requests", map[string]any{"connectionId": sonarr.ID, "tvdbId": result.Rows[1].Cards[0].TVDBID, "allSeasons": true, "qualityProfileId": 4, "rootFolderPath": "/tv"}, true)
				require.Equal(t, 201, request.Code, request.Body.String())
			}
		})
	}
}
