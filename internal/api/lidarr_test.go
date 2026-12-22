// SPDX-License-Identifier: GPL-2.0-or-later

package api_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/api"
	"github.com/curatebrr/curatebrr/internal/arr"
	"github.com/curatebrr/curatebrr/internal/auth"
	"github.com/curatebrr/curatebrr/internal/connections"
	"github.com/curatebrr/curatebrr/internal/store"
	"github.com/curatebrr/curatebrr/internal/store/storetest"
)

func TestLidarrWebhookPersistsOneFolderIntent(t *testing.T) {
	for _, test := range []struct{ fixture, kind, folder string }{
		{"import", "Download", "/Music/Artist/Album"},
		{"upgrade", "Download", "/Music/Artist/Album"},
		{"rename", "Rename", "/Music/Artist/Album"},
		{"album-delete", "AlbumDelete", "/Music/Artist"},
		{"artist-delete", "ArtistDelete", "/Music/Artist"},
	} {
		t.Run(test.fixture, func(t *testing.T) {
			var outbound, backfills atomic.Int32
			remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				outbound.Add(1)
				w.WriteHeader(http.StatusInternalServerError)
			}))
			defer remote.Close()
			db, err := storetest.Open(t.Context(), filepath.Join(t.TempDir(), "lidarr.db"))
			require.NoError(t, err)
			defer func() { require.NoError(t, db.Close()) }()
			storetest.RefreshTarget(t, db)
			_, err = db.CreateOwner(t.Context(), "owner", "owner", "unused")
			require.NoError(t, err)
			hash := sha256.Sum256([]byte("integration-key"))
			require.NoError(t, db.RotateAPIKey(t.Context(), "owner", hex.EncodeToString(hash[:])))
			poller := arr.New(db, zerolog.Nop(), nil)
			registry := connections.New(db, nil, zerolog.Nop(), connections.WithArrAdded(func(string) { backfills.Add(1) }))
			router, err := api.NewRouter(auth.New(db, false), registry, api.WithArrWebhooks(http.HandlerFunc(poller.Webhook)))
			require.NoError(t, err)
			request := func(method, target string, payload []byte, basicAuth bool) *httptest.ResponseRecorder {
				req := httptest.NewRequestWithContext(t.Context(), method, target, bytes.NewReader(payload))
				req.Header.Set("Content-Type", "application/json")
				req.Header.Set("X-API-Key", "integration-key")
				if basicAuth {
					req.SetBasicAuth("lidarr-user", "lidarr-password")
				}
				w := httptest.NewRecorder()
				router.ServeHTTP(w, req)
				return w
			}
			body, err := json.Marshal(map[string]any{"uses": map[string]bool{"refreshes": true}, "kind": "lidarr", "name": "Music", "url": remote.URL, "credential": "lidarr-api",
				"webhookUsername": "lidarr-user", "webhookPassword": "lidarr-password"})
			require.NoError(t, err)
			created := request(http.MethodPost, "/api/connections", body, false)
			require.Equal(t, http.StatusCreated, created.Code, created.Body.String())
			var c store.Connection
			require.NoError(t, json.Unmarshal(created.Body.Bytes(), &c))
			target := "/webhooks/arr/" + c.ID
			payload, err := os.ReadFile("testdata/lidarr/" + test.fixture + ".source-derived.json")
			require.NoError(t, err)
			accepted := request(http.MethodPost, target, payload, true)
			require.Equal(t, http.StatusNoContent, accepted.Code, accepted.Body.String())
			events, err := db.ArrEvents(t.Context(), c.ID)
			require.NoError(t, err)
			require.Len(t, events, 1, "one folder intent, even when several tracks share the folder")
			require.Equal(t, test.folder, events[0].TitleKey)
			require.Equal(t, test.kind, events[0].Type)
			require.JSONEq(t, string(payload), string(events[0].Payload))
			require.False(t, events[0].Backfill)
			require.Zero(t, events[0].HistoryID)
			original := events[0]
			accepted = request(http.MethodPost, target, payload, true)
			require.Equal(t, http.StatusNoContent, accepted.Code)
			events, err = db.ArrEvents(t.Context(), c.ID)
			require.NoError(t, err)
			require.Len(t, events, 1, "duplicate delivery coalesces the folder intent")
			require.Equal(t, original.Key, events[0].Key)
			require.True(t, events[0].Date.After(original.Date), "new activity advances the folder intent's time")
			titles, err := db.ArrTitles(t.Context(), c.ID)
			require.NoError(t, err)
			require.Empty(t, titles, "Lidarr never enters confirmation or comparison state")
			_, ready, err := db.ArrCursor(t.Context(), c.ID)
			require.NoError(t, err)
			require.False(t, ready)
			require.Zero(t, backfills.Load())
			require.NoError(t, poller.Poll(t.Context(), c.ID), "unsupported kinds are a no-op in the existing poller")
			require.Zero(t, outbound.Load(), "a Lidarr webhook reads no Lidarr history and refreshes no media server")
		})
	}
}
