// SPDX-License-Identifier: GPL-2.0-or-later

package connections_test

import (
	"bytes"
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
	"github.com/curatebrr/curatebrr/internal/health"
	"github.com/curatebrr/curatebrr/internal/store"
	"github.com/curatebrr/curatebrr/internal/store/storetest"
)

func TestEmbyRestrictedConnection(t *testing.T) {
	const (
		profile    = "d215ace25ac840f8992c672d9d006667"
		serverID   = "5fcc88467b1f4d06aeff9076464753c1"
		folderGUID = "0ee822db4cb74ed5a1a7637204cd358a"
		user       = "/one/emby/Users/" + profile
		info       = "/one/emby/System/Info"
		metadata   = `{"uses":{"playback":true},"kind":"emby","name":"Lab","url":"https://server.invalid/one/emby"}`
	)
	server, folder, item := serverID, folderGUID, "3"
	create := `{"credential":"` + profile + `:test-secret",` + metadata[1:]
	ctx := t.Context()
	db, err := storetest.Open(ctx, filepath.Join(t.TempDir(), "connections.db"))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	var log bytes.Buffer
	var calls []string
	var onProfile func()
	status := http.StatusOK
	token := "test-secret"
	unrestricted := false
	transport := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		calls = append(calls, r.Method+" "+r.URL.RequestURI())
		if r.Header.Get("X-Emby-Token") != token || r.URL.Host != "server.invalid" {
			return nil, errors.New("unexpected credential or destination")
		}
		code := http.StatusOK
		var body string
		switch r.URL.Path {
		case info:
			body = `{"Id":"` + server + `","Version":"4.10.3.0"}`
		case user:
			if onProfile != nil {
				onProfile()
			}
			code = status
			if status == 0 {
				return nil, errors.New("private-upstream-body")
			}
			body = `{"Id":"` + profile + `","ServerId":"` + server + `","Policy":{"IsAdministrator":false,"EnableAllFolders":false,"EnabledFolders":["` + folder + `"]}}`
			if unrestricted {
				body = strings.Replace(body, "false", "true", 1)
			}
			if code != http.StatusOK {
				body = "private-upstream-body"
			}
		case user + "/Views":
			body = `{"Items":[{"Id":"` + item + `","Guid":"` + folder + `","Name":"Lab","Type":"CollectionFolder","ServerId":"` + server + `","CollectionType":"homevideos"},{"Id":"4","Guid":"ae245dfcdc1448b9888e21d48dc14f52","Name":"Hidden","Type":"CollectionFolder","ServerId":"` + server + `"}]}`
		default:
			return nil, errors.New("unexpected Emby endpoint")
		}
		return &http.Response{StatusCode: code, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	logger := zerolog.New(&log)
	gate := health.New(db, filepath.Join(t.TempDir(), "missing-anchor"), logger, transport)
	remote := connections.HTTPRemote{Transport: transport, EmbyTimeout: time.Second}
	router := connections.New(db, remote, logger, connections.WithHealth(gate), connections.WithServerSaved(func() { t.Fatal("Emby woke compare and playback") })).Routes()
	send := func(method, target, body string, want int) string {
		t.Helper()
		req := httptest.NewRequestWithContext(ctx, method, target, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		result := w.Body.String()
		require.Equal(t, want, w.Code, result)
		for _, secret := range []string{profile, folder, "test-secret", "replacement-secret", "private-upstream-body", "Hidden"} {
			require.NotContains(t, result, secret)
			require.NotContains(t, log.String(), secret)
		}
		return result
	}
	send("POST", "/libraries", metadata, 400)
	send("POST", "/", strings.Replace(create, profile+":", "", 1), 400)
	send("POST", "/", strings.Replace(create, `"name"`, `"profileId":"123","name"`, 1), 400)
	require.Empty(t, calls)
	var offered []store.Library
	require.NoError(t, json.Unmarshal([]byte(send("POST", "/libraries", create, 200)), &offered))
	require.Len(t, offered, 1)
	choice := offered[0].ID
	require.NotEmpty(t, choice)
	require.Equal(t, []string{"GET " + info, "GET " + user, "GET " + user + "/Views"}, calls)
	send("POST", "/", `{"selectedLibraries":["4"],`+create[1:], 400)
	selection := `{"selectedLibraries":["` + choice + `"],`
	draft := selection + metadata[1:]
	create = selection + create[1:]
	server = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	send("POST", "/", create, 400)
	server = serverID
	folder = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	send("POST", "/", create, 400)
	folder = folderGUID
	item = "5"
	send("POST", "/", create, 400)
	item = "3"
	unrestricted = true
	require.Contains(t, send("POST", "/", create, 502), "emby_access_denied")
	unrestricted = false
	calls = nil
	var saved store.Connection
	require.NoError(t, json.Unmarshal([]byte(send("POST", "/", strings.Replace(create, `"name"`, `"pathMapping":{"from":"/foo","to":"/bar"},"name"`, 1), 201)), &saved))
	require.Equal(t, []string{"GET " + info, "GET " + user, "GET " + user + "/Views", "GET " + info, "GET " + user}, calls)
	require.Equal(t, []string{choice}, saved.SelectedLibraries)
	require.Equal(t, store.PathMapping{From: "/foo", To: "/bar"}, saved.Mapping)
	require.Equal(t, []store.Library{{ID: choice, Name: "Lab", Type: "homevideos", Paths: []string{}}}, saved.Libraries)
	require.Empty(t, saved.ProfileID)
	require.NotNil(t, saved.Health)
	require.Equal(t, "4.10.3.0", saved.Health.Build)
	require.Empty(t, saved.Health.OutageID)
	require.False(t, saved.Health.RefreshCapable)
	require.False(t, saved.Health.ItemFiles)
	address := "/" + saved.ID
	send("GET", address, "", 200)
	send("GET", "/", "", 200)
	calls = nil
	for _, changed := range []string{
		strings.Replace(draft, "/one", "/two", 1),
		strings.Replace(draft, "server.invalid", "other.invalid", 1),
		strings.Replace(draft, `"emby"`, `"plex"`, 1),
		strings.Replace(draft, `"emby"`, `"jellyfin"`, 1),
	} {
		send("POST", address+"/libraries", changed, 400)
		send("PUT", address, changed, 400)
	}
	require.Empty(t, calls)
	stale := saved
	stale.URL += "/different"
	_, err = db.UpdateConnection(ctx, stale, nil)
	require.ErrorIs(t, err, store.ErrConnectionChanged)
	send("PUT", address, draft, 200)
	test := address + "/test"
	calls = nil
	require.JSONEq(t, `{"ok":true,"resolved":false}`, send("POST", test, `{"titleId":"13","path":"/private"}`, 200))
	require.Equal(t, []string{"GET " + info, "GET " + user}, calls)
	for _, code := range []int{401, 403, 200} {
		status = code
		unrestricted = code == 200
		require.Contains(t, send("POST", test, "{}", 502), "emby_access_denied")
		state, err := db.ServerHealth(ctx, saved.ID)
		require.NoError(t, err)
		require.Equal(t, "Emby denied access", state.LastError)
		require.Zero(t, state.Failures)
	}
	unrestricted = false
	beforeRotation, err := db.Connection(ctx, saved.ID)
	require.NoError(t, err)
	token = "replacement-secret"
	send("PUT", address, strings.Replace(create, "test-secret", token, 1), 200)
	_, err = db.UpdateConnection(ctx, beforeRotation, nil)
	require.ErrorIs(t, err, store.ErrConnectionChanged)
	calls = nil
	require.NoError(t, gate.Check(ctx))
	require.Empty(t, calls)
	for _, code := range []int{503, 0, 503} {
		status = code
		send("POST", test, "{}", 502)
	}
	state, err := db.ServerHealth(ctx, saved.ID)
	require.NoError(t, err)
	require.True(t, state.Unhealthy)
	require.Equal(t, "Emby check failed", state.LastError)
	status = 200
	calls = nil
	require.NoError(t, gate.Check(ctx))
	state, err = db.ServerHealth(ctx, saved.ID)
	require.NoError(t, err)
	require.False(t, state.Unhealthy)
	require.Empty(t, state.LastError)
	require.Equal(t, []string{"GET " + info, "GET " + user}, calls)
	onProfile = func() {
		current, err := db.Connection(ctx, saved.ID)
		require.NoError(t, err)
		_, err = db.UpdateConnection(ctx, current, new(profile+":test-secret"))
		require.NoError(t, err)
	}
	send("POST", test, "{}", 409)
}
