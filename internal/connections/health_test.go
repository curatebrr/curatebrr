// SPDX-License-Identifier: GPL-2.0-or-later

package connections_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/connections"
	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/health"
	"github.com/curatebrr/curatebrr/internal/store"
	"github.com/curatebrr/curatebrr/internal/store/storetest"
)

func TestConnectTestAndStartupPersistReadOnlySiloProbes(t *testing.T) {
	db, err := storetest.Open(t.Context(), filepath.Join(t.TempDir(), "health.db"))
	require.NoError(t, err)
	defer func() { require.NoError(t, db.Close()) }()
	build := "at-connect"
	var requests []string
	transport := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		requests = append(requests, r.Method+" "+r.URL.Path)
		body := `{"items":[{"id":"tv","name":"TV","paths":["/TV"]}]}`
		switch r.URL.Path {
		case "/api/v2/system/info":
			body = `{"server_version":"` + build + `"}`
		case "/api/v2/libraries":
		default:
			t.Errorf("unexpected probe request: %s %s", r.Method, r.URL.Path)
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	gate := health.New(db, "/anchor", zerolog.Nop(), transport, health.WithStat(func(string) (os.FileInfo, error) { return nil, nil }))
	remote := connections.HTTPRemote{Transport: transport, SiloTimeout: time.Second, Log: zerolog.Nop()}
	router := connections.New(db, remote, zerolog.Nop(), connections.WithHealth(gate)).Routes()
	request := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", strings.NewReader(`{"uses":{"playback":true},"kind":"silo","name":"Silo","url":"http://silo.invalid","credential":"token","pathMapping":{},"selectedLibraries":["tv"]}`))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	require.Equal(t, 201, response.Code, response.Body.String())
	var c store.Connection
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &c))
	require.NotNil(t, c.Health)
	require.Equal(t, "at-connect", c.Health.Build)
	require.Equal(t, "unproven", c.Health.RefreshStatus)
	require.Equal(t, "unproven", c.Health.ItemFilesStatus)
	build = "at-test"
	request = httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/"+c.ID+"/test", strings.NewReader(`{}`))
	request.Header.Set("Content-Type", "application/json")
	response = httptest.NewRecorder()
	router.ServeHTTP(response, request)
	require.Equal(t, 200, response.Code, response.Body.String())
	h, err := db.ServerHealth(t.Context(), c.ID)
	require.NoError(t, err)
	require.Equal(t, "at-test", h.Build)
	build = "at-startup"
	gate = health.New(db, "/anchor", zerolog.Nop(), transport, health.WithStat(func(string) (os.FileInfo, error) { return nil, nil }))
	require.NoError(t, gate.Check(t.Context()))
	h, err = db.ServerHealth(t.Context(), c.ID)
	require.NoError(t, err)
	require.Equal(t, "at-startup", h.Build)
	require.False(t, h.Unhealthy)
	for _, observed := range requests {
		require.True(t, strings.HasPrefix(observed, "GET "), observed)
	}
}

func TestSavedSiloTestClearsVanishedProbeSampleAndSucceeds(t *testing.T) {
	db, err := storetest.Open(t.Context(), filepath.Join(t.TempDir(), "health.db"))
	require.NoError(t, err)
	defer func() { require.NoError(t, db.Close()) }()
	c, err := db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Playback: true}, Kind: "silo", URL: "http://silo.invalid", ProfileID: "p-owner"}, "token")
	require.NoError(t, err)
	require.NoError(t, db.SaveServerHealth(t.Context(), c, store.ServerHealth{
		ConnectionID: c.ID, Revision: c.Revision, ProbeTitleID: "movie-tmdb-530915", ItemFiles: true, ItemFilesStatus: "proven",
	}))
	var requests []string
	transport := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		requests = append(requests, r.Method+" "+r.URL.Path)
		status, body := http.StatusOK, `{"items":[]}`
		switch r.URL.Path {
		case "/api/v2/libraries":
		case "/api/v2/system/info":
			require.Equal(t, "p-owner", r.Header.Get("X-Profile-Id"))
			body = `{"server_version":"1353"}`
		case "/api/v2/catalog/items/movie-tmdb-530915":
			status, body = http.StatusNotFound, `{"error":"Not found"}`
		default:
			t.Errorf("unexpected probe request: %s %s", r.Method, r.URL.Path)
		}
		return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	gate := health.New(db, "/anchor", zerolog.Nop(), transport, health.WithStat(func(string) (os.FileInfo, error) { return nil, nil }))
	remote := connections.HTTPRemote{Transport: transport, SiloTimeout: time.Second, Log: zerolog.Nop()}
	router := connections.New(db, remote, zerolog.Nop(), connections.WithHealth(gate)).Routes()
	request := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/"+c.ID+"/test", strings.NewReader(`{}`))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.JSONEq(t, `{"ok":true,"resolved":false}`, response.Body.String())
	h, err := db.ServerHealth(t.Context(), c.ID)
	require.NoError(t, err)
	require.Empty(t, h.ProbeTitleID)
	require.False(t, h.ItemFiles)
	require.Equal(t, "unproven", h.ItemFilesStatus)
	require.Equal(t, "1353", h.Build)
	require.False(t, h.Unhealthy)
	require.Equal(t, []string{"GET /api/v2/system/info", "GET /api/v2/catalog/items/movie-tmdb-530915"}, requests)
}

func TestSavedPlexTestUsesOneLibraryReadAndOneHealthObservation(t *testing.T) {
	db, err := storetest.Open(t.Context(), filepath.Join(t.TempDir(), "health.db"))
	require.NoError(t, err)
	defer func() { require.NoError(t, db.Close()) }()
	c, err := db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Playback: true}, Kind: "plex", URL: "http://plex.invalid"}, "token")
	require.NoError(t, err)
	require.NoError(t, db.SaveServerHealth(t.Context(), c, store.ServerHealth{ConnectionID: c.ID, Revision: c.Revision, Failures: 2}))
	var requests []string
	transport := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		requests = append(requests, r.Method+" "+r.URL.Path)
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"MediaContainer":{"Directory":[]}}`))}, nil
	})
	gate := health.New(db, "/anchor", zerolog.Nop(), transport, health.WithStat(func(string) (os.FileInfo, error) { return nil, nil }))
	remote := connections.HTTPRemote{Transport: transport, PlexTimeout: time.Second, Log: zerolog.Nop()}
	router := connections.New(db, remote, zerolog.Nop(), connections.WithHealth(gate)).Routes()
	request := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/"+c.ID+"/test", strings.NewReader(`{}`))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.Equal(t, []string{"GET /library/sections"}, requests, "the library read proves reachability without a second probe")
	response = httptest.NewRecorder()
	router.ServeHTTP(response, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/"+c.ID, nil))
	var saved store.Connection
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &saved))
	require.NotNil(t, saved.Health)
	require.Zero(t, saved.Health.Failures, "the successful test is recorded as health")
}
