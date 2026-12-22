// SPDX-License-Identifier: GPL-2.0-or-later

package api_test

import (
	"encoding/json"
	"io"
	"net/http"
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
	"github.com/curatebrr/curatebrr/internal/health"
	"github.com/curatebrr/curatebrr/internal/store"
)

func TestProjectVideoProgressFromEvidence(t *testing.T) {
	for _, row := range []struct {
		name  string
		phase string
		want  string
	}{
		{name: "intent saved", phase: "intent", want: "requested"},
		{name: "search accepted", want: "searching"},
		{name: "download in arr queue", phase: "grab", want: "downloading"},
		{name: "current file imported", phase: "import", want: "imported"},
		{name: "current Silo file confirmed", phase: "confirmed", want: "confirmed"},
		{name: "confirmed Silo subsequently unreadable", phase: "health-failure", want: "imported"},
		{name: "fast import skips observed intermediate phase", phase: "fast", want: "imported"},
		{name: "Plex miss with valid Silo agreement", phase: "plex", want: "confirmed"},
		{name: "held refresh", phase: "held", want: "imported"},
		{name: "unreadable Silo response", phase: "unreadable", want: "imported"},
		{name: "stale source generation", phase: "stale", want: "requested"},
		{name: "recorded mismatch", phase: "mismatch", want: "imported"},
		{name: "later upgrade", phase: "upgrade", want: "imported"},
		{name: "later removal", phase: "removal", want: "searching"},
		{name: "grab then import then file deleted", phase: "grab-removal", want: "searching"},
		{name: "grab then download failed", phase: "grab-failure", want: "searching"},
	} {
		t.Run(row.name, func(t *testing.T) {
			now := time.Now().UTC().Add(3 * time.Minute)
			imported, removed, grabbed, observed, unreadable := false, false, false, true, false
			file := "/movies/Arrival/movie.mkv"
			history := `[]`
			var f *movieAPI
			remote := requestTransport(func(r *http.Request) (*http.Response, error) {
				if r.URL.Host == "silo.invalid" {
					if r.Method == "POST" {
						return radarrResponse(202, `{}`), nil
					}
					if unreadable {
						return radarrResponse(503, `{}`), nil
					}
					if observed {
						return radarrResponse(200, `{"versions":[{"file_path":"`+file+`","file_size":42}]}`), nil
					}
					return radarrResponse(200, `{"versions":[]}`), nil
				}
				if r.URL.Host == "plex.invalid" {
					return radarrResponse(200, `{"MediaContainer":{"size":0,"Metadata":[]}}`), nil
				}
				if strings.HasSuffix(r.URL.Path, "/history/since") {
					return radarrResponse(200, history), nil
				}
				if strings.HasSuffix(r.URL.Path, "/movie/lookup") {
					return radarrResponse(200, `[{"tmdbId":329865,"title":"Arrival","year":2016}]`), nil
				}
				if strings.HasSuffix(r.URL.Path, "/queue/details") {
					if grabbed {
						return radarrResponse(200, `[{"movieId":31}]`), nil
					}
					return radarrResponse(200, `[]`), nil
				}
				if r.Method == "POST" {
					return radarrResponse(201, `{"id":31,"tmdbId":329865,"title":"Arrival"}`), nil
				}
				movie := `{"id":31,"tmdbId":329865,"title":"Arrival","path":"/movies/Arrival"}`
				if imported {
					movie = `{"id":31,"tmdbId":329865,"title":"Arrival","path":"/movies/Arrival","hasFile":true,"movieFile":{"id":7,"path":"` + file + `","size":42}}`
				}
				if strings.HasSuffix(r.URL.Path, "/movie/31") {
					if removed {
						return radarrResponse(404, `{}`), nil
					}
					return radarrResponse(200, movie), nil
				}
				if imported {
					return radarrResponse(200, `[`+movie+`]`), nil
				}
				if row.phase == "intent" && f != nil {
					read := f.call("GET", "/api/requests", nil, true)
					require.Equal(t, 200, read.Code, read.Body.String())
					var pending []map[string]any
					require.NoError(t, json.Unmarshal(read.Body.Bytes(), &pending))
					require.Len(t, pending, 1)
					require.Equal(t, "requested", pending[0]["progressStatus"])
					owner, err := f.db.OwnerID(t.Context())
					require.NoError(t, err)
					require.Equal(t, owner, pending[0]["ownerId"])
				}
				return radarrResponse(200, `[]`), nil
			})
			f = newMovieAPI(t, remote)
			owner, err := f.db.OwnerID(t.Context())
			require.NoError(t, err)
			poll := arr.New(f.db, zerolog.Nop(), remote, arr.WithRequests(f.requests))
			siloConnection, err := f.db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Requests: true, Refreshes: true}, Kind: "silo", Name: "Silo", URL: "http://silo.invalid", Libraries: []store.Library{{ID: "movies", Paths: []string{"/movies"}}}, SelectedLibraries: []string{"movies"}}, "secret")
			require.NoError(t, err)
			if row.phase == "plex" {
				_, err = f.db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Requests: true, Refreshes: true}, Kind: "plex", Name: "Plex", URL: "http://plex.invalid", Libraries: []store.Library{{ID: "movies", Paths: []string{"/movies"}}}, SelectedLibraries: []string{"movies"}}, "secret")
				require.NoError(t, err)
			}
			anchor := filepath.Join(t.TempDir(), "anchor")
			require.NoError(t, os.WriteFile(anchor, nil, 0600))
			runner := dispatch.New(f.db, 2*time.Minute, zerolog.Nop(), remote, dispatch.WithAnchorPath(anchor), dispatch.WithClock(func() time.Time { return now }))
			if row.phase == "fast" {
				imported = true
			}
			if row.phase != "intent" {
				require.NoError(t, poll.Poll(t.Context(), f.connection.ID))
			}
			w := f.call("POST", "/api/requests", map[string]any{"connectionId": f.connection.ID, "tmdbId": 329865, "qualityProfileId": 4, "rootFolderPath": "/movies"}, true)
			require.Contains(t, []int{200, 201}, w.Code, w.Body.String())
			var submitted map[string]any
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &submitted))
			if row.phase == "intent" {
				return
			}
			if row.phase == "grab" || strings.HasPrefix(row.phase, "grab-") {
				grabbed = true
				history = `[{"id":1,"movieId":31,"eventType":"grabbed","date":"` + now.Format(time.RFC3339Nano) + `","movie":{"id":31,"tmdbId":329865,"path":"/movies/Arrival"}}]`
				require.NoError(t, poll.Poll(t.Context(), f.connection.ID))
			}
			if strings.HasPrefix(row.phase, "grab-") {
				grabbed = false
				if row.phase == "grab-removal" {
					imported = true
					history = `[{"id":2,"movieId":31,"eventType":"downloadFolderImported","date":"` + now.Add(time.Minute).Format(time.RFC3339Nano) + `","movie":{"id":31,"tmdbId":329865,"path":"/movies/Arrival"},"data":{"importedPath":"` + file + `"}}]`
					require.NoError(t, poll.Poll(t.Context(), f.connection.ID))
				}
				imported = false
				event := "downloadFailed"
				if row.phase == "grab-removal" {
					event = "movieFileDeleted"
				}
				history = `[{"id":3,"movieId":31,"eventType":"` + event + `","date":"` + now.Add(2*time.Minute).Format(time.RFC3339Nano) + `","movie":{"id":31,"tmdbId":329865,"path":"/movies/Arrival"},"data":{"droppedPath":"` + file + `"}}]`
				require.NoError(t, poll.Poll(t.Context(), f.connection.ID))
			}
			if row.phase != "" && row.phase != "grab" && row.phase != "fast" && !strings.HasPrefix(row.phase, "grab-") {
				imported = true
				history = `[{"id":2,"movieId":31,"eventType":"downloadFolderImported","date":"` + now.Format(time.RFC3339Nano) + `","movie":{"id":31,"tmdbId":329865,"path":"/movies/Arrival"},"data":{"droppedPath":"` + file + `","importedPath":"` + file + `"}}]`
				require.NoError(t, poll.Poll(t.Context(), f.connection.ID))
				if row.phase == "held" {
					require.NoError(t, os.Remove(anchor))
				}
				require.NoError(t, runner.Dispatch(t.Context(), now))
				unreadable = row.phase == "unreadable"
				observed = row.phase != "mismatch"
				if row.phase != "import" && row.phase != "held" {
					passErr := runner.Pass(t.Context(), now.Add(time.Hour))
					if unreadable {
						require.Error(t, passErr)
					} else {
						require.NoError(t, passErr)
					}
				}
				if row.phase == "mismatch" {
					require.NoError(t, runner.Pass(t.Context(), now.Add(2*time.Hour)))
				}
				if row.phase == "health-failure" {
					unreadable = true
					gate := health.New(f.db, anchor, zerolog.Nop(), remote)
					require.Error(t, gate.Probe(t.Context(), siloConnection, "secret"))
				}
				if row.phase == "upgrade" || row.phase == "removal" {
					file = "/movies/Arrival/upgrade.mkv"
					event := "downloadFolderImported"
					if row.phase == "removal" {
						imported, removed = false, true
						event = "movieFileDeleted"
					}
					history = `[{"id":3,"movieId":31,"eventType":"` + event + `","date":"` + now.Add(time.Minute).Format(time.RFC3339Nano) + `","movie":{"id":31,"tmdbId":329865,"path":"/movies/Arrival"},"data":{"droppedPath":"` + file + `","importedPath":"` + file + `"}}]`
					require.NoError(t, poll.Poll(t.Context(), f.connection.ID))
				}
				if row.phase == "stale" {
					c := f.connection
					c.URL = "http://replacement.invalid"
					_, err = f.db.UpdateConnection(t.Context(), c, nil)
					require.NoError(t, err)
				}
			}
			w = f.call("GET", "/api/requests/"+submitted["id"].(string), nil, true)
			require.Equal(t, 200, w.Code, w.Body.String())
			var record map[string]any
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &record))
			require.Equal(t, owner, record["ownerId"])
			require.Equal(t, row.want, record["progressStatus"])
			if row.want == "confirmed" {
				require.Equal(t, "Silo", record["confirmedBy"])
			} else {
				require.NotContains(t, record, "confirmedBy")
			}
			if row.phase == "grab-removal" {
				var phases []string
				for _, event := range record["progressHistory"].([]any) {
					phases = append(phases, event.(map[string]any)["status"].(string))
				}
				require.Equal(t, []string{"requested", "downloading", "imported", "removed"}, phases)
			}
			if row.phase == "health-failure" {
				require.Contains(t, record["progressProblems"].([]any)[0], "Silo is currently unreadable")
			}
			if row.phase == "held" || row.phase == "unreadable" || row.phase == "stale" || row.phase == "mismatch" {
				require.NotEmpty(t, record["progressProblems"])
			}
			if row.phase == "fast" || row.phase == "upgrade" || row.phase == "removal" {
				var phases []string
				for _, event := range record["progressHistory"].([]any) {
					phases = append(phases, event.(map[string]any)["status"].(string))
				}
				require.NotContains(t, phases, "downloading")
				if row.phase != "fast" {
					require.Contains(t, phases, "imported")
				}
			}
		})
	}
}

func TestKeepSuccessOutcomesInUI(t *testing.T) {
	for _, row := range []struct {
		name, phase, want string
		posts             int
	}{
		{name: "file confirmed on Silo", phase: "confirmed", want: "confirmed"},
		{name: "existing mismatch reporting", phase: "mismatch", want: "imported", posts: 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			now := time.Now().UTC().Add(3 * time.Minute)
			imported := false
			history := `[]`
			var posts []string
			remote := requestTransport(func(r *http.Request) (*http.Response, error) {
				if r.URL.Host == "discord.com" {
					require.Equal(t, http.MethodPost, r.Method)
					data, err := io.ReadAll(r.Body)
					require.NoError(t, err)
					posts = append(posts, string(data))
					return radarrResponse(204, ``), nil
				}
				if r.URL.Host == "silo.invalid" {
					if r.Method == http.MethodPost {
						return radarrResponse(202, `{}`), nil
					}
					if row.phase == "mismatch" {
						return radarrResponse(200, `{"versions":[]}`), nil
					}
					return radarrResponse(200, `{"versions":[{"file_path":"/movies/Arrival/movie.mkv","file_size":42}]}`), nil
				}
				require.Equal(t, "radarr.invalid", r.URL.Host)
				if strings.HasSuffix(r.URL.Path, "/movie/lookup") {
					return radarrResponse(200, `[{"tmdbId":329865,"title":"Arrival","year":2016}]`), nil
				}
				if strings.HasSuffix(r.URL.Path, "/history/since") {
					return radarrResponse(200, history), nil
				}
				if strings.HasSuffix(r.URL.Path, "/queue/details") {
					return radarrResponse(200, `[]`), nil
				}
				if r.Method == http.MethodPost {
					return radarrResponse(201, `{"id":31,"tmdbId":329865,"title":"Arrival"}`), nil
				}
				movie := `{"id":31,"tmdbId":329865,"title":"Arrival","path":"/movies/Arrival"}`
				if imported {
					movie = `{"id":31,"tmdbId":329865,"title":"Arrival","path":"/movies/Arrival","hasFile":true,"movieFile":{"id":7,"path":"/movies/Arrival/movie.mkv","size":42}}`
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
			_, err := f.db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Requests: true, Refreshes: true}, Kind: "discord", Name: "Discord", URL: "https://discord.com/api/webhooks/123"}, "https://discord.com/api/webhooks/123/test-token")
			require.NoError(t, err)
			_, err = f.db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Requests: true, Refreshes: true}, Kind: "silo", Name: "Silo", URL: "http://silo.invalid", Libraries: []store.Library{{ID: "movies", Paths: []string{"/movies"}}}, SelectedLibraries: []string{"movies"}}, "secret")
			require.NoError(t, err)
			poll := arr.New(f.db, zerolog.Nop(), remote, arr.WithRequests(f.requests))
			require.NoError(t, poll.Poll(t.Context(), f.connection.ID))
			w := f.call("POST", "/api/requests", map[string]any{"connectionId": f.connection.ID, "tmdbId": 329865, "qualityProfileId": 4, "rootFolderPath": "/movies"}, true)
			require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
			var submitted map[string]any
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &submitted))
			anchor := filepath.Join(t.TempDir(), "anchor")
			require.NoError(t, os.WriteFile(anchor, nil, 0600))
			runner := dispatch.New(f.db, 2*time.Minute, zerolog.Nop(), remote, dispatch.WithAnchorPath(anchor), dispatch.WithClock(func() time.Time { return now }))
			imported = true
			history = `[{"id":1,"movieId":31,"eventType":"downloadFolderImported","date":"` + now.Format(time.RFC3339Nano) + `","movie":{"id":31,"tmdbId":329865,"path":"/movies/Arrival"},"data":{"importedPath":"/movies/Arrival/movie.mkv"}}]`
			require.NoError(t, poll.Poll(t.Context(), f.connection.ID))
			require.NoError(t, runner.Dispatch(t.Context(), now))
			require.NoError(t, runner.Pass(t.Context(), now.Add(time.Hour)))
			if row.phase == "mismatch" {
				require.NoError(t, runner.Pass(t.Context(), now.Add(2*time.Hour)))
			}
			w = f.call("GET", "/api/requests/"+submitted["id"].(string), nil, true)
			require.Equal(t, http.StatusOK, w.Code, w.Body.String())
			var record map[string]any
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &record))
			require.Equal(t, row.want, record["progressStatus"])
			require.Len(t, posts, row.posts)
			if row.posts > 0 {
				require.Contains(t, strings.ToLower(posts[0]), "mismatch")
			}
		})
	}
}

func TestProjectRequestedTVCompletionScope(t *testing.T) {
	for _, row := range []struct {
		name                   string
		aired, current, future int
		all, later             bool
		failing                bool
		want                   string
		catalog                bool
		uncovered              string
		outside, deleted       bool
		missingRequested       bool
	}{
		{name: "one requested episode confirmed", aired: 2, current: 1, want: "imported"},
		{name: "current aired scope confirmed with unaired distinct", aired: 1, current: 1, future: 1, want: "confirmed"},
		{name: "confirmed episode subsequently unreadable", aired: 1, current: 1, failing: true, want: "imported"},
		{name: "only unaired scope", future: 1, all: true, want: "searching"},
		{name: "later aired episode", aired: 2, current: 1, all: true, later: true, want: "imported"},
		{name: "later All seasons season", aired: 1, current: 1, future: 1, all: true, later: true, want: "confirmed"},
		{name: "catalog covers only one of two libraries", aired: 2, current: 2, catalog: true, uncovered: "library", want: "imported"},
		{name: "catalog cannot map second requested file", aired: 2, current: 2, catalog: true, uncovered: "unmapped", want: "imported"},
		{name: "requested season confirmed despite unrequested season file", aired: 1, current: 1, outside: true, want: "confirmed"},
		{name: "catalog confirms requested season despite missing unrequested season file", aired: 1, current: 1, catalog: true, outside: true, want: "confirmed"},
		{name: "catalog missing requested episode file blocks match", aired: 1, current: 1, catalog: true, missingRequested: true, want: "imported"},
		{name: "catalog match on failing Silo", aired: 1, current: 1, catalog: true, failing: true, want: "imported"},
		{name: "unrequested episode deletion excluded from history", aired: 1, current: 1, deleted: true, want: "confirmed"},
	} {
		t.Run(row.name, func(t *testing.T) {
			upstream := newSonarrFixture(t, true, "standard")
			upstream.series.Seasons = []sonarrSeason{{2, true}}
			filePath := "/tv/keep/Example/episode.mkv"
			if row.outside || row.deleted {
				filePath = "/tv/keep/Example/Season 2/episode.mkv"
			}
			upstream.episodes = []sonarrEpisode{}
			for i := 0; i < row.aired+row.future; i++ {
				if row.later && i == row.aired+row.future-1 {
					continue
				}
				upstream.episodes = append(upstream.episodes, sonarrEpisode{ID: int64(i + 1), SeriesID: 31, Season: 2, HasFile: i < row.current, Monitored: true})
			}
			var files []map[string]any
			for i := 0; i < row.current; i++ {
				name := filePath
				if row.uncovered != "" && i == 1 {
					name = "/other/Example/episode.mkv"
				}
				files = append(files, map[string]any{"id": i + 1, "path": name, "size": 42})
			}
			if row.outside {
				upstream.series.Seasons = append(upstream.series.Seasons, sonarrSeason{1, true})
				upstream.episodes = append(upstream.episodes, sonarrEpisode{ID: 99, SeriesID: 31, Season: 1, HasFile: true, Monitored: true})
				files = append(files, map[string]any{"id": 99, "path": "/tv/keep/Example/Season 1/episode.mkv", "size": 42})
			}
			historyAt := time.Now().UTC().Add(3 * time.Minute)
			history := `[{"id":1,"seriesId":31,"eventType":"downloadFolderImported","date":"` + historyAt.Format(time.RFC3339Nano) + `","series":{"id":31,"tvdbId":1234,"path":"/tv/keep/Example"},"data":{"importedPath":"` + filePath + `"}}]`
			var f *movieAPI
			unreadable := false
			remote := requestTransport(func(r *http.Request) (*http.Response, error) {
				if r.URL.Host == "silo.invalid" {
					if unreadable {
						return radarrResponse(503, `{}`), nil
					}
					if r.Method == "POST" {
						return radarrResponse(202, `{}`), nil
					}
					return radarrResponse(200, `{"versions":[{"file_path":"`+filePath+`","file_size":42}]}`), nil
				}
				if strings.HasSuffix(r.URL.Path, "/episode") && r.Method == "GET" {
					items := []map[string]any{}
					for i, e := range upstream.episodes {
						date := "2026-01-01T00:00:00Z"
						if i >= row.aired {
							date = "2099-01-01T00:00:00Z"
						}
						fileID := int64(0)
						if e.HasFile {
							fileID = e.ID
						}
						items = append(items, map[string]any{"id": e.ID, "seriesId": 31, "seasonNumber": e.Season, "hasFile": e.HasFile, "episodeFileId": fileID, "monitored": e.Monitored, "airDateUtc": date})
					}
					return upstream.response(200, items), nil
				}
				if strings.HasSuffix(r.URL.Path, "/episodefile") {
					if files == nil {
						files = []map[string]any{}
					}
					return upstream.response(200, files), nil
				}
				if strings.HasSuffix(r.URL.Path, "/history/since") {
					return radarrResponse(200, history), nil
				}
				return upstream.remote(r)
			})
			f = newMovieAPI(t, remote, "http://sonarr.invalid/base")
			c := f.connection
			c.Kind = "sonarr"
			c.Uses = &groups.Uses{Requests: true, Refreshes: true}
			var err error
			f.connection, err = f.db.UpdateConnection(t.Context(), c, nil)
			require.NoError(t, err)
			w := f.call("POST", "/api/requests", seriesInput(f, row.all), true)
			require.Equal(t, 200, w.Code, w.Body.String())
			var submitted map[string]any
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &submitted))
			poll := arr.New(f.db, zerolog.Nop(), remote, arr.WithRequests(f.requests))
			require.NoError(t, poll.Poll(t.Context(), f.connection.ID))
			libraries := []store.Library{{ID: "tv", Paths: []string{"/tv"}}}
			selected := []string{"tv"}
			if row.uncovered == "library" {
				libraries = append(libraries, store.Library{ID: "other", Paths: []string{"/other"}})
				selected = append(selected, "other")
			}
			siloConnection, err := f.db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Requests: true, Refreshes: true}, Kind: "silo", Name: "Silo", URL: "http://silo.invalid", Libraries: libraries, SelectedLibraries: selected}, "secret")
			require.NoError(t, err)
			anchor := filepath.Join(t.TempDir(), "anchor")
			require.NoError(t, os.WriteFile(anchor, nil, 0600))
			now := time.Now().UTC().Add(3 * time.Minute)
			runner := dispatch.New(f.db, 2*time.Minute, zerolog.Nop(), remote, dispatch.WithAnchorPath(anchor), dispatch.WithClock(func() time.Time { return now }))
			require.NoError(t, poll.Poll(t.Context(), f.connection.ID))
			if row.catalog {
				titles, err := f.db.ArrTitles(t.Context(), f.connection.ID)
				require.NoError(t, err)
				catalogFiles := []store.LibraryFile{{LibraryID: "tv", Path: filePath, Size: 42}}
				if row.missingRequested {
					catalogFiles = nil
				}
				require.NoError(t, f.db.SaveLibraryCompare(t.Context(), siloConnection, []store.CompareSource{{Connection: f.connection, Titles: titles, Before: titles}}, catalogFiles, nil, true, now, now.Format("2006-01-02"), nil, ""))
			} else {
				require.NoError(t, runner.Dispatch(t.Context(), now))
				require.NoError(t, runner.Pass(t.Context(), now.Add(time.Hour)))
			}
			if row.deleted {
				history = `[{"id":2,"seriesId":31,"episodeId":99,"eventType":"episodeFileDeleted","date":"` + historyAt.Add(time.Minute).Format(time.RFC3339Nano) + `","series":{"id":31,"tvdbId":1234,"path":"/tv/keep/Example"},"data":{"droppedPath":"/tv/keep/Example/Season 1/episode.mkv"}}]`
				require.NoError(t, poll.Poll(t.Context(), f.connection.ID))
			}
			if row.failing {
				unreadable = true
				gate := health.New(f.db, anchor, zerolog.Nop(), remote)
				require.Error(t, gate.Probe(t.Context(), siloConnection, "secret"))
			}
			if row.later {
				season := 2
				if row.future > 0 {
					season = 3
					upstream.series.Seasons = append(upstream.series.Seasons, sonarrSeason{3, true})
				}
				upstream.episodes = append(upstream.episodes, sonarrEpisode{ID: int64(row.aired + row.future), SeriesID: 31, Season: season, Monitored: true})
				require.NoError(t, poll.Poll(t.Context(), f.connection.ID))
			}
			w = f.call("GET", "/api/requests/"+submitted["id"].(string), nil, true)
			require.Equal(t, 200, w.Code, w.Body.String())
			var record map[string]any
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &record))
			require.Equal(t, row.want, record["progressStatus"])
			counts := record["progressCounts"].(map[string]any)
			episodes := record["progress"].(map[string]any)["episodes"].([]any)
			require.Len(t, episodes, row.aired+row.future)
			for i, value := range episodes {
				episode := value.(map[string]any)
				require.EqualValues(t, i+1, episode["id"])
				require.Contains(t, []float64{2, 3}, episode["season"])
				require.IsType(t, "", episode["airDateUtc"])
				if i < row.current {
					require.Equal(t, map[string]any{"path": files[i]["path"], "size": float64(42)}, episode["file"])
				} else {
					require.NotContains(t, episode, "file")
				}
			}
			require.EqualValues(t, row.aired, counts["aired"])
			require.EqualValues(t, row.future, counts["unaired"])
			confirmed := row.current
			if row.uncovered != "" {
				confirmed = 1
			}
			if row.failing || row.missingRequested {
				confirmed = 0
			}
			require.EqualValues(t, confirmed, counts["confirmed"])
			if row.outside {
				require.Empty(t, record["progressProblems"])
			}
			if row.deleted {
				for _, value := range record["progressHistory"].([]any) {
					require.NotEqual(t, "removed", value.(map[string]any)["status"])
				}
			}
			if row.failing {
				require.Contains(t, record["progressProblems"].([]any)[0], "Silo is currently unreadable")
			}
			require.Equal(t, row.all || row.future > 0, record["ongoing"])
		})
	}
}
