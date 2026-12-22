// SPDX-License-Identifier: GPL-2.0-or-later

package api_test

import (
	"encoding/json/v2"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
)

func TestTokenRotationKeepsVideoReads(t *testing.T) {
	for _, kind := range []string{"plex", "silo"} {
		for _, catalogOnly := range []bool{false, true} {
			t.Run(kind+map[bool]string{true: "/catalog", false: "/confirmation"}[catalogOnly], func(t *testing.T) {
				f := newMovieAPI(t, requestTransport(func(_ *http.Request) (*http.Response, error) { return radarrResponse(503, `{}`), nil }))
				ctx := t.Context()
				at := time.Now().UTC()
				title := store.ArrTitle{ID: 31, Key: "/media/Arrival", Path: "/media/Arrival", Name: "Arrival", ExternalID: "tmdb:329865", Files: []store.ArrFile{{Path: "/media/Arrival/current.mkv", Size: 99}}}
				require.NoError(t, f.db.SaveArrPoll(ctx, f.connection, at, nil, []store.ArrTitle{title}, true))
				libraryType := "movies"
				if kind == "plex" {
					libraryType = "movie"
				}
				server, err := f.db.CreateConnection(ctx, store.Connection{Uses: &groups.Uses{Requests: true, Refreshes: true}, Kind: kind, Name: kind, URL: "http://server.invalid", Libraries: []store.Library{{ID: "movies", Type: libraryType, Paths: []string{"/media"}}}, SelectedLibraries: []string{"movies"}}, "old")
				require.NoError(t, err)
				observations := []store.RefreshConfirmation{{Origin: "compare", LibraryID: "movies", ServerID: server.ID, ConnectionID: f.connection.ID, SourceKind: "radarr", TitleID: title.ID, Folder: title.Path, TargetRevision: "compare", ServerRevision: server.Revision, Title: title, Expected: title.Files, State: store.ConfirmationConfirmed, FinishedAt: at}}
				if catalogOnly {
					observations = nil
				}
				require.NoError(t, f.db.SaveLibraryCompare(ctx, server, []store.CompareSource{{Connection: f.connection, Titles: []store.ArrTitle{title}, Before: []store.ArrTitle{title}}}, []store.LibraryFile{{LibraryID: "movies", Path: title.Files[0].Path, Size: 99, Identities: []string{title.ExternalID}}}, observations, true, at, at.Format(time.DateOnly), nil, ""))
				if kind == "plex" && !catalogOnly {
					companion, err := f.db.CreateConnection(ctx, store.Connection{Uses: &groups.Uses{Requests: true, Playback: true, Refreshes: true}, Kind: "silo", URL: "http://silo.invalid", Libraries: server.Libraries, SelectedLibraries: server.SelectedLibraries}, "token")
					require.NoError(t, err)
					other := observations[0]
					other.ServerID = companion.ID
					other.ServerRevision = companion.Revision
					require.NoError(t, f.db.SaveLibraryCompare(ctx, companion, []store.CompareSource{{Connection: f.connection, Titles: []store.ArrTitle{title}, Before: []store.ArrTitle{title}}}, nil, []store.RefreshConfirmation{other}, true, at, at.Format(time.DateOnly), nil, ""))
				}
				owner, err := f.db.OwnerID(ctx)
				require.NoError(t, err)
				request, _, err := f.db.BeginMovieRequest(ctx, store.MovieRequest{OwnerID: owner, ConnectionID: f.connection.ID, ArrGeneration: f.connection.ArrGeneration, TMDBID: 329865})
				require.NoError(t, err)
				request.State = "accepted"
				request.Movie = []byte(`{"id":31,"tmdbId":329865,"title":"Arrival"}`)
				_, err = f.db.SaveMovieRequest(ctx, request)
				require.NoError(t, err)
				paths := []string{"/api/requests/" + request.ID, "/api/requests/title?connectionId=" + f.connection.ID + "&identity=tmdb:329865"}
				if !catalogOnly {
					paths = append(paths, "/api/activity?since="+at.Add(-time.Minute).Format(time.RFC3339Nano))
				}
				before := make([]any, len(paths))
				for i, path := range paths {
					w := f.call("GET", path, nil, true)
					require.Equal(t, 200, w.Code, w.Body.String())
					require.NoError(t, json.Unmarshal(w.Body.Bytes(), &before[i]))
					require.Contains(t, w.Body.String(), server.ID)
				}
				_, err = f.db.UpdateConnection(ctx, server, new("new"))
				require.NoError(t, err)
				for i, path := range paths {
					w := f.call("GET", path, nil, true)
					require.Equal(t, 200, w.Code, w.Body.String())
					var after any
					require.NoError(t, json.Unmarshal(w.Body.Bytes(), &after))
					require.Equal(t, before[i], after, path)
				}
			})
		}
	}
}
