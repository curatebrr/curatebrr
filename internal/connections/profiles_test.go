// SPDX-License-Identifier: GPL-2.0-or-later

package connections_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/connections"
	"github.com/curatebrr/curatebrr/internal/store"
	"github.com/curatebrr/curatebrr/internal/store/storetest"
)

func registryRequest(t *testing.T, router http.Handler, method, target string, input any) *httptest.ResponseRecorder {
	t.Helper()
	body, err := json.Marshal(input)
	require.NoError(t, err)
	r := httptest.NewRequestWithContext(t.Context(), method, target, bytes.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, r)
	return w
}

func TestSiloProfileDiscoveryAndSavedSelection(t *testing.T) {
	db, err := storetest.Open(t.Context(), filepath.Join(t.TempDir(), "profiles.db"))
	require.NoError(t, err)
	defer func() { require.NoError(t, db.Close()) }()
	var requests []string
	var testedProfile string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests = append(requests, r.URL.Path)
		assert.Equal(t, "Bearer profile-key", r.Header.Get("Authorization"))
		assert.Equal(t, http.MethodGet, r.Method)
		switch r.URL.Path {
		case "/api/v2/profiles":
			assert.NotContains(t, r.Header, "X-Profile-Id")
			_, _ = w.Write([]byte(`{"items":[{"id":"p-owner","name":"Laura","is_primary":true},{"id":"p-second","name":"Alex","is_primary":false}],"avatar_upload_enabled":false}`))
		case "/api/v2/libraries":
			assert.NotContains(t, r.Header, "X-Profile-Id")
			_, _ = w.Write([]byte(`{"items":[]}`))
		case "/api/v2/system/info":
			testedProfile = r.Header.Get("X-Profile-Id")
			_, _ = w.Write([]byte(`{"server_version":"aa8b53eb"}`))
		default:
			t.Errorf("unexpected upstream request %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer upstream.Close()
	router := connections.New(db, connections.HTTPRemote{SiloTimeout: time.Second}, zerolog.Nop()).Routes()
	input := map[string]any{"kind": "silo", "name": "Silo", "url": upstream.URL, "credential": "profile-key"}
	w := registryRequest(t, router, http.MethodPost, "/profiles", input)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.JSONEq(t, `[{"id":"p-owner","name":"Laura"},{"id":"p-second","name":"Alex"}]`, w.Body.String())
	require.Equal(t, []string{"/api/v2/profiles"}, requests, "discovery must not need library access or a selected profile")
	input["profileId"] = "p-owner"
	w = registryRequest(t, router, http.MethodPost, "/", input)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	var saved store.Connection
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &saved))
	require.Equal(t, "p-owner", saved.ProfileID)
	delete(input, "credential")
	w = registryRequest(t, router, http.MethodPost, "/"+saved.ID+"/profiles", input)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.NotContains(t, w.Body.String(), "profile-key")
	input["profileId"] = "p-second"
	w = registryRequest(t, router, http.MethodPut, "/"+saved.ID, input)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	w = registryRequest(t, router, http.MethodPost, "/"+saved.ID+"/test", struct{}{})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.Equal(t, "p-second", testedProfile, "the connection test validates the picked profile")
	stored, err := db.Connection(t.Context(), saved.ID)
	require.NoError(t, err)
	require.Equal(t, "p-second", stored.ProfileID)
	before := len(requests)
	input["url"] = "http://another.invalid"
	w = registryRequest(t, router, http.MethodPost, "/"+saved.ID+"/profiles", input)
	require.Equal(t, http.StatusBadRequest, w.Code)
	require.Len(t, requests, before, "saved credentials cannot be forwarded to a new origin")
}

func TestArrWebhookSetupMetadataReflectsStoredCredentials(t *testing.T) {
	db, err := storetest.Open(t.Context(), filepath.Join(t.TempDir(), "webhooks.db"))
	require.NoError(t, err)
	defer func() { require.NoError(t, db.Close()) }()
	router := connections.New(db, nil, zerolog.Nop(), connections.WithPublicURL("https://curatebrr.example/")).Routes()
	check := func(w *httptest.ResponseRecorder, set bool) string {
		t.Helper()
		var c store.Connection
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &c))
		require.Equal(t, "https://curatebrr.example/webhooks/arr/"+c.ID, c.WebhookURL)
		require.Equal(t, set, c.WebhookCredentialsSet)
		for _, secret := range []string{"arr-secret", "inbound-user", "inbound-password", "argon2"} {
			require.NotContains(t, w.Body.String(), secret)
		}
		return c.ID
	}
	// Every arr kind gets a webhook URL. The credential edits below run shared code.
	var id string
	for _, kind := range []string{"lidarr", "sonarr", "radarr"} {
		input := map[string]any{"kind": kind, "url": "http://arr.invalid", "name": kind, "credential": "arr-secret", "webhookUsername": "inbound-user", "webhookPassword": "inbound-password"}
		w := registryRequest(t, router, http.MethodPost, "/", input)
		require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
		id = check(w, true)
	}
	input := map[string]any{"kind": "radarr", "url": "http://arr.invalid", "name": "radarr"}
	w := registryRequest(t, router, http.MethodPut, "/"+id, input)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	check(w, true)
	w = registryRequest(t, router, http.MethodGet, "/"+id, nil)
	check(w, true)
	list := registryRequest(t, router, http.MethodGet, "/", nil)
	require.Contains(t, list.Body.String(), `"webhookCredentialsSet":true`)
	input["webhookUsername"], input["webhookPassword"] = "", ""
	w = registryRequest(t, router, http.MethodPut, "/"+id, input)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	check(w, false)
	w = registryRequest(t, router, http.MethodGet, "/"+id, nil)
	check(w, false)
	unset := connections.New(db, nil, zerolog.Nop()).Routes()
	w = registryRequest(t, unset, http.MethodGet, "/"+id, nil)
	require.Contains(t, w.Body.String(), `"webhookURL":""`)
}
