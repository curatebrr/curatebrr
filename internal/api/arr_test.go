// SPDX-License-Identifier: GPL-2.0-or-later

package api_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/api"
	"github.com/curatebrr/curatebrr/internal/arr"
	"github.com/curatebrr/curatebrr/internal/auth"
	"github.com/curatebrr/curatebrr/internal/connections"
	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
	"github.com/curatebrr/curatebrr/internal/store/storetest"
)

func TestArrAddImportsCurrentStateAndBasicAuthWebhookOnlyNudgesHistory(t *testing.T) {
	for _, kind := range []string{"radarr", "sonarr"} {
		t.Run(kind, func(t *testing.T) {
			var polls, refreshes atomic.Int32
			remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, "arr-api-private-key", r.Header.Get("X-Api-Key"))
				if r.Method != http.MethodGet {
					refreshes.Add(1)
				}
				var value any
				switch r.URL.Path {
				case "/api/v3/movie", "/api/v3/series", "/api/v3/history/since":
					value = []any{}
					if r.URL.Path == "/api/v3/history/since" {
						polls.Add(1)
					}
				default:
					t.Errorf("unexpected request: %s", r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
					return
				}
				assert.NoError(t, json.NewEncoder(w).Encode(value))
			}))
			defer remote.Close()
			db, err := storetest.Open(t.Context(), filepath.Join(t.TempDir(), "arr.db"))
			require.NoError(t, err)
			defer func() { require.NoError(t, db.Close()) }()
			_, err = db.CreateOwner(t.Context(), "owner", "local-owner", "unused")
			require.NoError(t, err)
			hash := sha256.Sum256([]byte("integration-key"))
			require.NoError(t, db.RotateAPIKey(t.Context(), "owner", hex.EncodeToString(hash[:])))
			poller := arr.New(db, zerolog.Nop(), nil)
			registry := connections.New(db, nil, zerolog.Nop(), connections.WithArrAdded(poller.Wake))
			router, err := api.NewRouter(auth.New(db, false), registry, api.WithArrWebhooks(http.HandlerFunc(poller.Webhook)))
			require.NoError(t, err)
			request := func(method, target string, value any, username, password string) *httptest.ResponseRecorder {
				data, e := json.Marshal(value)
				require.NoError(t, e)
				req := httptest.NewRequestWithContext(t.Context(), method, target, bytes.NewReader(data))
				req.Header.Set("Content-Type", "application/json")
				if username == "api" {
					req.Header.Set("X-API-Key", "integration-key")
				} else if username != "" || password != "" {
					req.SetBasicAuth(username, password)
				}
				response := httptest.NewRecorder()
				router.ServeHTTP(response, req)
				return response
			}
			// #nosec G101 -- Deliberately fake credentials.
			input := map[string]any{"uses": groups.Uses{Requests: true, Refreshes: true}, "kind": kind, "name": kind, "url": remote.URL, "credential": "arr-api-private-key",
				"webhookUsername": "webhook-private-user", "webhookPassword": "webhook-private-password"}
			created := request(http.MethodPost, "/api/connections", input, "api", "")
			require.Equal(t, http.StatusCreated, created.Code, created.Body.String())
			var c store.Connection
			require.NoError(t, json.Unmarshal(created.Body.Bytes(), &c))
			ctx, cancel := context.WithCancel(t.Context())
			done := make(chan struct{})
			go func() { defer close(done); poller.Run(ctx, nil) }()
			defer func() { cancel(); <-done }()
			require.Eventually(t, func() bool {
				_, ready, err := db.ArrCursor(t.Context(), c.ID)
				return err == nil && ready
			}, 5*time.Second, 5*time.Millisecond)
			// With the worker already running and no clock ticks, adding another
			// connection must start its initial import through the add notification.
			second := request(http.MethodPost, "/api/connections", input, "api", "")
			require.Equal(t, http.StatusCreated, second.Code)
			var secondConnection store.Connection
			require.NoError(t, json.Unmarshal(second.Body.Bytes(), &secondConnection))
			require.Eventually(t, func() bool {
				_, ready, err := db.ArrCursor(t.Context(), secondConnection.ID)
				return err == nil && ready
			}, 5*time.Second, 5*time.Millisecond)
			target := "/webhooks/arr/" + c.ID
			before := polls.Load()
			accepted := request(http.MethodPost, target, map[string]any{"eventType": "Download", "movieFile": map[string]any{"path": "/untrusted/not-history.mkv"}}, "webhook-private-user", "webhook-private-password")
			require.Equal(t, http.StatusNoContent, accepted.Code)
			require.Eventually(t, func() bool { return polls.Load() > before }, 5*time.Second, 5*time.Millisecond)
			events, err := db.ArrEvents(t.Context(), c.ID)
			require.NoError(t, err)
			require.Empty(t, events, "ordinary webhook payloads never become history")
			deleted := map[string]any{"eventType": "MovieDelete", "movie": map[string]any{"id": 7, "title": "Gone", "tmdbId": 42, "folderPath": "/Movies/Gone"}, "deletedFiles": true}
			if kind == "sonarr" {
				deleted = map[string]any{"eventType": "SeriesDelete", "series": map[string]any{"id": 7, "title": "Gone", "tvdbId": 84, "path": "/TV/Gone"}, "deletedFiles": true}
			}
			accepted = request(http.MethodPost, target, deleted, "webhook-private-user", "webhook-private-password")
			require.Equal(t, http.StatusNoContent, accepted.Code)
			events, err = db.ArrEvents(t.Context(), c.ID)
			require.NoError(t, err)
			require.Len(t, events, 1)
			payload, err := json.Marshal(deleted)
			require.NoError(t, err)
			require.JSONEq(t, string(payload), string(events[0].Payload))
			require.False(t, events[0].Backfill)
			if kind == "radarr" {
				require.Equal(t, "/Movies/Gone", events[0].TitleKey)
			} else {
				require.Equal(t, "/TV/Gone", events[0].TitleKey)
			}
			require.Zero(t, refreshes.Load())
		})
	}
}

func TestArrSourceReplacementImportsCurrentStateAndPreservesEventLog(t *testing.T) {
	var refreshes, historyCalls atomic.Int32
	remote := func(folder string, records int) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodGet {
				refreshes.Add(1)
			}
			var value any
			switch r.URL.Path {
			case "/api/v3/history/since":
				historyCalls.Add(1)
				cursor, err := time.Parse(time.RFC3339Nano, r.URL.Query().Get("date"))
				assert.NoError(t, err)
				rows := make([]any, 0, records)
				for id := 10; id < 10+records; id++ {
					date := cursor.Add(time.Duration(id-9) * time.Minute).Format(time.RFC3339Nano)
					rows = append(rows, map[string]any{"id": id, "date": date, "eventType": "downloadFolderImported", "movieId": 7,
						"movie": map[string]any{"id": 7, "path": folder, "tmdbId": 42}})
				}
				value = rows
			case "/api/v3/movie":
				value = []any{map[string]any{"id": 7, "path": folder, "tmdbId": 42, "movieFile": map[string]any{"id": 1, "path": folder + "/current.mkv", "size": 99}}}
			case "/api/v3/movie/7":
				value = map[string]any{"id": 7, "path": folder, "tmdbId": 42, "movieFile": map[string]any{"id": 1, "path": folder + "/current.mkv", "size": 99}}
			default:
				t.Errorf("unexpected arr request: %s", r.URL.Path)
				w.WriteHeader(http.StatusNotFound)
				return
			}
			assert.NoError(t, json.NewEncoder(w).Encode(value))
		}))
	}
	first := remote("/Movies/Old", 1)
	defer first.Close()
	second := remote("/Movies/New", 2)
	defer second.Close()
	db, err := storetest.Open(t.Context(), filepath.Join(t.TempDir(), "arr.db"))
	require.NoError(t, err)
	defer func() { require.NoError(t, db.Close()) }()
	_, err = db.CreateOwner(t.Context(), "owner", "owner", "unused")
	require.NoError(t, err)
	hash := sha256.Sum256([]byte("integration-key"))
	require.NoError(t, db.RotateAPIKey(t.Context(), "owner", hex.EncodeToString(hash[:])))
	c, err := db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Requests: true, Refreshes: true}, Kind: "radarr", URL: first.URL}, "first-key")
	require.NoError(t, err)
	poller := arr.New(db, zerolog.Nop(), nil)
	require.NoError(t, poller.Poll(t.Context(), c.ID))
	require.Zero(t, historyCalls.Load(), "initial imports read no history")
	require.NoError(t, poller.Poll(t.Context(), c.ID))
	events, err := db.ArrEvents(t.Context(), c.ID)
	require.NoError(t, err)
	require.Len(t, events, 1, "retain a real incremental event before replacing the source")
	previousEvent := events[0]
	router, err := api.NewRouter(auth.New(db, false), connections.New(db, nil, zerolog.Nop(), connections.WithArrAdded(poller.Wake)))
	require.NoError(t, err)
	body, err := json.Marshal(map[string]any{"kind": "radarr", "url": second.URL, "credential": "second-key"})
	require.NoError(t, err)
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPut, "/api/connections/"+c.ID, bytes.NewReader(body))
	req.Header.Set("X-API-Key", "integration-key")
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	_, ready, err := db.ArrCursor(t.Context(), c.ID)
	require.NoError(t, err)
	require.False(t, ready, "source replacement resets the old cursor")
	require.NoError(t, poller.Poll(t.Context(), c.ID))
	events, err = db.ArrEvents(t.Context(), c.ID)
	require.NoError(t, err)
	require.Equal(t, []store.ArrEvent{previousEvent}, events, "replacement imports state without changing the existing event log")
	require.EqualValues(t, 1, historyCalls.Load(), "replacement baseline also reads no history")
	titles, err := db.ArrTitles(t.Context(), c.ID)
	require.NoError(t, err)
	require.Len(t, titles, 1)
	require.Equal(t, "/Movies/New", titles[0].Key)
	summary, err := db.ArrBackfill(t.Context(), c.ID)
	require.NoError(t, err)
	require.Zero(t, summary.History)
	require.EqualValues(t, 1, summary.Titles)
	require.EqualValues(t, 1, summary.Files)
	require.NoError(t, poller.Poll(t.Context(), c.ID))
	events, err = db.ArrEvents(t.Context(), c.ID)
	require.NoError(t, err)
	require.Len(t, events, 3, "old log retained; replacement incremental ids 10 and 11 both ingested")
	require.EqualValues(t, 2, historyCalls.Load())
	require.Zero(t, refreshes.Load())
}
