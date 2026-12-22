// SPDX-License-Identifier: GPL-2.0-or-later

package dispatch_test

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/api"
	"github.com/curatebrr/curatebrr/internal/arr"
	"github.com/curatebrr/curatebrr/internal/auth"
	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
	"github.com/curatebrr/curatebrr/internal/store/storetest"
)

func TestLidarrSourceDerivedFixturesRefreshOnlySelectedPlex(t *testing.T) {
	credentials := &store.WebhookCredentials{Username: "lidarr-webhook", PasswordHash: auth.HashPassword("webhook-password")}
	for _, test := range []struct{ fixture, folder string }{
		{"import", "/Music/Artist/Album"},
		{"artist-delete", "/Music/Artist"},
	} {
		t.Run(test.fixture, func(t *testing.T) {
			clock := time.Date(2026, time.November, 4, 12, 0, 0, 0, time.UTC)
			var mu sync.Mutex
			var folders []string
			selected := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, http.MethodGet, r.Method)
				assert.Equal(t, "/library/sections/music/refresh", r.URL.Path)
				assert.Equal(t, "selected-plex-token", r.Header.Get("X-Plex-Token"))
				folder := r.URL.Query().Get("path")
				assert.NotEqual(t, "/Music", folder, "library roots must never reach HTTP")
				mu.Lock()
				folders = append(folders, folder)
				mu.Unlock()
				w.WriteHeader(http.StatusAccepted)
			}))
			defer selected.Close()
			var unselectedRequests atomic.Int32
			unselected := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				unselectedRequests.Add(1)
				w.WriteHeader(http.StatusInternalServerError)
			}))
			defer unselected.Close()
			db, err := storetest.Open(t.Context(), filepath.Join(t.TempDir(), "lidarr-dispatch.db"), store.WithClock(func() time.Time { return clock }))
			require.NoError(t, err)
			defer func() { require.NoError(t, db.Close()) }()
			libraries := []store.Library{{ID: "music", Paths: []string{"/Music"}}}
			_, err = db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Refreshes: true}, Kind: "plex", URL: selected.URL, Libraries: libraries, SelectedLibraries: []string{"music"}}, "selected-plex-token")
			require.NoError(t, err)
			_, err = db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Refreshes: true}, Kind: "plex", URL: unselected.URL, Libraries: libraries}, "unselected-plex-token")
			require.NoError(t, err)
			source, err := db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Refreshes: true}, Kind: "lidarr", URL: "http://lidarr.invalid", Webhook: credentials}, "lidarr-token")
			require.NoError(t, err)
			arrs := arr.New(db, zerolog.Nop(), nil)
			router, err := api.NewRouter(auth.New(db, false), nil, api.WithArrWebhooks(http.HandlerFunc(arrs.Webhook)))
			require.NoError(t, err)
			payload, err := os.ReadFile(filepath.Join("..", "api", "testdata", "lidarr", test.fixture+".source-derived.json"))
			require.NoError(t, err)
			request := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/webhooks/arr/"+source.ID, bytes.NewReader(payload))
			request.SetBasicAuth("lidarr-webhook", "webhook-password")
			response := httptest.NewRecorder()
			router.ServeHTTP(response, request)
			require.Equal(t, http.StatusNoContent, response.Code, response.Body.String())
			service := newDispatcher(t, db, 2*time.Minute, zerolog.Nop(), nil)
			require.NoError(t, service.Dispatch(t.Context(), clock.Add(2*time.Minute-time.Nanosecond)))
			mu.Lock()
			require.Empty(t, folders)
			mu.Unlock()
			require.NoError(t, service.Dispatch(t.Context(), clock.Add(2*time.Minute)))
			require.NoError(t, service.Dispatch(t.Context(), clock.Add(3*time.Minute)))
			mu.Lock()
			require.Equal(t, []string{test.folder}, folders, "exactly one Plex refresh follows the shared quiet period")
			mu.Unlock()
			require.Zero(t, unselectedRequests.Load(), "an unselected media server receives no refresh or catalog reads")
		})
	}
}
