// SPDX-License-Identifier: GPL-2.0-or-later

package arr

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/auth"
	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
	"github.com/curatebrr/curatebrr/internal/store/storetest"
)

func TestWebhookDenialsPerformDummyPasswordVerification(t *testing.T) {
	db, err := storetest.Open(t.Context(), filepath.Join(t.TempDir(), "arr.db"))
	require.NoError(t, err)
	defer func() { require.NoError(t, db.Close()) }()
	noCredentials, err := db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Requests: true, Refreshes: true}, Kind: "radarr", URL: "http://arr.invalid"}, "key")
	require.NoError(t, err)
	wrongKind, err := db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Requests: true, Refreshes: true}, Kind: "lidarr", URL: "http://arr.invalid"}, "key")
	require.NoError(t, err)
	poller := New(db, zerolog.Nop(), nil)
	for _, id := range []string{"unknown", noCredentials.ID, wrongKind.ID} {
		t.Run(id, func(t *testing.T) {
			calls := 0
			poller.verifyPassword = func(password, encoded string) bool {
				calls++
				assert.Equal(t, "supplied-password", password)
				assert.Equal(t, auth.DummyPasswordHash(), encoded)
				return true // Even successful dummy verification must be refused.
			}
			router := chi.NewRouter()
			router.Post("/webhooks/arr/{id}", poller.Webhook)
			req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/webhooks/arr/"+id, strings.NewReader(`{"eventType":"Test"}`))
			req.SetBasicAuth("webhook", "supplied-password")
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)
			assert.Equal(t, http.StatusUnauthorized, w.Code)
			assert.Equal(t, 1, calls, "unknown and unconfigured connections must perform the same password work")
		})
	}
}
