// SPDX-License-Identifier: GPL-2.0-or-later

package api_test

import (
	"encoding/json/v2"
	"fmt"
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

func TestActivitySeriesIdentityDoesNotMatchMovie(t *testing.T) {
	upstream := newSonarrFixture(t, true, "standard")
	upstream.series.Seasons = []sonarrSeason{{1, true}}
	one := map[string]any{"id": 1, "seasonNumber": 1, "path": "/tv/keep/Example/Season 01/Example - S01E01.mkv", "relativePath": "Season 01/Example - S01E01.mkv", "size": 42}
	two := map[string]any{"id": 2, "seasonNumber": 1, "path": "/tv/keep/Example/Season 01/Example - S01E02.mkv", "relativePath": "Season 01/Example - S01E02.mkv", "size": 42}
	files := []map[string]any{one}
	monday := time.Now().UTC().Add(3 * time.Minute)
	tuesday := monday.Add(24 * time.Hour)
	event := func(id int, at time.Time, file map[string]any) string {
		return fmt.Sprintf(`{"id":%d,"seriesId":31,"eventType":"downloadFolderImported","date":%q,"series":{"id":31,"tvdbId":1234,"path":"/tv/keep/Example"},"data":{"importedPath":%q}}`, id, at.Format(time.RFC3339Nano), file["path"])
	}
	history := "[" + event(1, monday, one) + "]"
	reading := false
	remote := requestTransport(func(r *http.Request) (*http.Response, error) {
		require.False(t, reading, "activity must not call upstream")
		if r.URL.Host == "silo.invalid" {
			if r.Method == http.MethodPost {
				return radarrResponse(202, `{}`), nil
			}
			versions := []map[string]any{}
			for _, file := range files {
				versions = append(versions, map[string]any{"file_path": file["path"], "file_size": file["size"]})
			}
			return upstream.response(200, map[string]any{"versions": versions}), nil
		}
		require.False(t, strings.HasSuffix(r.URL.Path, "/api/v3/episode"), "activity hydration must not add an episode read")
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
	poll := arr.New(f.db, zerolog.Nop(), remote, arr.WithRequests(f.requests))
	require.NoError(t, poll.Poll(t.Context(), f.connection.ID))
	_, err = f.db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Refreshes: true}, Kind: "silo", Name: "Silo", URL: "http://silo.invalid", Libraries: []store.Library{{ID: "tv", Paths: []string{"/tv"}}}, SelectedLibraries: []string{"tv"}}, "secret")
	require.NoError(t, err)
	anchor := filepath.Join(t.TempDir(), "anchor")
	require.NoError(t, os.WriteFile(anchor, nil, 0600))
	for _, at := range []time.Time{monday, tuesday} {
		runner := dispatch.New(f.db, 2*time.Minute, zerolog.Nop(), remote, dispatch.WithAnchorPath(anchor), dispatch.WithClock(func() time.Time { return at }))
		require.NoError(t, poll.Poll(t.Context(), f.connection.ID))
		require.NoError(t, runner.Dispatch(t.Context(), at))
		require.NoError(t, runner.Pass(t.Context(), at.Add(time.Hour)))
		files = []map[string]any{one, two}
		history = "[" + event(1, monday, one) + "," + event(2, tuesday, two) + "]"
	}
	plex, err := f.db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Refreshes: true}, Kind: "plex", Name: "Plex Movies", URL: "http://plex.invalid", Libraries: []store.Library{{ID: "movies", Type: "movie", Paths: []string{"/movies"}}}, SelectedLibraries: []string{"movies"}}, "secret")
	require.NoError(t, err)
	require.NoError(t, f.db.SaveLibraryCompare(t.Context(), plex, nil, []store.LibraryFile{{LibraryID: "movies", Path: "/movies/Other/movie.mkv", Size: 7, Identities: []string{"tvdb:1234"}, Series: false}}, nil, true, time.Now(), "2026-11-28", nil, ""))
	reading = true
	w := f.call("GET", "/api/activity?state=confirmed&since="+url.QueryEscape(monday.Add(12*time.Hour).Format(time.RFC3339Nano)), nil, true)
	require.Equal(t, 200, w.Code, w.Body.String())
	var result struct {
		Episodes []struct {
			MediaServers []struct {
				Kind string `json:"kind"`
			} `json:"mediaServers"`
			Seasons []struct {
				Season   int `json:"season"`
				Episodes []struct {
					Name        string    `json:"name"`
					ConfirmedAt time.Time `json:"confirmedAt"`
				} `json:"episodes"`
			} `json:"seasons"`
		} `json:"episodes"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &result))
	require.Len(t, result.Episodes, 1, w.Body.String())
	for _, server := range result.Episodes[0].MediaServers {
		require.NotEqual(t, "plex", server.Kind, "a movie holding tvdb:1234 must not be listed for the series tvdb:1234")
	}
	require.Len(t, result.Episodes[0].Seasons, 1, w.Body.String())
	require.Equal(t, 1, result.Episodes[0].Seasons[0].Season)
	require.Len(t, result.Episodes[0].Seasons[0].Episodes, 1, w.Body.String())
	require.Equal(t, "Example - S01E02.mkv", result.Episodes[0].Seasons[0].Episodes[0].Name)
	require.True(t, tuesday.Add(time.Hour).Equal(result.Episodes[0].Seasons[0].Episodes[0].ConfirmedAt))
}
