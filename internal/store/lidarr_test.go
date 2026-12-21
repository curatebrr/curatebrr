// SPDX-License-Identifier: GPL-2.0-or-later

package store_test

import (
	"encoding/json"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/store"
)

func TestLidarrIntentsKeepLatestActivityAcrossOutOfOrderCommits(t *testing.T) {
	db, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "lidarr.db"))
	require.NoError(t, err)
	defer func() { require.NoError(t, db.Close()) }()
	c, err := db.CreateConnection(t.Context(), store.Connection{Kind: "lidarr", URL: "http://lidarr.invalid"}, "key")
	require.NoError(t, err)
	latest := time.Date(2026, 11, 4, 10, 1, 0, 0, time.UTC)
	folders := []string{"/Music/Artist/Album"}
	// Requests can finish parsing in a different order from their store commits.
	require.NoError(t, db.SaveLidarrWebhook(t.Context(), c, store.ArrEvent{Type: "Download", Date: latest, Payload: json.RawMessage(`{"latest":true}`)}, folders))
	var workers sync.WaitGroup
	errors := make(chan error, 8)
	for range 8 {
		workers.Add(1)
		go func() {
			defer workers.Done()
			errors <- db.SaveLidarrWebhook(t.Context(), c, store.ArrEvent{Type: "Download", Date: latest.Add(-time.Second), Payload: json.RawMessage(`{"older":true}`)}, folders)
		}()
	}
	workers.Wait()
	close(errors)
	for err := range errors {
		require.NoError(t, err)
	}
	events, err := db.ArrEvents(t.Context(), c.ID)
	require.NoError(t, err)
	require.Len(t, events, 1)
	require.Equal(t, latest, events[0].Date, "older commits cannot shorten the quiet period")
	require.JSONEq(t, `{"latest":true}`, string(events[0].Payload))
	// Different kinds and source connections must not overwrite one another.
	require.NoError(t, db.SaveLidarrWebhook(t.Context(), c, store.ArrEvent{Type: "Rename", Date: latest, Payload: json.RawMessage(`{}`)}, folders))
	other, err := db.CreateConnection(t.Context(), store.Connection{Kind: "lidarr", URL: "http://other.invalid"}, "key")
	require.NoError(t, err)
	require.NoError(t, db.SaveLidarrWebhook(t.Context(), other, store.ArrEvent{Type: "Download", Date: latest, Payload: json.RawMessage(`{}`)}, folders))
	events, err = db.ArrEvents(t.Context(), c.ID)
	require.NoError(t, err)
	require.Len(t, events, 2)
	events, err = db.ArrEvents(t.Context(), other.ID)
	require.NoError(t, err)
	require.Len(t, events, 1)
}
