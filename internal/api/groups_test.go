// SPDX-License-Identifier: GPL-2.0-or-later

package api

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/auth"
	"github.com/curatebrr/curatebrr/internal/connections"
	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
)

func TestGroupPreviewIsLocalAndReadOnly(t *testing.T) {
	db := openTestStore(t)
	arr, err := db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Requests: true}, Kind: "sonarr", Name: "TV", URL: "https://example.invalid/private"}, "never-public")
	require.NoError(t, err)
	var router routerOptions
	WithGroups(db, groups.Providers{})(&router)
	send := func(method, path string, body any, status int) store.GroupView {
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
		var response store.GroupView
		if status == http.StatusOK {
			require.NoError(t, json.Unmarshal(result.Body.Bytes(), &response))
			require.Equal(t, method != http.MethodPost, response.Active)
			require.True(t, response.Chosen)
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
	send("PUT", "/", next, 400)
	require.Equal(t, before, send("GET", "/", nil, 200))
}

func TestOwnerGroupActivation(t *testing.T) {
	ctx := t.Context()
	providers := groups.Providers{Fanart: true}
	db, err := store.Open(ctx, filepath.Join(t.TempDir(), "groups.db"), store.WithGroupActivation(providers))
	require.NoError(t, err)
	defer func() { require.NoError(t, db.Close()) }()
	_, err = db.CreateOwner(ctx, "owner", "owner", "test-hash")
	require.NoError(t, err)
	digest := sha256.Sum256([]byte("group-owner-key"))
	require.NoError(t, db.RotateAPIKey(ctx, "owner", hex.EncodeToString(digest[:])))
	var wakes []string
	registry := connections.New(db, nil, zerolog.Nop(), connections.WithArrAdded(func(id string) { wakes = append(wakes, id) }))
	router, err := NewRouter(auth.New(db, false), registry, WithGroups(db, providers))
	require.NoError(t, err)
	send := func(method, path string, body any, status int) *httptest.ResponseRecorder {
		t.Helper()
		data, err := json.Marshal(body)
		require.NoError(t, err)
		req := httptest.NewRequestWithContext(ctx, method, path, bytes.NewReader(data))
		req.Header.Set("X-API-Key", "group-owner-key")
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		require.Equal(t, status, w.Code, w.Body.String())
		return w
	}
	read := func(sources string) store.GroupView {
		t.Helper()
		w := send("GET", "/api/groups", nil, 200)
		require.Equal(t, sources, w.Header().Get("Curatebrr-Sources"))
		var current store.GroupView
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &current))
		for _, path := range []string{"/auth/status", "/api/auth/me"} {
			status := send("GET", path, nil, 200)
			require.Equal(t, sources, status.Header().Get("Curatebrr-Sources"))
			var startup struct{ Groups store.GroupView }
			require.NoError(t, json.Unmarshal(status.Body.Bytes(), &startup))
			require.Equal(t, current, startup.Groups)
		}
		return current
	}
	initial := read("selected")
	require.True(t, initial.SetupPending)
	require.NotEmpty(t, initial.Version)
	choice := groups.Defaults(groups.Requests)
	choice.Sources[groups.Fanart] = true
	update := groupUpdate{Settings: choice, Version: initial.Version}
	w := send("PUT", "/api/groups", update, 200)
	require.Equal(t, "selected,fanart", w.Header().Get("Curatebrr-Sources"))
	current := read("selected,fanart")
	require.False(t, current.SetupPending)
	require.NotEqual(t, initial.Version, current.Version)
	var saved store.GroupView
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &saved))
	require.Equal(t, current, saved)
	send("PUT", "/api/groups", update, 409)
	send("PUT", "/api/groups", groupUpdate{Version: current.Version}, 400)

	payload := map[string]any{"kind": "radarr", "name": "Movies", "url": "https://movies.invalid", "credential": "test", "groupVersion": current.Version, "uses": groups.Uses{Playback: true}}
	send("POST", "/api/connections", payload, 400)
	payload["uses"] = groups.Uses{Requests: true}
	var arr store.Connection
	require.NoError(t, json.Unmarshal(send("POST", "/api/connections", payload, 201).Body.Bytes(), &arr))
	require.Equal(t, []string{arr.ID}, wakes)
	send("POST", "/api/connections", payload, 409)
	send("PUT", "/api/connections/"+arr.ID, payload, 409)
	send("PUT", "/api/groups", groupUpdate{Settings: choice, Version: current.Version}, 409)
	first := read("selected,fanart")
	require.Equal(t, map[string]string{arr.ID: "radarr"}, first.Kinds)
	require.True(t, first.Resolved.Allows(groups.Requests, arr.ID))
	delete(payload, "credential")
	payload["groupVersion"] = first.Version
	payload["uses"] = groups.Uses{Requests: true, Paused: true}
	send("PUT", "/api/connections/"+arr.ID, payload, 200)
	paused := read("selected,fanart")
	require.False(t, paused.Resolved.Allows(groups.Requests, arr.ID))
	delete(payload, "uses")
	delete(payload, "groupVersion")
	send("PUT", "/api/connections/"+arr.ID, payload, 200)
	require.Equal(t, paused.Settings, read("selected,fanart").Settings)
	send("POST", "/api/connections", payload, 201)
	require.Equal(t, []string{arr.ID}, wakes)
}
