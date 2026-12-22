// SPDX-License-Identifier: GPL-2.0-or-later

package api_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/api"
	"github.com/curatebrr/curatebrr/internal/arr"
	"github.com/curatebrr/curatebrr/internal/auth"
	"github.com/curatebrr/curatebrr/internal/connections"
	"github.com/curatebrr/curatebrr/internal/store"
	"github.com/curatebrr/curatebrr/internal/store/storetest"
)

const testWebhookPassword = "test-webhook-password" // #nosec G101 -- Deliberately fake test credential.

func webhookCredentialsRouter(t *testing.T) http.Handler {
	t.Helper()
	db, err := storetest.Open(t.Context(), filepath.Join(t.TempDir(), "connections.db"))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	_, err = db.CreateOwner(t.Context(), "owner", "owner", "unused")
	require.NoError(t, err)
	hash := sha256.Sum256([]byte("webhook-credentials-api-key"))
	require.NoError(t, db.RotateAPIKey(t.Context(), "owner", hex.EncodeToString(hash[:])))
	webhooks := arr.New(db, zerolog.Nop(), nil)
	router, err := api.NewRouter(auth.New(db, false), connections.New(db, nil, zerolog.Nop()),
		api.WithArrWebhooks(http.HandlerFunc(webhooks.Webhook)))
	require.NoError(t, err)
	return router
}

func webhookCredentialsRequest(t *testing.T, router http.Handler, method, target string, value any, username, password string) *httptest.ResponseRecorder {
	t.Helper()
	body, err := json.Marshal(value)
	require.NoError(t, err)
	r := httptest.NewRequestWithContext(t.Context(), method, target, bytes.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	if username == "api" {
		r.Header.Set("X-API-Key", "webhook-credentials-api-key")
	} else if username != "" || password != "" {
		r.SetBasicAuth(username, password)
	}
	w := httptest.NewRecorder()
	router.ServeHTTP(w, r)
	require.NotContains(t, w.Body.String(), testWebhookPassword)
	return w
}

// TestArrWebhookRequiresItsSavedBasicAuth is the one home for webhook
// credential denial; other webhook tests send only the saved pair.
func TestArrWebhookRequiresItsSavedBasicAuth(t *testing.T) {
	router := webhookCredentialsRouter(t)
	created := webhookCredentialsRequest(t, router, http.MethodPost, "/api/connections", map[string]any{"kind": "radarr", "url": "http://arr.invalid",
		"credential": "arr-key", "webhookUsername": "webhook-user", "webhookPassword": testWebhookPassword}, "api", "")
	require.Equal(t, http.StatusCreated, created.Code, created.Body.String())
	var connection store.Connection
	require.NoError(t, json.Unmarshal(created.Body.Bytes(), &connection))
	target := "/webhooks/arr/" + connection.ID
	for _, row := range []struct{ name, target, username, password string }{
		{"no credentials", target, "", ""},
		{"wrong username", target, "wrong", testWebhookPassword},
		{"wrong password", target, "webhook-user", "wrong"},
		{"owner API key", target, "owner", "webhook-credentials-api-key"},
		{"unknown connection", "/webhooks/arr/unknown", "webhook-user", testWebhookPassword},
	} {
		t.Run(row.name, func(t *testing.T) {
			w := webhookCredentialsRequest(t, router, http.MethodPost, row.target, map[string]any{"eventType": "Test"}, row.username, row.password)
			require.Equal(t, http.StatusUnauthorized, w.Code, w.Body.String())
		})
	}
	accepted := webhookCredentialsRequest(t, router, http.MethodPost, target, map[string]any{"eventType": "Test"}, "webhook-user", testWebhookPassword)
	require.Equal(t, http.StatusNoContent, accepted.Code, accepted.Body.String())
}

// Radarr, Sonarr and Lidarr share one webhook credential path, so radarr stands for all three.
func TestWebhookCredentialsRejectIncompletePair(t *testing.T) {
	router := webhookCredentialsRouter(t)
	for _, fields := range []map[string]any{
		{"webhookUsername": "", "webhookPassword": testWebhookPassword},
		{"webhookUsername": " \t\n\u00a0", "webhookPassword": testWebhookPassword},
		{"webhookPassword": testWebhookPassword},
		{"webhookUsername": "webhook-user"},
		{"webhookUsername": "webhook-user", "webhookPassword": ""},
	} {
		input := map[string]any{"kind": "radarr", "url": "http://arr.invalid", "credential": "arr-key"}
		for key, value := range fields {
			input[key] = value
		}
		w := webhookCredentialsRequest(t, router, http.MethodPost, "/api/connections", input, "api", "")
		require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	}
	list := webhookCredentialsRequest(t, router, http.MethodGet, "/api/connections", nil, "api", "")
	require.JSONEq(t, `[]`, list.Body.String(), "rejected creates leave no connection")
}

func TestWebhookCredentialsClearAndSetAgain(t *testing.T) {
	router := webhookCredentialsRouter(t)
	input := map[string]any{"kind": "radarr", "name": "radarr", "url": "http://arr.invalid", "credential": "arr-key",
		"webhookUsername": "webhook-user", "webhookPassword": testWebhookPassword}
	created := webhookCredentialsRequest(t, router, http.MethodPost, "/api/connections", input, "api", "")
	require.Equal(t, http.StatusCreated, created.Code, created.Body.String())
	var connection store.Connection
	require.NoError(t, json.Unmarshal(created.Body.Bytes(), &connection))
	target := "/api/connections/" + connection.ID
	webhook := func(user, password string, expected int) {
		t.Helper()
		w := webhookCredentialsRequest(t, router, http.MethodPost, "/webhooks/arr/"+connection.ID,
			map[string]any{"eventType": "Test"}, user, password)
		require.Equal(t, expected, w.Code, w.Body.String())
	}
	webhook("webhook-user", testWebhookPassword, http.StatusNoContent)
	delete(input, "credential")
	delete(input, "webhookUsername")
	delete(input, "webhookPassword")
	updated := webhookCredentialsRequest(t, router, http.MethodPut, target, input, "api", "")
	require.Equal(t, http.StatusOK, updated.Code)
	webhook("webhook-user", testWebhookPassword, http.StatusNoContent)

	// Invalid edits must leave the working credentials intact.
	for _, fields := range []map[string]any{
		{"webhookUsername": "", "webhookPassword": testWebhookPassword},
		{"webhookUsername": " \t\n\u00a0", "webhookPassword": testWebhookPassword},
		{"webhookUsername": ""},
		{"webhookUsername": " \t\n\u00a0"},
		{"webhookPassword": ""},
	} {
		for key, value := range fields {
			input[key] = value
		}
		w := webhookCredentialsRequest(t, router, http.MethodPut, target, input, "api", "")
		require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
		webhook("webhook-user", testWebhookPassword, http.StatusNoContent)
		delete(input, "webhookUsername")
		delete(input, "webhookPassword")
	}

	// An empty or whitespace-only username paired with an empty password clears.
	input["webhookPassword"] = ""
	for _, username := range []string{" \t\n\u00a0", ""} {
		input["webhookUsername"] = username
		cleared := webhookCredentialsRequest(t, router, http.MethodPut, target, input, "api", "")
		require.Equal(t, http.StatusOK, cleared.Code, cleared.Body.String())
		webhook("webhook-user", testWebhookPassword, http.StatusUnauthorized)
	}
	delete(input, "webhookUsername")
	delete(input, "webhookPassword")
	updated = webhookCredentialsRequest(t, router, http.MethodPut, target, input, "api", "")
	require.Equal(t, http.StatusOK, updated.Code)
	webhook("webhook-user", testWebhookPassword, http.StatusUnauthorized)
	input["webhookUsername"], input["webhookPassword"] = "webhook-user", "replacement-test-webhook-password"
	restored := webhookCredentialsRequest(t, router, http.MethodPut, target, input, "api", "")
	require.Equal(t, http.StatusOK, restored.Code, restored.Body.String())
	webhook("webhook-user", testWebhookPassword, http.StatusUnauthorized)
	webhook("webhook-user", "replacement-test-webhook-password", http.StatusNoContent)
}

func TestWebhookCredentialsClearSurvivesInFlightEdit(t *testing.T) {
	for _, test := range []struct {
		name     string
		username *string
		status   int
	}{
		{name: "omitted fields", status: http.StatusOK},
		{name: "supplied username", username: new("webhook-user"), status: http.StatusConflict},
	} {
		t.Run(test.name, func(t *testing.T) {
			entered, release := make(chan struct{}), make(chan struct{})
			unblock := sync.OnceFunc(func() { close(release) })
			remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/api/v2/libraries" {
					w.WriteHeader(http.StatusNotFound)
					return
				}
				close(entered)
				select {
				case <-release:
					w.Header().Set("Content-Type", "application/json")
					_, _ = w.Write([]byte(`{"items":[]}`))
				case <-r.Context().Done():
				}
			}))
			defer remote.Close()
			defer unblock()
			router := webhookCredentialsRouter(t)
			input := map[string]any{"kind": "radarr", "url": remote.URL, "credential": "arr-key",
				"webhookUsername": "webhook-user", "webhookPassword": testWebhookPassword}
			created := webhookCredentialsRequest(t, router, http.MethodPost, "/api/connections", input, "api", "")
			require.Equal(t, http.StatusCreated, created.Code)
			var connection store.Connection
			require.NoError(t, json.Unmarshal(created.Body.Bytes(), &connection))
			target := "/api/connections/" + connection.ID

			// A kind edit waits on library discovery after reading the saved connection.
			// A supplied username retains the saved password read before discovery.
			edits := map[string]any{"kind": "silo", "url": remote.URL}
			if test.username != nil {
				edits["webhookUsername"] = *test.username
			}
			body, err := json.Marshal(edits)
			require.NoError(t, err)
			request := httptest.NewRequestWithContext(t.Context(), http.MethodPut, target, bytes.NewReader(body))
			request.Header.Set("Content-Type", "application/json")
			request.Header.Set("X-API-Key", "webhook-credentials-api-key")
			done := make(chan struct{})
			edited := httptest.NewRecorder()
			go func() {
				defer close(done)
				router.ServeHTTP(edited, request)
			}()
			t.Cleanup(func() { unblock(); <-done })
			select {
			case <-entered:
			case <-time.After(5 * time.Second):
				t.Fatal("edit did not reach library discovery")
			}
			input["webhookUsername"], input["webhookPassword"] = "", ""
			cleared := webhookCredentialsRequest(t, router, http.MethodPut, target, input, "api", "")
			require.Equal(t, http.StatusOK, cleared.Code)
			unblock()
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Fatal("edit did not finish after library discovery")
			}
			require.NotContains(t, edited.Body.String(), testWebhookPassword)
			require.Equal(t, test.status, edited.Code, edited.Body.String())
			if test.status == http.StatusConflict {
				require.JSONEq(t, `{"error":"Connection changed, reload and try again"}`, edited.Body.String())
			}
			returned := webhookCredentialsRequest(t, router, http.MethodPut, target,
				map[string]any{"kind": "radarr", "url": remote.URL}, "api", "")
			require.Equal(t, http.StatusOK, returned.Code)
			denied := webhookCredentialsRequest(t, router, http.MethodPost, "/webhooks/arr/"+connection.ID,
				map[string]any{"eventType": "Test"}, "webhook-user", testWebhookPassword)
			require.Equal(t, http.StatusUnauthorized, denied.Code, "an in-flight edit must not restore cleared credentials")
		})
	}
}
