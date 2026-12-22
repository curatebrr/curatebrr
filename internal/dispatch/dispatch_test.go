// SPDX-License-Identifier: GPL-2.0-or-later

package dispatch_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
	"github.com/curatebrr/curatebrr/internal/store/storetest"
)

func TestSeasonPackRefreshesOnceAfterTrailingQuietPeriod(t *testing.T) {
	clock := time.Date(2026, time.November, 4, 12, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	var folders []string
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodPost, r.Method)
		assert.Equal(t, "/api/v2/scan", r.URL.Path)
		assert.Equal(t, "Bearer silo-token", r.Header.Get("Authorization"))
		var input struct {
			Path string `json:"path"`
		}
		assert.NoError(t, json.NewDecoder(r.Body).Decode(&input))
		assert.NotEqual(t, "/server/library/TV", input.Path, "a library root must never reach HTTP")
		mu.Lock()
		folders = append(folders, input.Path)
		mu.Unlock()
		w.WriteHeader(http.StatusAccepted)
	}))
	defer remote.Close()
	db, err := storetest.Open(t.Context(), filepath.Join(t.TempDir(), "dispatch.db"), store.WithClock(func() time.Time { return clock }))
	require.NoError(t, err)
	defer func() { require.NoError(t, db.Close()) }()
	_, err = db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Refreshes: true},
		Kind: "silo", URL: remote.URL, ProfileID: "admin",
		Mapping:   store.PathMapping{From: "/arr/library", To: "/server/library"},
		Libraries: []store.Library{{ID: "tv", Paths: []string{"/server/library/TV"}}}, SelectedLibraries: []string{"tv"},
	}, "silo-token")
	require.NoError(t, err)
	source, err := db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Refreshes: true}, Kind: "sonarr", URL: "http://sonarr.invalid"}, "arr-token")
	require.NoError(t, err)
	service := newDispatcher(t, db, 2*time.Minute, zerolog.Nop(), nil)
	start := clock
	for episode := 1; episode <= 24; episode++ {
		clock = start.Add(time.Duration(episode-1) * 10 * time.Minute / 23)
		file := fmt.Sprintf("/arr/library/TV/Show/Season 01/episode-%02d.mkv", episode)
		payload, err := json.Marshal(map[string]any{"data": map[string]string{"importedPath": file}})
		require.NoError(t, err)
		event := store.ArrEvent{HistoryID: int64(episode), TitleID: 7, TitleKey: "/arr/library/TV/Show",
			Type: "downloadFolderImported", Date: clock, Payload: payload}
		require.NoError(t, db.SaveArrPoll(t.Context(), source, clock, []store.ArrEvent{event}, nil, false))
		require.NoError(t, service.Dispatch(t.Context(), clock))
		mu.Lock()
		assert.Empty(t, folders, "activity keeps postponing the folder's targeted refresh")
		mu.Unlock()
	}
	require.Equal(t, start.Add(10*time.Minute), clock)
	require.NoError(t, service.Dispatch(t.Context(), clock.Add(2*time.Minute-time.Nanosecond)))
	mu.Lock()
	require.Empty(t, folders)
	mu.Unlock()
	require.NoError(t, service.Dispatch(t.Context(), clock.Add(2*time.Minute)))
	mu.Lock()
	require.Equal(t, []string{"/server/library/TV/Show/Season 01"}, folders, "exactly one refresh is due two minutes after the last episode")
	mu.Unlock()
	require.NoError(t, service.Dispatch(t.Context(), clock.Add(3*time.Minute)))
	mu.Lock()
	require.Len(t, folders, 1)
	mu.Unlock()
}
