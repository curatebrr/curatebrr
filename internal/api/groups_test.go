// SPDX-License-Identifier: GPL-2.0-or-later

package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
)

func TestGroupPreviewIsLocalAndReadOnly(t *testing.T) {
	db := openTestStore(t)
	arr, err := db.CreateConnection(t.Context(), store.Connection{Kind: "sonarr", Name: "TV", URL: "https://example.invalid/private"}, "never-public")
	require.NoError(t, err)
	var router routerOptions
	WithGroups(db, groups.Providers{})(&router)
	send := func(method, path string, body any, status int) groupResponse {
		t.Helper()
		data, err := json.Marshal(body)
		require.NoError(t, err)
		req := httptest.NewRequestWithContext(t.Context(), method, path, bytes.NewReader(data))
		req.Header.Set("Content-Type", "application/json")
		result := httptest.NewRecorder()
		router.groups.ServeHTTP(result, req)
		require.Equal(t, status, result.Code, result.Body.String())
		require.NotContains(t, result.Body.String(), "private")
		require.NotContains(t, result.Body.String(), "never-public")
		var response groupResponse
		if status == http.StatusOK {
			require.NoError(t, json.Unmarshal(result.Body.Bytes(), &response))
			require.False(t, response.Active)
			require.False(t, response.Chosen)
		}
		return response
	}
	before := send("GET", "/", nil, 200)
	require.True(t, before.Resolved.Allows(groups.Requests, arr.ID))
	next := groups.Defaults()
	next.Connections[arr.ID] = groups.Uses{Refreshes: true}
	preview := send("POST", "/preview", next, 200)
	require.Equal(t, groups.Off, preview.Resolved.Groups[groups.Requests].State)
	require.Equal(t, groups.NeedsSetup, preview.Resolved.Groups[groups.Refreshes].State)
	next.Connections[arr.ID] = groups.Uses{Playback: true}
	send("POST", "/preview", next, 400)
	delete(next.Connections, arr.ID)
	send("POST", "/preview", next, 400)
	next.Connections[arr.ID] = groups.Uses{}
	next.Groups[groups.Playback].Options[groups.Discover] = true
	send("POST", "/preview", next, 400)
	next = groups.Defaults()
	next.Connections[arr.ID] = groups.Uses{}
	delete(next.Sources, groups.Fanart)
	send("POST", "/preview", next, 400)
	send("PUT", "/", next, 405)
	require.Equal(t, before, send("GET", "/", nil, 200))
}
