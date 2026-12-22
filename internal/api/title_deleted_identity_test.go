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

func TestTitleDeletedReceiptOverridesCatalogIdentity(t *testing.T) {
	f := newMovieAPI(t, requestTransport(func(*http.Request) (*http.Response, error) { return radarrResponse(503, `{}`), nil }))
	title := store.ArrTitle{ID: 31, Key: "/media/Title", Path: "/media/Title", ExternalID: "tmdb:969681", Files: []store.ArrFile{{Path: "/media/Title/current.mkv", Size: 42}}}
	require.NoError(t, f.db.SaveArrPoll(t.Context(), f.connection, time.Now(), nil, []store.ArrTitle{title}, true))
	server, err := f.db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Requests: true, Refreshes: true}, Kind: "silo", Name: "Silo", URL: "http://silo.invalid", Libraries: []store.Library{{ID: "chosen", Type: "movies", Paths: []string{"/media"}}}, SelectedLibraries: []string{"chosen"}}, "secret")
	require.NoError(t, err)
	files := []store.LibraryFile{{LibraryID: "chosen", Path: title.Files[0].Path, Size: 42, Identities: []string{"tmdb:969681"}}}
	observations := []store.RefreshConfirmation{{Origin: "compare", ServerID: server.ID, ServerRevision: server.Revision, ConnectionID: f.connection.ID, SourceKind: "radarr", TitleID: title.ID, Title: title, Folder: title.Path, LibraryID: "chosen", TargetRevision: "compare", State: store.ConfirmationDeleted}}
	require.NoError(t, f.db.SaveLibraryCompare(t.Context(), server, []store.CompareSource{{Connection: f.connection, Titles: []store.ArrTitle{title}, Before: []store.ArrTitle{title}}}, files, observations, true, time.Now(), "2026-11-28", nil, ""))
	removed := title
	removed.Removed, removed.Files = true, nil
	require.NoError(t, f.db.SaveArrPoll(t.Context(), f.connection, time.Now(), nil, []store.ArrTitle{removed}, false))
	w := f.call("GET", "/api/requests/title?connectionId="+f.connection.ID+"&identity=tmdb:969681", nil, true)
	require.Equal(t, 200, w.Code, w.Body.String())
	var result struct {
		ArrStatus    string `json:"arrStatus"`
		MediaServers []struct {
			Status    string `json:"status"`
			InLibrary bool   `json:"inLibrary"`
		} `json:"mediaServers"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &result))
	require.Equal(t, "removed", result.ArrStatus)
	require.Len(t, result.MediaServers, 1)
	require.Equal(t, "deleted", result.MediaServers[0].Status)
	require.False(t, result.MediaServers[0].InLibrary, "a newer deletion confirmation must not render as In library")
}
