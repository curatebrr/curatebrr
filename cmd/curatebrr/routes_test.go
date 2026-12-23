// SPDX-License-Identifier: GPL-2.0-or-later

package main

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/api"
	"github.com/curatebrr/curatebrr/internal/compare"
	"github.com/curatebrr/curatebrr/internal/config"
	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
	"github.com/curatebrr/curatebrr/internal/store/storetest"
)

func clearConfigEnv(t *testing.T) {
	t.Helper()
	for _, entry := range os.Environ() {
		if name, _, _ := strings.Cut(entry, "="); strings.HasPrefix(name, "CURATEBRR__") {
			t.Setenv(name, "")
			require.NoError(t, os.Unsetenv(name))
		}
	}
}

func TestRouteTableRequiresOwner(t *testing.T) {
	clearConfigEnv(t)
	cfg, err := config.Load(t.TempDir())
	require.NoError(t, err)
	schedule, err := compare.ParseSchedule(cfg.CompareTime, cfg.TimeZone)
	require.NoError(t, err)
	file := filepath.Join(t.TempDir(), "curatebrr.db")
	db, err := storetest.Open(t.Context(), file, store.WithLocation(schedule.Location))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	_, err = db.CreateConnection(t.Context(), store.Connection{Kind: "plex", URL: "http://plex.invalid", Uses: &groups.Uses{Playback: true}}, "fixture")
	require.NoError(t, err)
	app, err := newApp(db, cfg, schedule, zerolog.Nop())
	require.NoError(t, err)
	router := app.router
	require.NoError(t, api.CheckFeatureRoutes(router))
	cfg.BaseURL = "/apps/curatebrr/"
	mounted, err := newApp(db, cfg, schedule, zerolog.Nop())
	require.NoError(t, err)

	cookie, key, requester := nonOwnerCredentials(t, router, file)
	ownerID := storetest.AddOwner(t, file)
	record, _, err := db.BeginMovieRequest(t.Context(), store.MovieRequest{OwnerID: ownerID, ConnectionID: "radarr", TMDBID: 329865})
	require.NoError(t, err)
	checkDenied := func(method, route string) {
		t.Helper()
		target := strings.NewReplacer("{id}", record.ID, "{kind}", "plex").Replace(route)
		for _, mount := range []struct {
			prefix  string
			handler http.Handler
		}{{"", router}, {"/apps/curatebrr", mounted.router}} {
			credentials := [][2]string{{"Cookie", cookie}, {"X-API-Key", key}}
			if !strings.HasPrefix(route, "/api/household/") {
				credentials = append(credentials, [2]string{"Cookie", requester})
			}
			for _, credential := range credentials {
				header, value := credential[0], credential[1]
				ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
				req := httptest.NewRequestWithContext(ctx, method, mount.prefix+target+"?ownerId="+ownerID, nil)
				req.Header.Set(header, value)
				response := httptest.NewRecorder()
				mount.handler.ServeHTTP(response, req)
				cancel()
				require.Equal(t, http.StatusForbidden, response.Code, "%s %s with non-owner %s", method, req.URL.Path, header)
			}
		}
	}
	var public, bootstrap, webhooks, protected, household []string
	err = chi.Walk(router, func(method, route string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		if route == "/*" {
			require.Equal(t, http.MethodGet, method)
			return nil
		}
		// chi.Walk reports routes under the web UI's Mount("/") as /api/*/...;
		// request the path clients call.
		route = strings.ReplaceAll(route, "/*/", "/")
		response := httptest.NewRecorder()
		router.ServeHTTP(response, httptest.NewRequestWithContext(t.Context(), method, route, nil))
		prefixed := httptest.NewRecorder()
		mounted.router.ServeHTTP(prefixed, httptest.NewRequestWithContext(t.Context(), method, "/apps/curatebrr"+route, nil))
		require.Equal(t, response.Code, prefixed.Code, "%s %s under prefix", method, route)
		outside := httptest.NewRecorder()
		mounted.router.ServeHTTP(outside, httptest.NewRequestWithContext(t.Context(), method, route, nil))
		require.Equal(t, http.StatusNotFound, outside.Code, "%s %s outside prefix", method, route)
		switch {
		case strings.HasPrefix(route, "/api/"):
			require.Equal(t, http.StatusUnauthorized, response.Code, "%s %s", method, route)
			checkDenied(method, route)
			if strings.HasPrefix(route, "/api/household/") {
				household = append(household, method+" "+route)
			} else {
				protected = append(protected, method+" "+route)
			}
		case strings.HasPrefix(route, "/auth/profiles/"):
			require.Equal(t, http.StatusUnauthorized, response.Code, "%s %s", method, route)
			bootstrap = append(bootstrap, method+" "+route)
		case strings.HasPrefix(route, "/auth/"):
			bootstrap = append(bootstrap, method+" "+route)
		case strings.HasPrefix(route, "/webhooks/"):
			require.Equal(t, http.StatusUnauthorized, response.Code, "%s %s", method, route)
			webhooks = append(webhooks, method+" "+route)
		default:
			require.Equal(t, "/health", route, "unexpected public operational route")
			require.Equal(t, http.StatusOK, response.Code)
			public = append(public, method+" "+route)
		}
		return nil
	})
	require.NoError(t, err)
	require.ElementsMatch(t, []string{"GET /health"}, public)
	require.ElementsMatch(t, []string{"GET /auth/status", "POST /auth/setup", "POST /auth/sign-in", "POST /auth/sign-in/{kind}", "POST /auth/sign-in/{kind}/poll", "POST /auth/sign-in/cancel",
		"GET /auth/profile-providers", "GET /auth/profiles/", "POST /auth/profiles/cancel", "POST /auth/profiles/jellyfin/poll", "POST /auth/profiles/silo/poll", "DELETE /auth/profiles/{id}", "POST /auth/profiles/{kind}"}, bootstrap)
	require.ElementsMatch(t, []string{"POST /webhooks/arr/{id}"}, webhooks)
	require.ElementsMatch(t, []string{"GET /api/household/screens", "GET /api/household/search", "GET /api/household/title", "GET /api/household/discover", "GET /api/household/requests", "POST /api/household/requests", "POST /api/household/sign-out"}, household)
	require.Subset(t, protected, []string{"GET /api/events", "GET /api/streams", "GET /api/requests/{id}", "GET /api/requests/tags", "POST /api/auth/api-key", "DELETE /api/connections/{id}"})
	checkDenied(http.MethodGet, "/api/unknown")
	t.Logf("%d owner routes (401 anonymous, 403 non-owner session and key), %d webhook, public %v", len(protected), len(webhooks), public)
}

func nonOwnerCredentials(t *testing.T, router http.Handler, file string) (string, string, string) {
	t.Helper()
	setup := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/auth/setup", strings.NewReader(`{"username":"former","password":"test-only-password"}`))
	setup.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	router.ServeHTTP(response, setup)
	require.Equal(t, http.StatusCreated, response.Code)
	cookies := response.Result().Cookies()
	require.Len(t, cookies, 1)
	issue := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/auth/api-key", nil)
	issue.AddCookie(cookies[0])
	response = httptest.NewRecorder()
	router.ServeHTTP(response, issue)
	require.Equal(t, http.StatusOK, response.Code)
	var issued struct {
		Key string `json:"key"`
	}
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &issued))
	require.NotEmpty(t, issued.Key)

	invite := httptest.NewRequestWithContext(t.Context(), "POST", "/api/auth/requesters", strings.NewReader(requesterCredentials))
	invite.Header.Set("Content-Type", "application/json")
	invite.AddCookie(cookies[0])
	response = httptest.NewRecorder()
	router.ServeHTTP(response, invite)
	require.Equal(t, 201, response.Code)
	requester := testOwnerStreamSwitch(t, router)
	storetest.RemoveOwnerRole(t, file)
	return issue.Header.Get("Cookie"), issued.Key, requester
}

func TestHealthcheckRequiresHealthyJSONAtConfiguredPath(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		healthy    bool
	}{
		{"healthy", `{"status":"ok","version":"dev"}`, true},
		{"SPA fallback", `<html></html>`, false},
		{"unhealthy", `{"status":"starting"}`, false},
		{"malformed", `{"status":"ok"}<html>`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/apps/curatebrr/health" {
					http.NotFound(w, r)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(tc.body))
			}))
			defer server.Close()
			dir := t.TempDir()
			t.Setenv("CURATEBRR__HOST", "127.0.0.1")
			t.Setenv("CURATEBRR__PORT", strings.TrimPrefix(server.URL, "http://127.0.0.1:"))
			t.Setenv("CURATEBRR__BASE_URL", "/apps/curatebrr/")
			_, err := config.Load(dir)
			require.NoError(t, err)
			err = checkHealth(t.Context(), dir)
			if tc.healthy {
				require.NoError(t, err)
			} else {
				require.Error(t, err)
			}
		})
	}
}

const requesterCredentials = `{"username":"reader","password":"test-only-reader","enabled":true,"movies":true}`

func testOwnerStreamSwitch(t *testing.T, router http.Handler) string {
	t.Helper()
	server := httptest.NewServer(router)
	defer server.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	call := func(method, path, cookie, body string, status int) *http.Response {
		t.Helper()
		r, err := http.NewRequestWithContext(ctx, method, server.URL+path, strings.NewReader(body))
		require.NoError(t, err)
		r.Header.Set("Cookie", cookie)
		r.Header.Set("Content-Type", "application/json")
		res, err := server.Client().Do(r)
		require.NoError(t, err)
		require.Equal(t, status, res.StatusCode, path)
		return res
	}
	var requester string
	for _, action := range []string{"/api/auth/sign-out", "/auth/sign-in"} {
		login := call("POST", "/auth/sign-in", "", `{"username":"former","password":"test-only-password"}`, 200)
		token := login.Cookies()[0].String()
		require.NoError(t, login.Body.Close())
		stream := call("GET", "/api/events", token, "", 200)
		reader := bufio.NewReader(stream.Body)
		line, err := reader.ReadString('\n')
		require.NoError(t, err)
		require.Equal(t, "data: {}\n", line)
		_, err = reader.ReadString('\n')
		require.NoError(t, err)
		if action == "/auth/sign-in" {
			res := call("POST", action, token, `{"username":"reader","password":"test-only-reader"}`, 200)
			requester = res.Cookies()[0].String()
			require.NoError(t, res.Body.Close())
		} else {
			require.NoError(t, call("POST", action, token, "", 204).Body.Close())
		}
		_, err = reader.ReadByte()
		require.ErrorIs(t, err, io.EOF)
		require.NoError(t, stream.Body.Close())
	}
	return requester
}
