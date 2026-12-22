// SPDX-License-Identifier: GPL-2.0-or-later

package connections_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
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

func TestJellyfinRestrictedConnection(t *testing.T) {
	ctx := t.Context()
	db, err := storetest.Open(ctx, filepath.Join(t.TempDir(), "jellyfin.db"))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	var log bytes.Buffer
	var calls []string
	status := http.StatusOK
	token := "test-secret"
	transport := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		calls = append(calls, r.Method+" "+r.URL.RequestURI())
		body := `{"Id":"id","ProductName":"Jellyfin Server","Version":"12.4.0"}`
		if r.URL.Path == "/one/UserViews" {
			body = `{"Items":[{"Id":"lab","Name":"Lab","Type":"CollectionFolder","ServerId":"id","Path":"/config/root/default/Lab"}]}`
		}
		code := status
		if r.Header.Get("Authorization") != `MediaBrowser Token="`+token+`"` {
			code = 401
		}
		if code != 200 {
			body = "private-upstream-body"
		}
		return &http.Response{StatusCode: code, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	logger := zerolog.New(&log)
	gate := health.New(db, filepath.Join(t.TempDir(), "missing-anchor"), logger, transport)
	remote := connections.HTTPRemote{Transport: transport, JellyfinTimeout: time.Second}
	router := connections.New(db, remote, logger, connections.WithHealth(gate), connections.WithServerSaved(func() { t.Fatal("Jellyfin woke compare and playback") })).Routes()
	send := func(method, target, body string, want int) string {
		t.Helper()
		req := httptest.NewRequestWithContext(ctx, method, target, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		result := w.Body.String()
		require.Equal(t, want, w.Code, result)
		for _, secret := range []string{"test-secret", "replacement-secret", "private-upstream-body"} {
			require.NotContains(t, result, secret)
			require.NotContains(t, log.String(), secret)
		}
		return result
	}
	const draft = `{"uses":{"playback":true},"kind":"jellyfin","name":"Lab","url":"https://server.invalid/one","selectedLibraries":["lab"]}`
	const create = `{"uses":{"playback":true},"kind":"jellyfin","name":"Lab","url":"https://server.invalid/one","selectedLibraries":["lab"],"credential":"test-secret"}`
	send("POST", "/libraries", create, 200)
	send("POST", "/", strings.Replace(create, `["lab"]`, `["hidden"]`, 1), 400)
	var saved store.Connection
	require.NoError(t, json.Unmarshal([]byte(send("POST", "/", strings.Replace(create, `"name"`, `"pathMapping":{"from":"/foo","to":"/bar"},"name"`, 1), 201)), &saved))
	require.Equal(t, []string{"lab"}, saved.SelectedLibraries)
	require.Equal(t, store.PathMapping{From: "/foo", To: "/bar"}, saved.Mapping)
	require.Equal(t, []store.Library{{ID: "lab", Name: "Lab", Paths: []string{}}}, saved.Libraries)
	require.NotNil(t, saved.Health)
	require.Equal(t, "12.4.0", saved.Health.Build)
	require.Empty(t, saved.Health.OutageID, "a missing storage anchor cannot take Jellyfin down")
	require.False(t, saved.Health.RefreshCapable)
	require.False(t, saved.Health.ItemFiles)
	address := "/" + saved.ID
	send("GET", address, "", 200)
	send("GET", "/", "", 200)
	calls = nil
	for _, changed := range []string{strings.Replace(draft, "/one", "/two", 1), strings.Replace(draft, "server.invalid", "other.invalid", 1), strings.Replace(draft, "jellyfin", "plex", 1)} {
		send("POST", address+"/libraries", changed, 400)
		send("PUT", address, changed, 400)
	}
	require.Empty(t, calls)
	stale := saved
	stale.URL += "/different"
	_, err = db.UpdateConnection(ctx, stale, nil)
	require.ErrorIs(t, err, store.ErrConnectionChanged)
	send("PUT", address, draft, 200)
	for _, code := range []int{401, 403} {
		status = code
		require.Contains(t, send("POST", address+"/test", "{}", 502), "jellyfin_access_denied")
		state, err := db.ServerHealth(ctx, saved.ID)
		require.NoError(t, err)
		require.NotEmpty(t, state.LastError)
		require.Zero(t, state.Failures)
	}
	status = 200
	beforeRotation, err := db.Connection(ctx, saved.ID)
	require.NoError(t, err)
	token = "replacement-secret"
	send("PUT", address, strings.Replace(create, "test-secret", token, 1), 200)
	_, err = db.UpdateConnection(ctx, beforeRotation, nil)
	require.ErrorIs(t, err, store.ErrConnectionChanged)
	calls = nil
	require.NoError(t, gate.Check(ctx))
	require.Empty(t, calls, "like Plex, healthy idle servers make no upstream reads")
	status = 503
	for range 3 {
		send("POST", address+"/test", "{}", 502)
	}
	state, err := db.ServerHealth(ctx, saved.ID)
	require.NoError(t, err)
	require.True(t, state.Unhealthy)
	status = 200
	require.NoError(t, gate.Check(ctx))
	state, err = db.ServerHealth(ctx, saved.ID)
	require.NoError(t, err)
	require.False(t, state.Unhealthy)
	require.Empty(t, state.LastError)
	require.Equal(t, []string{"GET /one/System/Info", "GET /one/System/Info", "GET /one/System/Info", "GET /one/System/Info"}, calls)
}

func TestJellyfinTestRejectsReplacedCredentialWithUnchangedHealth(t *testing.T) {
	ctx := t.Context()
	db, err := storetest.Open(ctx, filepath.Join(t.TempDir(), "connections.db"))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	c, err := db.CreateConnection(ctx, store.Connection{Uses: &groups.Uses{Playback: true}, Kind: "jellyfin", URL: "http://example.invalid"}, "original")
	require.NoError(t, err)
	rotate := false
	transport := roundTripFunc(func(*http.Request) (*http.Response, error) {
		if rotate {
			updated, err := db.UpdateConnection(ctx, c, new("replacement"))
			require.NoError(t, err)
			require.NotEqual(t, c.Revision, updated.Revision)
			require.NotEqual(t, c.CredentialRevision, updated.CredentialRevision)
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"Id":"id","ProductName":"Jellyfin Server","Version":"12.4.0"}`))}, nil
	})
	gate := health.New(db, "", zerolog.Nop(), transport)
	router := connections.New(db, nil, zerolog.Nop(), connections.WithHealth(gate)).Routes()
	for _, want := range []int{200, 409} {
		r := httptest.NewRequestWithContext(ctx, http.MethodPost, "/"+c.ID+"/test", strings.NewReader("{}"))
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		require.Equal(t, want, w.Code, w.Body.String())
		rotate = true
	}
}

type failedJellyfinTest struct{ connections.Remote }

func (failedJellyfinTest) Test(context.Context, store.Connection, string, connections.Probe) (bool, error) {
	return false, errors.New("private upstream details")
}

func TestJellyfinTestKeepsUntypedErrorsPrivate(t *testing.T) {
	ctx := t.Context()
	db, err := storetest.Open(ctx, filepath.Join(t.TempDir(), "connections.db"))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	c, err := db.CreateConnection(ctx, store.Connection{Uses: &groups.Uses{Playback: true}, Kind: "jellyfin", URL: "http://example.invalid"}, "original")
	require.NoError(t, err)
	var log bytes.Buffer
	router := connections.New(db, failedJellyfinTest{}, zerolog.New(&log)).Routes()
	r := httptest.NewRequestWithContext(ctx, http.MethodPost, "/"+c.ID+"/test", strings.NewReader("{}"))
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, r)
	require.Equal(t, http.StatusBadGateway, w.Code)
	require.JSONEq(t, `{"error":"Connection test failed"}`, w.Body.String())
	require.NotContains(t, log.String(), "private upstream details")
}
