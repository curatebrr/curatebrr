// SPDX-License-Identifier: GPL-2.0-or-later

package api_test

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/arr"
	"github.com/curatebrr/curatebrr/internal/dispatch"
	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
)

func TestReadConfirmedActivity(t *testing.T) {
	for _, row := range []struct{ name, query string }{
		{name: "missing since", query: "state=confirmed"},
		{name: "since timezone required", query: "state=confirmed&since=2026-11-20T12:00:00"},
		{name: "unsupported state", query: "state=imported&since=2026-11-20T12:00:00Z"},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newMovieAPI(t, requestTransport(func(r *http.Request) (*http.Response, error) {
				t.Fatalf("activity must not call upstream: %s", r.URL)
				return nil, nil
			}))
			w := f.call("GET", "/api/activity?"+row.query, nil, true)
			require.Equal(t, 400, w.Code, w.Body.String())
		})
	}
	for _, row := range []struct {
		name, phase, since string
		count              int
	}{
		{name: "arr-managed episodes without a request", phase: "series-unrequested"},
		{name: "existing arr-managed episodes hydrate after upgrade", phase: "series-upgrade"},
		{name: "requested episodes grouped by series and season", phase: "series-requested"},
		{name: "imported episodes excluded", phase: "series-import"},
		{name: "arr-managed movie without a request", phase: "unrequested", count: 1},
		{name: "Plex link requires stored agreement", phase: "plex-absent", count: 1},
		{name: "Plex link from stored agreement", phase: "plex-present", count: 1},
		{name: "unreadable saved request does not hide arrival", phase: "unreadable-request", count: 1},
		{name: "unreadable confirmation does not hide other arrivals", phase: "unreadable-confirmation", count: 1},
		{name: "confirmed after cutoff", phase: "confirmed", count: 1},
		{name: "credential-free current arr link", phase: "credentials", count: 1},
		{name: "confirmed before cutoff", phase: "confirmed", since: "later"},
		{name: "confirmation exactly at cutoff excluded", phase: "confirmed", since: "equal"},
		{name: "import is not confirmation", phase: "import"},
		{name: "unknown is not confirmation"},
		{name: "stale source is not confirmation", phase: "stale"},
		{name: "stale Silo is not confirmation", phase: "stale-server"},
		{name: "unselected Silo library is not confirmation", phase: "unselected"},
		{name: "later Silo health failure keeps confirmed arrival", phase: "unhealthy", count: 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			if strings.HasPrefix(row.phase, "series-") {
				upstream := newSonarrFixture(t, true, "standard")
				upstream.series.Seasons = []sonarrSeason{{2, true}, {3, true}}
				upstream.episodes = []sonarrEpisode{{1, 31, 2, true, true}, {2, 31, 2, true, true}, {3, 31, 3, true, true}}
				files := []map[string]any{{"id": 1, "seasonNumber": 2, "path": "/tv/keep/Example/one.mkv", "size": 42}, {"id": 2, "seasonNumber": 2, "path": "/tv/keep/Example/two.mkv", "size": 42}, {"id": 3, "seasonNumber": 3, "path": "/tv/keep/Example/three.mkv", "size": 42}}
				now := time.Now().UTC().Add(3 * time.Minute)
				history := `[{"id":1,"seriesId":31,"eventType":"downloadFolderImported","date":"` + now.Format(time.RFC3339Nano) + `","series":{"id":31,"tvdbId":1234,"path":"/tv/keep/Example"},"data":{"importedPath":"/tv/keep/Example/one.mkv"}}]`
				reading := false
				remote := requestTransport(func(r *http.Request) (*http.Response, error) {
					require.False(t, reading, "activity must not call upstream")
					switch r.URL.Path {
					case "/api/v2/catalog/items/movie-tmdb-329865":
						return radarrResponse(200, `{"content_id":"movie-tmdb-329865","type":"movie","versions":[{"file_path":"/movies/Arrival/movie.mkv","file_size":42}]}`), nil
					case "/api/v2/catalog/series/series-tvdb-1234/seasons":
						return radarrResponse(200, `{"items":[]}`), nil
					case "/api/v2/catalog/items/series-tvdb-1234":
						return radarrResponse(200, `{"content_id":"series-tvdb-1234","type":"series","versions":[{"file_path":"/tv/keep/Example/one.mkv","file_size":42},{"file_path":"/tv/keep/Example/two.mkv","file_size":42},{"file_path":"/tv/keep/Example/three.mkv","file_size":42}]}`), nil
					case "/identity":
						return radarrResponse(200, `{"MediaContainer":{"machineIdentifier":"fixture-machine"}}`), nil
					case "/library/sections/movies/all":
						return radarrResponse(200, `{"MediaContainer":{"size":1,"Metadata":[{"ratingKey":"live-key","Guid":[{"id":"tmdb://329865"}]}]}}`), nil
					}
					if r.URL.Host == "silo.invalid" {
						if r.Method == http.MethodPost {
							return radarrResponse(202, `{}`), nil
						}
						return radarrResponse(200, `{"versions":[{"file_path":"/tv/keep/Example/one.mkv","file_size":42},{"file_path":"/tv/keep/Example/two.mkv","file_size":42},{"file_path":"/tv/keep/Example/three.mkv","file_size":42}]}`), nil
					}
					if strings.HasSuffix(r.URL.Path, "/episodefile") {
						return upstream.response(200, files), nil
					}
					if strings.HasSuffix(r.URL.Path, "/history/since") {
						return radarrResponse(200, history), nil
					}
					return upstream.remote(r)
				})
				f := newMovieAPI(t, remote, "http://sonarr.invalid/base")
				c := f.connection
				c.Kind = "sonarr"
				c.Uses = &groups.Uses{Requests: true, Refreshes: true}
				var err error
				f.connection, err = f.db.UpdateConnection(t.Context(), c, nil)
				require.NoError(t, err)
				if row.phase != "series-unrequested" && row.phase != "series-upgrade" {
					w := f.call("POST", "/api/requests", seriesInput(f, true), true)
					require.Equal(t, 200, w.Code, w.Body.String())
				}
				poll := arr.New(f.db, zerolog.Nop(), remote, arr.WithRequests(f.requests))
				require.NoError(t, poll.Poll(t.Context(), f.connection.ID))
				_, err = f.db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Refreshes: true}, Kind: "silo", Name: "Silo", URL: "http://silo.invalid", Libraries: []store.Library{{ID: "tv", Paths: []string{"/tv"}}}, SelectedLibraries: []string{"tv"}}, "secret")
				require.NoError(t, err)
				anchor := filepath.Join(t.TempDir(), "anchor")
				require.NoError(t, os.WriteFile(anchor, nil, 0600))
				runner := dispatch.New(f.db, 2*time.Minute, zerolog.Nop(), remote, dispatch.WithAnchorPath(anchor), dispatch.WithClock(func() time.Time { return now }))
				require.NoError(t, poll.Poll(t.Context(), f.connection.ID))
				require.NoError(t, runner.Dispatch(t.Context(), now))
				if row.phase != "series-import" {
					require.NoError(t, runner.Pass(t.Context(), now.Add(time.Hour)))
				}
				if row.phase == "series-upgrade" {
					db, err := sql.Open("sqlite", f.path)
					require.NoError(t, err)
					_, err = db.ExecContext(t.Context(), "UPDATE arr_titles SET activity_metadata='{}'")
					require.NoError(t, err)
					require.NoError(t, db.Close())
					require.NoError(t, poll.Poll(t.Context(), f.connection.ID))
				}
				reading = true
				w := f.call("GET", "/api/activity?state=confirmed&since="+url.QueryEscape(now.Format(time.RFC3339Nano)), nil, true)
				require.Equal(t, 200, w.Code, w.Body.String())
				var result struct {
					Episodes []struct {
						Identity     string                                                      `json:"identity"`
						MediaServers []struct{ ConnectionID, Name, Kind, URL, NativeURL string } `json:"mediaServers"`
						Seasons      []struct {
							Season   int `json:"season"`
							Episodes []struct {
								Name string `json:"name"`
							} `json:"episodes"`
						} `json:"seasons"`
					} `json:"episodes"`
				}
				require.NoError(t, json.Unmarshal(w.Body.Bytes(), &result))
				if row.phase == "series-import" {
					require.Empty(t, result.Episodes)
					return
				}
				require.Len(t, result.Episodes, 1)
				require.Len(t, result.Episodes[0].MediaServers, 1)
				require.Equal(t, "Silo", result.Episodes[0].MediaServers[0].Name)
				require.Equal(t, "silo", result.Episodes[0].MediaServers[0].Kind)
				require.Equal(t, "http://silo.invalid", result.Episodes[0].MediaServers[0].URL)
				require.Equal(t, "tvdb:1234", result.Episodes[0].Identity)
				for _, server := range result.Episodes[0].MediaServers {
					require.NotEmpty(t, server.NativeURL)
					require.NotContains(t, server.NativeURL, "revision=")
					reading = false
					opened := f.call("GET", server.NativeURL, nil, true)
					require.Equal(t, 302, opened.Code, opened.Body.String())
					require.Equal(t, "http://silo.invalid/item/series-tvdb-1234", opened.Header().Get("Location"))
				}
				require.Len(t, result.Episodes[0].Seasons, 2)
				require.Equal(t, 2, result.Episodes[0].Seasons[0].Season)
				require.Len(t, result.Episodes[0].Seasons[0].Episodes, 2)
				require.Equal(t, "one.mkv", result.Episodes[0].Seasons[0].Episodes[0].Name)
				require.Equal(t, "two.mkv", result.Episodes[0].Seasons[0].Episodes[1].Name)
				require.Equal(t, 3, result.Episodes[0].Seasons[1].Season)
				require.Len(t, result.Episodes[0].Seasons[1].Episodes, 1)
				require.Equal(t, "three.mkv", result.Episodes[0].Seasons[1].Episodes[0].Name)
				return
			}
			now := time.Now().UTC().Add(3 * time.Minute)
			imported, reading := false, false
			history := `[]`
			remote := requestTransport(func(r *http.Request) (*http.Response, error) {
				require.False(t, reading, "activity must not call upstream")
				switch r.URL.Path {
				case "/api/v2/catalog/items/movie-tmdb-329865":
					return radarrResponse(200, `{"content_id":"movie-tmdb-329865","type":"movie","versions":[{"file_path":"/movies/Arrival/movie.mkv","file_size":42}]}`), nil
				case "/api/v2/catalog/series/series-tvdb-1234/seasons":
					return radarrResponse(200, `{"items":[]}`), nil
				case "/api/v2/catalog/items/series-tvdb-1234":
					return radarrResponse(200, `{"content_id":"series-tvdb-1234","type":"series","versions":[{"file_path":"/tv/keep/Example/one.mkv","file_size":42},{"file_path":"/tv/keep/Example/two.mkv","file_size":42},{"file_path":"/tv/keep/Example/three.mkv","file_size":42}]}`), nil
				case "/identity":
					return radarrResponse(200, `{"MediaContainer":{"machineIdentifier":"fixture-machine"}}`), nil
				case "/library/sections/movies/all":
					return radarrResponse(200, `{"MediaContainer":{"size":1,"Metadata":[{"ratingKey":"live-key","Guid":[{"id":"tmdb://329865"}]}]}}`), nil
				}
				if r.URL.Host == "silo.invalid" {
					if r.Method == http.MethodPost {
						return radarrResponse(202, `{}`), nil
					}
					return radarrResponse(200, `{"versions":[{"file_path":"/movies/Arrival/movie.mkv","file_size":42}]}`), nil
				}
				if strings.HasSuffix(r.URL.Path, "/history/since") {
					return radarrResponse(200, history), nil
				}
				if strings.HasSuffix(r.URL.Path, "/movie/lookup") {
					return radarrResponse(200, `[{"tmdbId":329865,"title":"Arrival","year":2016}]`), nil
				}
				if strings.HasSuffix(r.URL.Path, "/queue/details") {
					return radarrResponse(200, `[]`), nil
				}
				movie := `{"id":31,"tmdbId":329865,"title":"Arrival","titleSlug":"arrival-329865","path":"/movies/Arrival"}`
				if imported {
					movie = `{"id":31,"tmdbId":329865,"title":"Arrival","titleSlug":"arrival-329865","path":"/movies/Arrival","hasFile":true,"movieFile":{"id":7,"path":"/movies/Arrival/movie.mkv","size":42}}`
				}
				if r.Method == http.MethodPost {
					return radarrResponse(201, movie), nil
				}
				if strings.HasSuffix(r.URL.Path, "/movie/31") {
					return radarrResponse(200, movie), nil
				}
				if imported {
					return radarrResponse(200, `[`+movie+`]`), nil
				}
				return radarrResponse(200, `[]`), nil
			})
			f := newMovieAPI(t, remote)
			if row.phase == "credentials" {
				c := f.connection
				c.URL = "http://user:pass@radarr.invalid/base?apikey=secret#private" //nolint:gosec // Deliberate credentials verify that activity links omit private URL components.
				var err error
				f.connection, err = f.db.UpdateConnection(t.Context(), c, nil)
				require.NoError(t, err)
			}
			server, err := f.db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Refreshes: true}, Kind: "silo", Name: "Silo", URL: "http://silo.invalid", Libraries: []store.Library{{ID: "movies", Paths: []string{"/movies"}}}, SelectedLibraries: []string{"movies"}}, "secret")
			require.NoError(t, err)
			var corruptServer string
			if row.phase == "unreadable-confirmation" {
				other, err := f.db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Refreshes: true}, Kind: "silo", Name: "Unreadable", URL: "http://silo.invalid", Libraries: server.Libraries, SelectedLibraries: server.SelectedLibraries}, "secret")
				require.NoError(t, err)
				corruptServer = other.ID
			}
			poll := arr.New(f.db, zerolog.Nop(), remote, arr.WithRequests(f.requests))
			require.NoError(t, poll.Poll(t.Context(), f.connection.ID))
			if row.phase != "unrequested" {
				w := f.call("POST", "/api/requests", map[string]any{"connectionId": f.connection.ID, "tmdbId": 329865, "qualityProfileId": 4, "rootFolderPath": "/movies"}, true)
				require.Equal(t, 201, w.Code, w.Body.String())
			}
			anchor := filepath.Join(t.TempDir(), "anchor")
			require.NoError(t, os.WriteFile(anchor, nil, 0600))
			runner := dispatch.New(f.db, 2*time.Minute, zerolog.Nop(), remote, dispatch.WithAnchorPath(anchor), dispatch.WithClock(func() time.Time { return now }))
			if row.phase != "" {
				imported = true
				history = `[{"id":1,"movieId":31,"eventType":"downloadFolderImported","date":"` + now.Format(time.RFC3339Nano) + `","movie":{"id":31,"tmdbId":329865,"path":"/movies/Arrival"},"data":{"importedPath":"/movies/Arrival/movie.mkv"}}]`
				require.NoError(t, poll.Poll(t.Context(), f.connection.ID))
				require.NoError(t, runner.Dispatch(t.Context(), now))
				if row.phase != "import" {
					require.NoError(t, runner.Pass(t.Context(), now.Add(time.Hour)))
				}
				if row.phase == "stale" {
					c := f.connection
					c.URL = "http://replacement.invalid"
					_, err = f.db.UpdateConnection(t.Context(), c, nil)
					require.NoError(t, err)
				}
				if row.phase == "unhealthy" {
					require.NoError(t, f.db.SaveServerHealth(t.Context(), server, store.ServerHealth{Failures: 1}))
				}
				if row.phase == "stale-server" || row.phase == "unselected" {
					if row.phase == "stale-server" {
						server.URL = "http://replacement.invalid"
					} else {
						server.SelectedLibraries = []string{}
					}
					_, err = f.db.UpdateConnection(t.Context(), server, nil)
					require.NoError(t, err)
				}
			}
			if row.phase == "unreadable-request" {
				owner, err := f.db.UserByUsername(t.Context(), "soren")
				require.NoError(t, err)
				refs, err := f.db.OwnerRequests(t.Context(), owner.ID)
				require.NoError(t, err)
				require.Len(t, refs, 1)
				record, err := f.db.MovieRequest(t.Context(), refs[0].ID, owner.ID)
				require.NoError(t, err)
				record.Movie = json.RawMessage("{")
				_, err = f.db.SaveMovieRequest(t.Context(), record)
				require.NoError(t, err)
			}
			if strings.HasPrefix(row.phase, "plex-") {
				plex, err := f.db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Refreshes: true}, Kind: "plex", Name: "Plex", URL: "http://plex.invalid", Libraries: []store.Library{{ID: "movies", Paths: []string{"/movies"}}}, SelectedLibraries: []string{"movies"}}, "secret")
				require.NoError(t, err)
				if row.phase == "plex-present" {
					titles, err := f.db.ArrTitles(t.Context(), f.connection.ID)
					require.NoError(t, err)
					require.NoError(t, f.db.SaveLibraryCompare(t.Context(), plex, []store.CompareSource{{Connection: f.connection, Titles: titles, Before: titles}}, []store.LibraryFile{{LibraryID: "movies", Path: "/movies/Arrival/movie.mkv", Size: 42}}, nil, true, now, "2026-11-20", json.RawMessage("{}"), ""))
				}
			}
			if corruptServer != "" {
				db, err := sql.Open("sqlite", f.path)
				require.NoError(t, err)
				_, err = db.ExecContext(t.Context(), "UPDATE refresh_confirmations SET record='{' WHERE server_id=?", corruptServer)
				require.NoError(t, err)
				require.NoError(t, db.Close())
			}
			since := now.Add(30 * time.Minute)
			switch row.since {
			case "later":
				since = now.Add(2 * time.Hour)
			case "equal":
				since = now.Add(time.Hour)
			}
			reading = true
			w := f.call("GET", "/api/activity?state=confirmed&since="+url.QueryEscape(since.Format(time.RFC3339Nano)), nil, true)
			require.Equal(t, 200, w.Code, w.Body.String())
			var result struct {
				Movies []struct {
					Title        string                                                      `json:"title"`
					ConfirmedAt  time.Time                                                   `json:"confirmedAt"`
					ArrURL       string                                                      `json:"arrUrl"`
					MediaServers []struct{ ConnectionID, Name, Kind, URL, NativeURL string } `json:"mediaServers"`
				} `json:"movies"`
				Episodes    []any             `json:"episodes"`
				Albums      []any             `json:"albums"`
				Unavailable map[string]string `json:"unavailable"`
			}
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &result))
			require.Len(t, result.Movies, row.count)
			require.Empty(t, result.Episodes)
			require.NotNil(t, result.Albums)
			require.Empty(t, result.Unavailable)
			if row.count > 0 {
				count := 1
				if row.phase == "plex-present" {
					count = 2
				}
				require.Len(t, result.Movies[0].MediaServers, count)
				for _, mediaServer := range result.Movies[0].MediaServers {
					require.NotEmpty(t, mediaServer.NativeURL)
					require.NotContains(t, mediaServer.NativeURL, "revision=")
					reading = false
					opened := f.call("GET", mediaServer.NativeURL, nil, true)
					require.Equal(t, 302, opened.Code, opened.Body.String())
					expected := "http://silo.invalid/item/movie-tmdb-329865"
					if mediaServer.Kind == "plex" {
						expected = "http://plex.invalid/web/index.html#!/server/fixture-machine/details?key=%2Flibrary%2Fmetadata%2Flive-key"
					}
					require.Equal(t, expected, opened.Header().Get("Location"))
					if mediaServer.Kind == "plex" {
						require.Equal(t, "plex-present", row.phase)
						require.Equal(t, "Plex", mediaServer.Name)
						require.Equal(t, "http://plex.invalid", mediaServer.URL)
					} else {
						require.Equal(t, server.ID, mediaServer.ConnectionID)
						require.Equal(t, "Silo", mediaServer.Name)
						require.Equal(t, "silo", mediaServer.Kind)
						require.Equal(t, "http://silo.invalid", mediaServer.URL)
					}
				}
				require.Equal(t, "Arrival", result.Movies[0].Title)
				require.True(t, now.Add(time.Hour).Equal(result.Movies[0].ConfirmedAt))
				require.Equal(t, "http://radarr.invalid/base/movie/arrival-329865", result.Movies[0].ArrURL)
			}
			require.NotContains(t, w.Body.String(), "secret")
			require.NotContains(t, w.Body.String(), "user:pass")
			require.NotContains(t, w.Body.String(), "private")
		})
	}
}
