// SPDX-License-Identifier: GPL-2.0-or-later

package api_test

import (
	"encoding/json/v2"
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

const collectionFixture = `{"id":10,"name":"The Signal Collection","poster_path":"/collection.jpg","parts":[{"id":3,"title":"Third","release_date":""},{"id":2,"title":"Second","release_date":"2020-01-01"},{"id":1,"title":"First","release_date":"2000-01-01"},{"id":0}]}`

func TestCollectionRequests(t *testing.T) {
	for _, row := range []struct {
		name                                             string
		allManaged, absent, rejectPart, rejectPut, retry bool
		want                                             string
		adds                                             int
	}{
		{name: "adds missing then monitors", want: "monitored", adds: 2},
		{name: "partial rejection continues", rejectPart: true, want: "monitored", adds: 2},
		{name: "all managed still monitors", allManaged: true, want: "monitored", adds: 0},
		{name: "await Radarr refresh", absent: true, want: "pending", adds: 2},
		{name: "absent with managed parts", absent: true, allManaged: true, want: "pending", adds: 0},
		{name: "redacted monitoring failure", rejectPut: true, want: "failed", adds: 2},
		{name: "retry adds nothing twice", retry: true, want: "monitored", adds: 2},
	} {
		t.Run(row.name, func(t *testing.T) {
			managed := map[int64]bool{2: true}
			if row.allManaged {
				managed[1], managed[3] = true, true
			}
			adds := 0
			remote := requestTransport(func(r *http.Request) (*http.Response, error) {
				if r.URL.Host == "api.themoviedb.org" {
					return radarrResponse(200, collectionFixture), nil
				}
				switch strings.TrimPrefix(r.URL.Path, "/base") {
				case "/api/v3/movie":
					if r.Method == "POST" {
						adds++
						body, err := io.ReadAll(r.Body)
						require.NoError(t, err)
						var input struct {
							TMDBID  int64 `json:"tmdbId"`
							Options struct {
								Monitor string `json:"monitor"`
								Search  bool   `json:"searchForMovie"`
							} `json:"addOptions"`
						}
						require.NoError(t, json.Unmarshal(body, &input))
						require.Equal(t, "movieAndCollection", input.Options.Monitor)
						require.True(t, input.Options.Search)
						if row.rejectPart && input.TMDBID == 1 {
							return radarrResponse(400, `[{"errorMessage":"Rejected first movie"}]`), nil
						}
						require.False(t, managed[input.TMDBID], "must never add a managed part twice")
						managed[input.TMDBID] = true
						return radarrResponse(201, fmt.Sprintf(`{"id":%d,"tmdbId":%d,"title":"Movie %d","hasFile":true}`, input.TMDBID+100, input.TMDBID, input.TMDBID)), nil
					}
					id, _ := strconv.ParseInt(r.URL.Query().Get("tmdbId"), 10, 64)
					if id == 0 {
						return radarrResponse(200, managedJSON(managed)), nil
					}
					if managed[id] {
						return radarrResponse(200, fmt.Sprintf(`[{"id":%d,"tmdbId":%d,"title":"Movie %d","hasFile":true}]`, id+100, id, id)), nil
					}
					return radarrResponse(200, `[]`), nil
				case "/api/v3/movie/lookup":
					id, _ := strconv.ParseInt(strings.TrimPrefix(r.URL.Query().Get("term"), "tmdb:"), 10, 64)
					return radarrResponse(200, fmt.Sprintf(`[{"tmdbId":%d,"title":"Movie %d","year":2020}]`, id, id)), nil
				case "/api/v3/collection":
					if r.Method == "GET" {
						require.Equal(t, "10", r.URL.Query().Get("tmdbId"))
						if row.absent {
							return radarrResponse(200, `[]`), nil
						}
						return radarrResponse(200, `[{"id":44,"tmdbId":10,"monitored":false}]`), nil
					}
					require.Equal(t, row.adds, adds, "all adds must finish before monitoring")
					body, err := io.ReadAll(r.Body)
					require.NoError(t, err)
					require.JSONEq(t, `{"collectionIds":[44],"monitored":true,"qualityProfileId":7,"rootFolderPath":"/movies","minimumAvailability":"released","searchOnAdd":true}`, string(body))
					if row.rejectPut {
						return radarrResponse(400, `{"message":"Rejected request-secret"}`), nil
					}
					return radarrResponse(202, `[]`), nil
				default:
					return radarrResponse(200, `[]`), nil
				}
			})
			f := newMovieAPI(t, remote)
			require.NoError(t, f.db.SaveTMDBKey(t.Context(), "fixture-key"))
			require.Equal(t, 200, f.call("PUT", "/api/requests/defaults?connectionId="+f.connection.ID, map[string]any{"qualityProfileId": 7, "rootFolderPath": "/movies", "minimumAvailability": "released"}, true).Code)
			for range 1 + boolInt(row.retry) {
				response := f.call("POST", "/api/requests", map[string]any{"connectionId": f.connection.ID, "tmdbId": 1, "collectionId": 10}, true)
				require.Equal(t, 200, response.Code, response.Body.String())
				var result struct {
					Collection struct{ Monitoring, Problem string }
					Requests   []struct {
						ID     string
						TMDBID int64 `json:"tmdbId"`
						State  string
					}
				}
				require.NoError(t, json.Unmarshal(response.Body.Bytes(), &result, json.MatchCaseInsensitiveNames(true)))
				require.Equal(t, row.want, result.Collection.Monitoring)
				require.NotContains(t, result.Collection.Problem, "request-secret")
				if row.rejectPut {
					require.NotEmpty(t, result.Collection.Problem)
				}
				if row.absent {
					require.Empty(t, result.Collection.Problem)
				}
				expected := 2
				if row.allManaged {
					expected = 1
				}
				require.Len(t, result.Requests, expected)
				require.EqualValues(t, 1, result.Requests[0].TMDBID)
				if row.rejectPart {
					require.Equal(t, "failed", result.Requests[0].State)
					require.Equal(t, "accepted", result.Requests[1].State)
				}
			}
			require.Equal(t, row.adds, adds)
			saved := f.call("GET", "/api/requests", nil, true)
			var records []struct{ ID string }
			require.NoError(t, json.Unmarshal(saved.Body.Bytes(), &records, json.MatchCaseInsensitiveNames(true)))
			count := 2
			if row.allManaged {
				count = 1
			}
			require.Len(t, records, count)
		})
	}
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
func managedJSON(managed map[int64]bool) string {
	movies := make([]map[string]int64, 0, len(managed))
	for id := range managed {
		movies = append(movies, map[string]int64{"id": id + 100, "tmdbId": id})
	}
	data, _ := json.Marshal(movies)
	return string(data)
}

func TestCollectionValidationAndOptions(t *testing.T) {
	for _, mode := range []string{"available", "missing key", "not found", "TMDB failure", "not a member", "sonarr"} {
		t.Run(mode, func(t *testing.T) {
			movieReads := 0
			f := newMovieAPI(t, requestTransport(func(r *http.Request) (*http.Response, error) {
				if r.URL.Host == "api.themoviedb.org" {
					if r.URL.Path == "/3/configuration" {
						return radarrResponse(200, `{"images":{"secure_base_url":"https://image.tmdb.org/t/p/","poster_sizes":["w342"]}}`), nil
					}
					if r.URL.Path == "/3/movie/1" {
						return radarrResponse(200, `{"id":1,"title":"First","belongs_to_collection":{"id":10,"name":"The Signal Collection"}}`), nil
					}
					if mode == "not found" {
						return radarrResponse(404, `{}`), nil
					}
					if mode == "TMDB failure" {
						return radarrResponse(503, `{}`), nil
					}
					return radarrResponse(200, collectionFixture), nil
				}
				if strings.HasSuffix(r.URL.Path, "/movie") {
					movieReads++
					return radarrResponse(200, `[{"id":2,"tmdbId":2}]`), nil
				}
				if strings.HasSuffix(r.URL.Path, "/collection") {
					return radarrResponse(200, `[{"id":44,"tmdbId":10,"monitored":true}]`), nil
				}
				return radarrResponse(200, `[]`), nil
			}))
			if mode == "missing key" || mode == "TMDB failure" {
				_, err := f.db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Requests: true}, Kind: "radarr", Name: "Second", URL: "http://second.invalid"}, "fixture")
				require.NoError(t, err)
			}
			if mode != "missing key" {
				require.NoError(t, f.db.SaveTMDBKey(t.Context(), "fixture-key"))
			}
			c := f.connection
			if mode == "sonarr" {
				var err error
				c, err = f.db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Requests: true}, Kind: "sonarr", Name: "TV", URL: "http://sonarr.invalid"}, "secret")
				require.NoError(t, err)
			}
			options := f.call("GET", "/api/requests/collection?id=10&connectionId="+c.ID, nil, true)
			if mode == "sonarr" {
				require.Equal(t, 400, options.Code)
			} else {
				require.Equal(t, 200, options.Code)
				if mode == "missing key" || mode == "not found" || mode == "TMDB failure" {
					require.Contains(t, options.Body.String(), `"status":"unavailable"`)
					require.Zero(t, movieReads)
				} else {
					require.Contains(t, options.Body.String(), `"monitored":true`)
					var got struct {
						Parts []struct {
							TMDBID  int64 `json:"tmdbId"`
							Managed bool
						}
					}
					require.NoError(t, json.Unmarshal(options.Body.Bytes(), &got, json.MatchCaseInsensitiveNames(true)))
					require.Len(t, got.Parts, 3)
					require.EqualValues(t, 1, got.Parts[0].TMDBID)
					require.True(t, got.Parts[1].Managed)
					require.Equal(t, 1, movieReads)
					details := f.call("GET", "/api/requests/details?kind=movie&id=1", nil, true)
					require.Contains(t, details.Body.String(), `"collection":{"tmdbId":10,"name":"The Signal Collection"}`)
				}
			}
			input := map[string]any{"connectionId": c.ID, "tmdbId": 99, "collectionId": 10, "qualityProfileId": 7, "rootFolderPath": "/movies"}
			response := f.call("POST", "/api/requests", input, true)
			if mode == "missing key" || mode == "not found" || mode == "TMDB failure" {
				require.Equal(t, 200, response.Code, response.Body.String())
				require.Contains(t, response.Body.String(), `"status":"unavailable"`)
			} else {
				require.Equal(t, 400, response.Code, response.Body.String())
			}
			require.Equal(t, 401, f.call("GET", "/api/requests/collection?id=10&connectionId="+c.ID, nil, false).Code)
		})
	}
	f := newMovieAPI(t, requestTransport(func(*http.Request) (*http.Response, error) {
		t.Fatal("invalid submission reached upstream")
		return nil, nil
	}))
	for _, fields := range []map[string]any{{"tvdbId": 2}, {"artistMbid": "artist"}, {"releaseGroupId": "release"}, {"seasons": []int{1}}, {"allSeasons": true}, {"seriesType": "anime"}, {"tmdbId": 0}} {
		input := map[string]any{"connectionId": f.connection.ID, "tmdbId": 1, "collectionId": 10}
		for key, value := range fields {
			input[key] = value
		}
		require.Equal(t, 400, f.call("POST", "/api/requests", input, true).Code)
	}
}

func TestCollectionReconciliation(t *testing.T) {
	for _, mode := range []string{"Radarr adds part", "lost response", "accepted opened movie", "no managed parts"} {
		t.Run(mode, func(t *testing.T) {
			managed := map[int64]bool{2: true}
			if mode == "accepted opened movie" {
				managed[1] = true
			}
			if mode == "no managed parts" {
				clear(managed)
			}
			adds, searches, puts := 0, 0, 0
			remote := requestTransport(func(r *http.Request) (*http.Response, error) {
				if r.URL.Host == "api.themoviedb.org" {
					return radarrResponse(200, collectionFixture), nil
				}
				endpoint := strings.TrimPrefix(r.URL.Path, "/base")
				switch endpoint {
				case "/api/v3/movie":
					if r.Method == "POST" {
						adds++
						var input struct {
							TMDBID int64 `json:"tmdbId"`
						}
						require.NoError(t, json.UnmarshalRead(r.Body, &input))
						if mode == "no managed parts" {
							return radarrResponse(400, `[{"errorMessage":"Rejected"}]`), nil
						}
						if managed[input.TMDBID] {
							return radarrResponse(400, `[{"errorMessage":"This movie has already been added"}]`), nil
						}
						managed[input.TMDBID] = true
						if mode == "lost response" && input.TMDBID == 3 {
							return nil, errors.New("connection reset after accepted add")
						}
						return radarrResponse(201, fmt.Sprintf(`{"id":%d,"tmdbId":%d,"title":"Movie %d"}`, input.TMDBID+100, input.TMDBID, input.TMDBID)), nil
					}
					id, _ := strconv.ParseInt(r.URL.Query().Get("tmdbId"), 10, 64)
					if id == 0 {
						return radarrResponse(200, managedJSON(managed)), nil
					}
					if managed[id] {
						return radarrResponse(200, fmt.Sprintf(`[{"id":%d,"tmdbId":%d,"title":"Movie %d","monitored":true}]`, id+100, id, id)), nil
					}
					return radarrResponse(200, `[]`), nil
				case "/api/v3/movie/lookup":
					id, _ := strconv.ParseInt(strings.TrimPrefix(r.URL.Query().Get("term"), "tmdb:"), 10, 64)
					if mode == "Radarr adds part" && id == 3 {
						managed[id] = true
					}
					return radarrResponse(200, fmt.Sprintf(`[{"tmdbId":%d,"title":"Movie %d"}]`, id, id)), nil
				case "/api/v3/command":
					searches++
				case "/api/v3/collection":
					if r.Method == "PUT" {
						puts++
					}
				}
				return radarrResponse(200, `[]`), nil
			})
			f := newMovieAPI(t, remote)
			require.NoError(t, f.db.SaveTMDBKey(t.Context(), "fixture-key"))
			input := map[string]any{"connectionId": f.connection.ID, "tmdbId": 1, "collectionId": 10, "qualityProfileId": 7, "rootFolderPath": "/movies"}
			var accepted store.MovieRequest
			var previousAdds, previousSearches int
			for attempt := range 2 {
				response := f.call("POST", "/api/requests", input, true)
				require.Equal(t, 200, response.Code, response.Body.String())
				var result struct {
					Collection struct{ Monitoring, Problem string }
					Requests   []store.MovieRequest
				}
				require.NoError(t, json.Unmarshal(response.Body.Bytes(), &result, json.MatchCaseInsensitiveNames(true)))
				if mode == "no managed parts" {
					require.Equal(t, "failed", result.Collection.Monitoring)
					require.NotEmpty(t, result.Collection.Problem)
					require.Len(t, result.Requests, 3)
					continue
				}
				require.Equal(t, "pending", result.Collection.Monitoring)
				require.Empty(t, result.Collection.Problem)
				require.Len(t, result.Requests, 2, "managed movie without a saved request stays excluded")
				for _, record := range result.Requests {
					want := "accepted"
					if mode == "lost response" && attempt == 0 && record.TMDBID == 3 {
						want = "failed"
					}
					require.Equal(t, want, record.State, "movie %d on attempt %d", record.TMDBID, attempt)
				}
				opened := result.Requests[0]
				if attempt == 0 {
					accepted = opened
					previousAdds, previousSearches = adds, searches
				} else {
					require.Equal(t, accepted, opened, "accepted request stays unchanged")
					require.Equal(t, previousAdds, adds, "retry must not add anything again")
					require.Equal(t, previousSearches, searches, "retry must not replay a search")
				}
			}
			require.Zero(t, puts, "absent Radarr collection is never PUT")
			if mode == "accepted opened movie" {
				require.Equal(t, 1, searches)
			} else {
				require.Zero(t, searches)
			}
		})
	}
}
