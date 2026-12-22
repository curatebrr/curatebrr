// SPDX-License-Identifier: GPL-2.0-or-later

package api_test

import (
	"encoding/json/v2"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
)

func TestActivityIdentityDoesNotConfirmObsoleteFile(t *testing.T) {
	f := newMovieAPI(t, requestTransport(func(r *http.Request) (*http.Response, error) {
		t.Fatalf("activity must not call upstream: %s", r.URL)
		return nil, nil
	}))
	now := time.Now().UTC()
	title := store.ArrTitle{ID: 31, Key: "/media/Arrival", Path: "/media/Arrival", Name: "Arrival", ExternalID: "tmdb:329865", Files: []store.ArrFile{{Path: "/media/Arrival/current.mkv", Size: 99}}}
	require.NoError(t, f.db.SaveArrPoll(t.Context(), f.connection, now, nil, []store.ArrTitle{title}, true))
	sources := []store.CompareSource{{Connection: f.connection, Titles: []store.ArrTitle{title}, Before: []store.ArrTitle{title}}}
	silo, err := f.db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Refreshes: true}, Kind: "silo", Name: "Silo", URL: "http://silo.invalid", Libraries: []store.Library{{ID: "movies", Type: "movies", Paths: []string{"/media"}}}, SelectedLibraries: []string{"movies"}}, "secret")
	require.NoError(t, err)
	observation := store.RefreshConfirmation{Origin: "compare", LibraryID: "movies", ServerID: silo.ID, ConnectionID: f.connection.ID, SourceKind: "radarr", TitleID: title.ID, Folder: title.Path, TargetRevision: "compare", ServerRevision: silo.Revision, Title: title, Expected: title.Files, State: store.ConfirmationConfirmed, FinishedAt: now}
	require.NoError(t, f.db.SaveLibraryCompare(t.Context(), silo, sources, []store.LibraryFile{{LibraryID: "movies", Path: title.Files[0].Path, Size: 99}}, []store.RefreshConfirmation{observation}, true, now, "2026-11-28", nil, ""))
	plex, err := f.db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Refreshes: true}, Kind: "plex", Name: "Plex old file", URL: "http://plex.invalid", Libraries: []store.Library{{ID: "movies", Type: "movie", Paths: []string{"/media"}}}, SelectedLibraries: []string{"movies"}}, "secret")
	require.NoError(t, err)
	require.NoError(t, f.db.SaveLibraryCompare(t.Context(), plex, sources, []store.LibraryFile{{LibraryID: "movies", Path: "/media/Arrival/obsolete.mkv", Size: 42, Identities: []string{"tmdb:329865"}}}, nil, true, now, "2026-11-28", nil, ""))
	w := f.call("GET", "/api/activity?state=confirmed&since="+url.QueryEscape(now.Add(-time.Minute).Format(time.RFC3339Nano)), nil, true)
	require.Equal(t, 200, w.Code, w.Body.String())
	var result struct {
		Movies []struct {
			MediaServers []struct {
				Name string `json:"name"`
			} `json:"mediaServers"`
		} `json:"movies"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &result))
	require.Len(t, result.Movies, 1)
	require.Len(t, result.Movies[0].MediaServers, 1, "only Silo has the current file; Plex holds an obsolete version")
	require.Equal(t, "Silo", result.Movies[0].MediaServers[0].Name)
}
