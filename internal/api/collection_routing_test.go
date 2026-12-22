// SPDX-License-Identifier: GPL-2.0-or-later

package api_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
)

func TestCollectionRoutingPreflight(t *testing.T) {
	for _, tc := range []struct {
		scenario     string
		first, retry int
	}{
		{"mixed languages", 409, 0},
		{"seed disappears", 200, 0},
		{"added sibling", 404, 200},
		{"replaced sibling", 200, 200},
		{"managed elsewhere", 200, 200},
		{"monitored elsewhere", 200, 200},
		{"target offline before submit", 502, 0},
		{"target offline before retry", 200, 502},
		{"target replaced", 409, 0},
		{"offline before submit", 200, 200},
		{"offline before retry", 200, 200},
		{"removed rule profile", 200, 409},
		{"partial success", 200, 200},
		{"changed availability", 200, 409},
		{"another server took the remaining movie", 200, 200},
	} {
		scenario := tc.scenario
		t.Run(scenario, func(t *testing.T) {
			managed := map[int64]bool{}
			var writes []string
			secondLanguage := "ko"
			var f *movieAPI
			var second store.Connection
			var submitting bool
			f = newMovieAPI(t, requestTransport(func(r *http.Request) (*http.Response, error) {
				home := r.URL.Host == "radarr.invalid"
				if home {
					t.Errorf("unexpected peer call %s", r.URL)
				}
				if r.URL.Host == "api.themoviedb.org" {
					require.Equal(t, "/3/collection/10", r.URL.Path)
					return radarrResponse(200, fmt.Sprintf(`{"id":10,"name":"Pair","parts":[{"id":1,"title":"One","original_language":"ko"},{"id":2,"title":"Two","original_language":"%s"}]}`, secondLanguage)), nil
				}
				path := strings.TrimPrefix(r.URL.Path, "/base/api/v3/")
				if r.Method != "GET" {
					require.False(t, home)
					writes = append(writes, r.Method+" "+path)
					body, err := io.ReadAll(r.Body)
					require.NoError(t, err)
					require.Contains(t, string(body), `"minimumAvailability":"inCinemas"`)
					if path == "collection" {
						require.Contains(t, string(body), `"monitored":true`)
						return radarrResponse(200, "{}"), nil
					}
					var movie struct {
						ID int64 `json:"tmdbId"`
					}
					require.NoError(t, json.Unmarshal(body, &movie))
					require.Contains(t, string(body), `"monitor":"movieAndCollection"`)
					require.Contains(t, string(body), `"qualityProfileId":7`)
					require.False(t, managed[movie.ID])
					if movie.ID == 2 && len(writes) == 2 {
						return radarrResponse(400, `[{"errorMessage":"rejected"}]`), nil
					}
					if movie.ID == 1 && scenario == "changed availability" {
						require.NoError(t, f.db.SaveMovieDefaults(t.Context(), second.ID, store.RequestDefaults{MinimumAvailability: "released"}))
					}
					managed[movie.ID] = true
					return radarrResponse(201, fmt.Sprintf(`{"id":%d,"tmdbId":%d,"hasFile":true}`, movie.ID+100, movie.ID)), nil
				}
				switch path {
				case "qualityprofile":
					if scenario == "removed rule profile" && managed[1] {
						return radarrResponse(200, `[{"id":4,"name":"HD"}]`), nil
					}
					return radarrResponse(200, `[{"id":4,"name":"HD"},{"id":7,"name":"UHD"}]`), nil
				case "rootfolder":
					if submitting {
						submitting = false
						switch scenario {
						case "seed disappears":
							delete(managed, 1)
						case "target replaced":
							second.URL = "http://replacement.invalid/base"
							_, err := f.db.UpdateConnection(t.Context(), second, nil)
							require.NoError(t, err)
						case "added sibling":
							_, err := f.db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Requests: true}, Kind: "radarr", Name: "Another", URL: "http://another.invalid"}, "fixture")
							require.NoError(t, err)
						case "replaced sibling":
							f.connection.URL = "http://replacement.invalid"
							_, err := f.db.UpdateConnection(t.Context(), f.connection, nil)
							require.NoError(t, err)
						}
					}
					return radarrResponse(200, `[{"id":8,"path":"/movies"}]`), nil
				case "movie":
					id, _ := strconv.ParseInt(r.URL.Query().Get("tmdbId"), 10, 64)
					if home {
						require.Contains(t, []int64{1, 2}, id)
						if scenario == "offline before submit" || scenario == "offline before retry" && managed[1] {
							return nil, errors.New("unavailable")
						}
						if id == 2 && (scenario == "managed elsewhere" || scenario == "another server took the remaining movie" && managed[1]) {
							return radarrResponse(200, `[{"id":50,"tmdbId":2}]`), nil
						}
						return radarrResponse(200, "[]"), nil
					}
					if scenario == "target offline before submit" || scenario == "target offline before retry" && len(writes) >= 3 {
						return nil, errors.New("unavailable")
					}
					if id > 0 {
						if managed[id] {
							return radarrResponse(200, managedJSON(map[int64]bool{id: true})), nil
						}
						return radarrResponse(200, "[]"), nil
					}
					return radarrResponse(200, managedJSON(managed)), nil
				case "movie/lookup":
					return radarrResponse(200, `[{"tmdbId":1,"title":"One"},{"tmdbId":2,"title":"Two"}]`), nil
				case "collection":
					monitored := home && scenario == "monitored elsewhere" || !home && len(writes) > 0
					return radarrResponse(200, fmt.Sprintf(`[{"id":5,"tmdbId":10,"monitored":%t}]`, monitored)), nil
				}
				t.Fatalf("unexpected %s", path)
				return nil, nil
			}))
			var err error
			second, err = f.db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Requests: true}, Kind: "radarr", Name: "Korean", URL: "http://second.invalid/base"}, "fixture")
			require.NoError(t, err)
			require.NoError(t, f.db.SaveTMDBKey(t.Context(), "fixture"))
			require.NoError(t, f.db.SaveRequestRules(t.Context(), []store.RequestRule{{Kind: "movie", Name: "Korean", RequestTarget: store.RequestTarget{QualityProfileID: 7}, OriginalLanguage: "ko", ConnectionID: second.ID}}))
			input := map[string]any{"connectionId": f.connection.ID, "collectionId": 10, "tmdbId": 1}
			if scenario == "seed disappears" {
				managed[1] = true
				input["live"] = true
			}
			preview := func() {
				t.Helper()
				delete(input, "routeToken")
				result := f.call("POST", "/api/requests/preview", input, true)
				require.Equal(t, 200, result.Code, result.Body.String())
				var route struct {
					Token string `json:"routeToken"`
				}
				require.NoError(t, json.Unmarshal(result.Body.Bytes(), &route))
				require.NotEmpty(t, route.Token)
				require.Empty(t, writes)
				input["routeToken"] = route.Token
			}
			preview()
			delete(input, "live")
			if scenario == "mixed languages" {
				secondLanguage = "en"
			}
			submitting = true
			response := f.call("POST", "/api/requests", input, true)
			require.Equal(t, tc.first, response.Code, response.Body.String())
			if scenario == "added sibling" {
				require.JSONEq(t, `{"error":"arr connection unavailable"}`, response.Body.String())
				require.Empty(t, writes)
				require.JSONEq(t, "[]", f.call("GET", "/api/requests", nil, true).Body.String())
				preview()
				response = f.call("POST", "/api/requests", input, true)
				require.Equal(t, 200, response.Code, response.Body.String())
			}
			if tc.first == 502 {
				require.Contains(t, response.Body.String(), "Korean")
			}
			if scenario == "seed disappears" {
				require.Contains(t, response.Body.String(), "movie is no longer managed")
				require.Equal(t, []string{"POST movie", "PUT collection"}, writes)
				require.Equal(t, map[int64]bool{2: true}, managed)
				return
			}
			if tc.retry == 0 {
				require.Empty(t, writes)
				require.JSONEq(t, "[]", f.call("GET", "/api/requests", nil, true).Body.String())
				return
			}
			require.Equal(t, []string{"POST movie", "POST movie", "PUT collection"}, writes)
			if scenario == "partial success" {
				require.NoError(t, f.db.SaveMovieDefaults(t.Context(), second.ID, store.RequestDefaults{
					RequestTarget: store.RequestTarget{QualityProfileID: 88, RootFolderPath: "/movies"},
				}))
			}
			retry := f.call("POST", "/api/requests", input, true)
			require.Equal(t, tc.retry, retry.Code, retry.Body.String())
			if tc.retry == 502 {
				require.Contains(t, retry.Body.String(), "Korean")
			}
			if tc.retry != 200 {
				require.Equal(t, []string{"POST movie", "POST movie", "PUT collection"}, writes)
				return
			}
			require.Equal(t, map[int64]bool{1: true, 2: true}, managed)
			require.Equal(t, 3, strings.Count(strings.Join(writes, " "), "POST movie"))
		})
	}
}
