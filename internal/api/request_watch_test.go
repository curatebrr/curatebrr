// SPDX-License-Identifier: GPL-2.0-or-later

package api_test

import (
	"database/sql"
	"encoding/json/v2"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
)

func TestRequestWatchedProgress(t *testing.T) {
	f := newMovieAPI(t, requestTransport(func(r *http.Request) (*http.Response, error) {
		t.Fatalf("request reads must not poll upstream: %s", r.URL.Path)
		return nil, nil
	}))
	owner, err := f.db.OwnerID(t.Context())
	require.NoError(t, err)
	movie, _, err := f.db.BeginMovieRequest(t.Context(), store.MovieRequest{OwnerID: owner, ConnectionID: f.connection.ID, ArrGeneration: f.connection.ArrGeneration, TMDBID: 329865})
	require.NoError(t, err)
	series, err := f.db.BeginSeriesRequest(t.Context(), store.SeriesRequest{OwnerID: owner, ConnectionID: "saved-sonarr", TVDBID: 1234})
	require.NoError(t, err)
	series.Seasons = []int{1, 3}
	series.Progress = store.SeriesProgress{Total: 3}
	_, err = f.db.SaveSeriesRequest(t.Context(), series)
	require.NoError(t, err)
	server, err := f.db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Playback: true}, Kind: "silo", Name: "Silo", URL: "http://silo.invalid"}, "secret")
	require.NoError(t, err)
	plex, err := f.db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Playback: true}, Kind: "plex", Name: "Plex", URL: "http://plex.invalid"}, "secret")
	require.NoError(t, err)
	read := func(id string) map[string]any {
		t.Helper()
		w := f.call("GET", "/api/requests/"+id, nil, true)
		require.Equal(t, 200, w.Code, w.Body.String())
		var result map[string]any
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &result))
		list := f.call("GET", "/api/requests", nil, true)
		require.Equal(t, 200, list.Code, list.Body.String())
		var records []map[string]any
		require.NoError(t, json.Unmarshal(list.Body.Bytes(), &records))
		found := false
		for _, record := range records {
			if record["id"] == id {
				found = true
				require.Equal(t, result["watch"], record["watch"], "list and detail watched summaries differ")
			}
		}
		identity := "tmdb:329865"
		if id == series.ID {
			identity = "tvdb:1234"
		}
		filtered := f.call("GET", "/api/requests?identity="+identity, nil, true)
		require.Equal(t, 200, filtered.Code)
		var rows []map[string]any
		require.NoError(t, json.Unmarshal(filtered.Body.Bytes(), &rows))
		require.Len(t, rows, 1)
		require.Equal(t, result["id"], rows[0]["id"])
		require.Equal(t, result["watch"], rows[0]["watch"])
		require.True(t, found)
		return result
	}
	save := func(native, viewer, kind string, completed *bool, tmdb, tvdb int64, season, episode int64, ended string) {
		t.Helper()
		connection, source := server, "silo"
		if kind == "plex" {
			connection, source = plex, "recorder"
		}
		require.NoError(t, f.db.BeginWatchSync(t.Context(), connection, "installation"))
		require.NoError(t, f.db.SaveWatchPage(t.Context(), connection, "installation", []store.ViewerPlay{{Viewer: store.Viewer{NativeID: viewer, Name: viewer}, Play: store.Play{
			NativeID: native, ServerKind: kind, ServerID: "installation", Source: source, StartedAt: "2026-12-01T12:00:00.000000000Z", EndedAt: ended, Completed: completed, TMDBID: new(tmdb), TVDBID: new(tvdb), SeasonNumber: new(season), EpisodeNumber: new(episode),
		}}}, nil, true))
	}
	require.NotContains(t, read(movie.ID), "watch")
	require.NotContains(t, read(series.ID), "watch")
	for _, complete := range []*bool{new(false), nil} {
		save("incomplete", "Soren", "silo", complete, 329865, 1234, 1, 1, "2026-12-01T13:00:00.000000000Z")
		require.NotContains(t, read(movie.ID), "watch")
		require.NotContains(t, read(series.ID), "watch")
	}
	save("movie-first", "Soren", "silo", new(true), 329865, 0, 0, 0, "2026-12-02T13:00:00.000000000Z")
	require.Equal(t, map[string]any{"watched": float64(1), "total": float64(1), "viewers": float64(1), "viewerName": "Soren", "endedAt": "2026-12-02T13:00:00.000000000Z"}, read(movie.ID)["watch"])
	save("movie-second", "Alex", "plex", new(true), 329865, 0, 0, 0, "2026-12-03T13:00:00.000000000Z")
	save("movie-repeat", "Alex", "plex", new(true), 329865, 0, 0, 0, "2026-12-04T13:00:00.000000000Z")
	require.Equal(t, map[string]any{"watched": float64(1), "total": float64(1), "viewers": float64(2), "viewerName": "Alex", "endedAt": "2026-12-04T13:00:00.000000000Z"}, read(movie.ID)["watch"])
	save("other-movie", "Other", "plex", new(true), 999, 0, 0, 0, "2026-12-05T13:00:00.000000000Z")
	require.Equal(t, "Alex", read(movie.ID)["watch"].(map[string]any)["viewerName"])
	save("s1e1", "Soren", "silo", new(true), 0, 1234, 1, 1, "2026-12-02T13:00:00.000000000Z")
	save("s1e1-repeat", "Alex", "plex", new(true), 0, 1234, 1, 1, "2026-12-03T13:00:00.000000000Z")
	save("outside", "Other", "silo", new(true), 0, 1234, 2, 1, "2026-12-05T13:00:00.000000000Z")
	save("other-series", "Other", "silo", new(true), 0, 999, 1, 2, "2026-12-05T13:00:00.000000000Z")
	require.Equal(t, map[string]any{"watched": float64(1), "total": float64(3), "viewers": float64(2), "viewerName": "Alex", "endedAt": "2026-12-03T13:00:00.000000000Z"}, read(series.ID)["watch"])
	series.Progress.Total = 0
	_, err = f.db.SaveSeriesRequest(t.Context(), series)
	require.NoError(t, err)
	unknown := read(series.ID)["watch"].(map[string]any)
	require.NotContains(t, unknown, "total")
	require.Equal(t, map[string]any{"watched": float64(1), "viewers": float64(2), "viewerName": "Alex", "endedAt": "2026-12-03T13:00:00.000000000Z"}, unknown)
	series.Progress.Total = 3
	_, err = f.db.SaveSeriesRequest(t.Context(), series)
	require.NoError(t, err)
	save("s3e1", "Soren", "silo", new(true), 0, 1234, 3, 1, "2026-12-04T13:00:00.000000000Z")
	save("s3e2", "Soren", "silo", new(true), 0, 1234, 3, 2, "2026-12-04T14:00:00.000000000Z")
	require.Equal(t, 3, int(read(series.ID)["watch"].(map[string]any)["watched"].(float64)))
	save("s1e0", "Soren", "silo", new(true), 0, 1234, 1, 0, "2026-12-04T15:00:00.000000000Z")
	require.Equal(t, map[string]any{"watched": float64(3), "total": float64(3), "viewers": float64(2), "viewerName": "Soren", "endedAt": "2026-12-04T15:00:00.000000000Z"}, read(series.ID)["watch"])
	list := f.call("GET", "/api/requests", nil, true)
	require.Equal(t, 200, list.Code, list.Body.String())
	require.Contains(t, list.Body.String(), `"viewerName":"Alex"`)
	seed, err := sql.Open("sqlite", f.path)
	require.NoError(t, err)
	defer func() { require.NoError(t, seed.Close()) }()
	_, err = seed.ExecContext(t.Context(), `DROP TABLE watch_plays`)
	require.NoError(t, err)
	require.NotContains(t, read(movie.ID), "watch")
	require.NotContains(t, read(series.ID), "watch")
	list = f.call("GET", "/api/requests", nil, true)
	require.Equal(t, 200, list.Code, list.Body.String())
	require.NotContains(t, list.Body.String(), `"watch"`)
}
