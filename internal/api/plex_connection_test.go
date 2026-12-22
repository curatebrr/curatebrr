// SPDX-License-Identifier: GPL-2.0-or-later

package api_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/api"
	"github.com/curatebrr/curatebrr/internal/auth"
	"github.com/curatebrr/curatebrr/internal/connections"
	"github.com/curatebrr/curatebrr/internal/store"
	"github.com/curatebrr/curatebrr/internal/store/storetest"
)

type plexTransport func(*http.Request) (*http.Response, error)

func (f plexTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestPlexPINConnectStoresOwnerTokenWithLibrarySelection(t *testing.T) {
	// Documented-shape fixtures only, not recorded plex.tv responses.
	state, clientID := "pending", ""
	calls := 0
	transport := plexTransport(func(r *http.Request) (*http.Response, error) {
		calls++
		require.Equal(t, "application/json", r.Header.Get("Accept"))
		require.NotContains(t, r.URL.String(), "documented-owner-secret")
		status, body := http.StatusOK, ""
		if r.URL.Host == "plex.tv" {
			require.Equal(t, "https", r.URL.Scheme)
			require.Empty(t, r.Header.Get("X-Plex-Token"))
			require.Equal(t, "curatebrr", r.Header.Get("X-Plex-Product"))
			fixture := "pin_" + state + ".documented.json"
			if r.URL.Path == "/api/v2/pins" {
				require.Equal(t, http.MethodPost, r.Method)
				require.Equal(t, "true", r.URL.Query().Get("strong"))
				clientID = r.Header.Get("X-Plex-Client-Identifier")
				require.NotEmpty(t, clientID)
				fixture = "pin_create.documented.json"
				status = http.StatusCreated
			} else {
				require.Equal(t, http.MethodGet, r.Method)
				require.Equal(t, "/api/v2/pins/564964751", r.URL.Path)
				require.Equal(t, clientID, r.Header.Get("X-Plex-Client-Identifier"))
				require.Equal(t, "documented-code", r.URL.Query().Get("code"))
				if state == "expired" {
					status = http.StatusNotFound
				}
			}
			data, err := os.ReadFile(filepath.Join("..", "plex", "testdata", fixture))
			require.NoError(t, err)
			body = string(data)
		} else {
			require.Equal(t, "plex.invalid:32400", r.URL.Host, "token goes only to the explicitly supplied media server")
			require.Equal(t, http.MethodGet, r.Method)
			require.Equal(t, "/library/sections", r.URL.Path, "connecting must never refresh")
			require.Equal(t, "documented-owner-secret", r.Header.Get("X-Plex-Token"))
			body = `{"MediaContainer":{"Directory":[{"key":"1","title":"Movies","Location":[{"path":"/media/Movies"}]},{"key":"3","title":"Music","Location":[{"path":"/media/Music"}]}]}}`
		}
		return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	dbPath := filepath.Join(t.TempDir(), "plex.db")
	db, err := storetest.Open(t.Context(), dbPath)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	_, err = db.CreateOwner(t.Context(), "owner", "soren", "unchanged-password")
	require.NoError(t, err)
	key := sha256.Sum256([]byte("plex-connect-test-key"))
	require.NoError(t, db.RotateAPIKey(t.Context(), "owner", hex.EncodeToString(key[:])))
	var logs logBuffer
	remote := connections.HTTPRemote{PlexTimeout: time.Second, Transport: transport}
	router, err := api.NewRouter(auth.New(db, false), connections.New(db, remote, zerolog.New(&logs)))
	require.NoError(t, err)
	request := func(method, target string, value any, authenticated bool) *httptest.ResponseRecorder {
		data, e := json.Marshal(value)
		require.NoError(t, e)
		r := httptest.NewRequestWithContext(t.Context(), method, target, bytes.NewReader(data))
		r.Header.Set("Content-Type", "application/json")
		if authenticated {
			r.Header.Set("X-API-Key", "plex-connect-test-key")
		}
		response := httptest.NewRecorder()
		router.ServeHTTP(response, r)
		require.NotContains(t, response.Body.String(), "documented-owner-secret")
		return response
	}
	response := request(http.MethodPost, "/api/connections/plex/pins", map[string]any{}, false)
	require.Equal(t, http.StatusUnauthorized, response.Code)
	require.Zero(t, calls)
	response = request(http.MethodPost, "/api/connections/plex/pins", map[string]any{}, true)
	require.Equal(t, http.StatusCreated, response.Code, response.Body.String())
	var pin struct {
		ID       int64  `json:"id"`
		Code     string `json:"code"`
		ClientID string `json:"clientId"`
		AuthURL  string `json:"authUrl"`
	}
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &pin))
	require.Equal(t, int64(564964751), pin.ID)
	require.Equal(t, clientID, pin.ClientID)
	authorize, err := url.Parse(pin.AuthURL)
	require.NoError(t, err)
	require.Equal(t, "app.plex.tv", authorize.Host)
	fragment, err := url.ParseQuery(strings.TrimPrefix(authorize.Fragment, "?"))
	require.NoError(t, err)
	require.Equal(t, pin.Code, fragment.Get("code"))
	require.Equal(t, clientID, fragment.Get("clientID"))
	input := map[string]any{"kind": "plex", "url": "http://plex.invalid:32400", "selectedLibraries": []string{"3"}, "plexPin": map[string]any{"id": pin.ID, "code": pin.Code, "clientId": pin.ClientID}}
	response = request(http.MethodPost, "/api/connections/libraries", input, true)
	require.Equal(t, http.StatusAccepted, response.Code, response.Body.String())
	require.JSONEq(t, `{"pending":true}`, response.Body.String())
	all, err := db.Connections(t.Context())
	require.NoError(t, err)
	require.Empty(t, all, "a pending PIN is not a connection")
	state = "claimed"
	response = request(http.MethodPost, "/api/connections/libraries", input, true)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	var libraries []store.Library
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &libraries))
	require.Len(t, libraries, 2)
	response = request(http.MethodPost, "/api/connections", input, true)
	require.Equal(t, http.StatusCreated, response.Code, response.Body.String())
	var c store.Connection
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &c))
	require.Equal(t, []string{"3"}, c.SelectedLibraries)
	_, eligible := connections.EligiblePath(c, "/media/Movies/Film")
	require.False(t, eligible)
	_, eligible = connections.EligiblePath(c, "/media/Music/Artist/Album")
	require.True(t, eligible)
	delete(input, "plexPin")
	input["url"] = "http://changed.invalid:32400"
	before := calls
	response = request(http.MethodPut, "/api/connections/"+c.ID, input, true)
	require.Equal(t, http.StatusBadRequest, response.Code, response.Body.String())
	require.Equal(t, before, calls, "saved token must not reach a changed host")
	state = "expired"
	input["plexPin"] = map[string]any{"id": pin.ID, "code": pin.Code, "clientId": pin.ClientID}
	response = request(http.MethodPost, "/api/connections", input, true)
	require.Equal(t, http.StatusGone, response.Code, response.Body.String())
	require.NoError(t, db.Close())
	data, err := os.ReadFile(dbPath) // #nosec G304 -- Path belongs to this test fixture.
	require.NoError(t, err)
	require.NotContains(t, string(data), "documented-owner-secret")
	require.NotContains(t, logs.String(), "documented-owner-secret")
	db, err = storetest.Open(t.Context(), dbPath)
	require.NoError(t, err)
	secret, err := db.ConnectionCredential(t.Context(), c.ID)
	require.NoError(t, err)
	require.Equal(t, "documented-owner-secret", secret, "owner token survives restart")
}
