// SPDX-License-Identifier: GPL-2.0-or-later

package connections_test

import (
	"bytes"
	"encoding/json"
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
	"github.com/curatebrr/curatebrr/internal/store"
	"github.com/curatebrr/curatebrr/internal/store/storetest"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestPUTCredentialRequiresSameOrigin(t *testing.T) {
	for _, tc := range []struct {
		name, storedURL, requestURL string
		credential                  *string
		allowed                     bool
	}{
		{name: "host", storedURL: "http://old.invalid", requestURL: "http://new.invalid"},
		{name: "port", storedURL: "http://old.invalid:8080", requestURL: "http://old.invalid:8081"},
		{name: "scheme", storedURL: "http://old.invalid:443", requestURL: "https://old.invalid:443"},
		{name: "implicit port change", storedURL: "http://old.invalid", requestURL: "http://old.invalid:8080"},
		{name: "path", storedURL: "http://old.invalid/old", requestURL: "http://old.invalid/new", allowed: true},
		{name: "host case", storedURL: "http://OLD.invalid", requestURL: "http://old.INVALID", allowed: true},
		{name: "default http port", storedURL: "http://old.invalid", requestURL: "http://old.invalid:80", allowed: true},
		{name: "default https port", storedURL: "https://old.invalid:443", requestURL: "https://old.invalid", allowed: true},
		{name: "new credential", storedURL: "http://old.invalid", requestURL: "http://new.invalid", credential: new("replacement-secret"), allowed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, err := storetest.Open(t.Context(), filepath.Join(t.TempDir(), "connections.db"))
			require.NoError(t, err)
			t.Cleanup(func() { require.NoError(t, db.Close()) })
			stored, err := db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Playback: true}, Kind: "silo", URL: tc.storedURL}, "stored-secret")
			require.NoError(t, err)
			var requests []*http.Request
			remote := connections.HTTPRemote{SiloTimeout: time.Second, Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				requests = append(requests, r)
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"items":[]}`))}, nil
			})}
			var logs bytes.Buffer
			router := connections.New(db, remote, zerolog.New(&logs)).Routes()
			input := map[string]any{"kind": "silo", "url": tc.requestURL}
			if tc.credential != nil {
				input["credential"] = *tc.credential
			}
			body, err := json.Marshal(input)
			require.NoError(t, err)
			r := httptest.NewRequestWithContext(t.Context(), http.MethodPut, "/"+stored.ID, bytes.NewReader(body))
			r.Header.Set("Content-Type", "application/json")
			response := httptest.NewRecorder()
			router.ServeHTTP(response, r)
			if !tc.allowed {
				require.Equal(t, http.StatusBadRequest, response.Code, response.Body.String())
				require.JSONEq(t, `{"error":"Enter the credential again when changing the server address"}`, response.Body.String())
				require.Empty(t, requests, "stored credential must never reach the changed origin")
				after, err := db.Connection(t.Context(), stored.ID)
				require.NoError(t, err)
				require.Equal(t, stored.URL, after.URL)
			} else {
				require.Equal(t, http.StatusOK, response.Code, response.Body.String())
				require.Len(t, requests, 1)
				expected := "stored-secret"
				if tc.credential != nil {
					expected = *tc.credential
				}
				require.Equal(t, "Bearer "+expected, requests[0].Header.Get("Authorization"))
				require.Equal(t, tc.requestURL+"/api/v2/libraries", requests[0].URL.String())
				saved, err := db.ConnectionCredential(t.Context(), stored.ID)
				require.NoError(t, err)
				require.Equal(t, expected, saved)
			}
			for _, secret := range []string{"stored-secret", "replacement-secret"} {
				require.NotContains(t, response.Body.String(), secret)
				require.NotContains(t, logs.String(), secret)
			}
		})
	}
}
