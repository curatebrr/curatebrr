// SPDX-License-Identifier: GPL-2.0-or-later

package api_test

import (
	"database/sql"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
)

func TestOwnerRequestBookmarkKeepsEveryMatchingRequest(t *testing.T) {
	f := confirmationAPI(t)
	ctx := t.Context()
	other, err := f.db.CreateConnection(ctx, store.Connection{Uses: &groups.Uses{Requests: true}, Kind: "radarr", Name: "Second", URL: "http://second.invalid"}, "fixture")
	require.NoError(t, err)
	for _, c := range []store.Connection{f.connection, other} {
		for _, id := range []int64{42, 43} {
			_, _, err := f.db.BeginMovieRequest(ctx, store.MovieRequest{OwnerID: "owner", ConnectionID: c.ID, ArrGeneration: c.ArrGeneration, TMDBID: id})
			require.NoError(t, err)
		}
	}
	series, err := f.db.CreateConnection(ctx, store.Connection{Uses: &groups.Uses{Requests: true}, Kind: "sonarr", Name: "Shows", URL: "http://sonarr.invalid"}, "fixture")
	require.NoError(t, err)
	_, err = f.db.BeginSeriesRequest(ctx, store.SeriesRequest{OwnerID: "owner", ConnectionID: series.ID, ArrGeneration: series.ArrGeneration, TVDBID: 42})
	require.NoError(t, err)
	list := func(query string) []map[string]any {
		w := f.call("GET", "/api/requests"+query, nil, true)
		require.Equal(t, 200, w.Code, w.Body.String())
		var rows []map[string]any
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &rows))
		return rows
	}
	all := list("")
	require.Len(t, all, 5)
	for _, tc := range []struct {
		identity, field string
		count           int
	}{{"tmdb:42", "tmdbId", 2}, {"tvdb:42", "tvdbId", 1}} {
		var want []map[string]any
		for _, row := range all {
			if row[tc.field] == float64(42) {
				want = append(want, row)
			}
		}
		require.Len(t, want, tc.count)
		require.Equal(t, want, list("?identity="+tc.identity))
	}
	require.Empty(t, list("?identity=tmdb:999"))
	for _, bad := range []string{"", "tmdb:0", "tvdb:-1", "other:42", "tmdb:42&identity=tmdb:43"} {
		require.Equal(t, 400, f.call("GET", "/api/requests?identity="+bad, nil, true).Code)
	}
}

func TestBookmarkSkipsUnrelatedCatalogFiles(t *testing.T) {
	f := confirmationAPI(t)
	ctx := t.Context()
	_, title := saveMovieImport(t, f, 42)
	other := store.ArrTitle{ID: 32, Key: "/arr/Other", Path: "/arr/Other", ExternalID: "tmdb:42", Files: []store.ArrFile{{Path: "/arr/Other/a.mkv", Size: 10}}}
	_, _, err := f.db.BeginMovieRequest(ctx, store.MovieRequest{OwnerID: "owner", ConnectionID: f.connection.ID, ArrGeneration: f.connection.ArrGeneration, TMDBID: 42})
	require.NoError(t, err)
	require.NoError(t, f.db.SaveArrPoll(ctx, f.connection, time.Now(), nil, []store.ArrTitle{title, other}, false))
	plex := addVideoServer(t, f, "plex", "Cinema", "/mounted")
	compareRequestFiles(t, f, plex, time.Now(), store.LibraryFile{LibraryID: "video", Path: "/mounted/Arrival/movie.mkv", Size: 42, Identities: []string{title.ExternalID}}, store.LibraryFile{LibraryID: "video", Path: "/mounted/Other/a.mkv", Size: 10, Identities: []string{other.ExternalID}})
	db, err := sql.Open("sqlite", f.path)
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, "UPDATE library_files SET observed_at='unreadable' WHERE path='/mounted/Other/a.mkv'")
	require.NoError(t, err)
	require.NoError(t, db.Close())
	require.Equal(t, 500, f.call("GET", "/api/requests", nil, true).Code)
	w := f.call("GET", "/api/requests?identity="+title.ExternalID, nil, true)
	require.Equal(t, 200, w.Code)
	var rows []struct {
		ProgressStatus string
		MediaServers   []struct{ InLibrary bool }
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &rows))
	require.Len(t, rows, 1)
	require.Equal(t, "confirmed", rows[0].ProgressStatus)
	require.Len(t, rows[0].MediaServers, 1)
	require.True(t, rows[0].MediaServers[0].InLibrary)
}
