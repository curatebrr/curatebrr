// SPDX-License-Identifier: GPL-2.0-or-later

package watch

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
	"github.com/curatebrr/curatebrr/internal/store/storetest"
)

func TestRunnerStartupWakeTickAndCancellation(t *testing.T) {
	var histories, active, peak atomic.Int32
	blocked := make(chan struct{})
	entered := make(chan struct{}, 1)
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/system/identity":
			n := active.Add(1)
			defer active.Add(-1)
			if n > peak.Load() {
				peak.Store(n)
			}
			if histories.Load() == 0 {
				select {
				case entered <- struct{}{}:
				default:
				}
				select {
				case <-blocked:
				case <-r.Context().Done():
					return
				}
			}
			assert.NoError(t, json.MarshalWrite(w, map[string]string{"server_id": "s"}))
		case "/api/v2/admin/playback-history/capabilities":
			assert.NoError(t, json.MarshalWrite(w, map[string]bool{"available": true}))
		case "/api/v2/admin/playback-history":
			histories.Add(1)
			assert.NoError(t, json.MarshalWrite(w, map[string]any{"items": []any{}, "page": map[string]bool{"has_more": false}}))
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer remote.Close()
	db, err := storetest.Open(t.Context(), filepath.Join(t.TempDir(), "runner.db"))
	require.NoError(t, err)
	defer func() { require.NoError(t, db.Close()) }()
	c, err := db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Playback: true}, Kind: "silo", Name: "Silo", URL: remote.URL}, "fake")
	require.NoError(t, err)
	service := New(db, zerolog.Nop(), nil)
	ticks := make(chan time.Time, 1)
	done := make(chan struct{})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() { defer close(done); service.Run(ctx, ticks, nil) }()
	select {
	case <-entered:
	case <-time.After(15 * time.Second):
		t.Fatal("startup poll did not start")
	}
	for range 100 {
		service.Wake(c.ID)
	}
	ticks <- time.Now()
	close(blocked)
	require.Eventually(t, func() bool { return histories.Load() >= 2 }, 15*time.Second, 10*time.Millisecond)
	cancel()
	select {
	case <-done:
	case <-time.After(15 * time.Second):
		t.Fatal("runner did not cancel")
	}
	require.EqualValues(t, 1, peak.Load())
}

func TestPlexRunnerOwnTickAndWake(t *testing.T) {
	var polls, active, peak atomic.Int32
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/identity":
			assert.NoError(t, json.MarshalWrite(w, map[string]any{"MediaContainer": map[string]string{"machineIdentifier": "p"}}))
		case "/status/sessions":
			n := active.Add(1)
			defer active.Add(-1)
			if n > peak.Load() {
				peak.Store(n)
			}
			if polls.Add(1) == 1 {
				entered <- struct{}{}
				select {
				case <-release:
				case <-r.Context().Done():
					return
				}
			}
			assert.NoError(t, json.MarshalWrite(w, map[string]any{"MediaContainer": map[string]any{"size": 0, "Metadata": []any{}}}))
		default:
			w.WriteHeader(404)
		}
	}))
	defer remote.Close()
	db, err := storetest.Open(t.Context(), filepath.Join(t.TempDir(), "plex-runner.db"))
	require.NoError(t, err)
	defer func() { require.NoError(t, db.Close()) }()
	c, err := db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Playback: true}, Kind: "plex", Name: "Plex", URL: remote.URL}, "fake")
	require.NoError(t, err)
	service := New(db, zerolog.Nop(), nil)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	ticks := make(chan time.Time, 1)
	plexTicks := make(chan time.Time, 1)
	done := make(chan struct{})
	go func() { defer close(done); service.Run(ctx, ticks, plexTicks) }()
	select {
	case <-entered:
	case <-time.After(15 * time.Second):
		t.Fatal("startup poll did not start")
	}
	plexTicks <- time.Now()
	for range 20 {
		service.Wake(c.ID)
	}
	close(release)
	require.Eventually(t, func() bool { return polls.Load() >= 2 }, 15*time.Second, 10*time.Millisecond)
	cancel()
	select {
	case <-done:
	case <-time.After(15 * time.Second):
		t.Fatal("runner did not stop")
	}
	require.EqualValues(t, 1, peak.Load())
}

func TestPollLogLevel(t *testing.T) {
	var failing atomic.Bool
	answer := siloHistory(t)
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if failing.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		answer(w, r)
	}))
	defer remote.Close()
	db, c := siloStore(t, remote.URL)
	for _, tc := range []struct {
		name  string
		fails []bool
		want  []string
	}{
		{"failure, repeat, recovery, repeat", []bool{true, true, false, false}, []string{"warn", "debug", "info", "debug"}},
		{"success, failure", []bool{false, true}, []string{"debug", "warn"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var logs bytes.Buffer
			service := New(db, zerolog.New(&logs), nil, WithSiloReadInterval(0))
			levels := []string{}
			for _, fail := range tc.fails {
				failing.Store(fail)
				logs.Reset()
				service.pollLogged(t.Context(), c.ID)
				var line struct {
					Level string `json:"level"`
				}
				require.NoError(t, json.Unmarshal(logs.Bytes(), &line))
				levels = append(levels, line.Level)
			}
			require.Equal(t, tc.want, levels)
		})
	}
}

func TestPollLoggedSkipsShutdown(t *testing.T) {
	db, err := storetest.Open(t.Context(), filepath.Join(t.TempDir(), "shutdown.db"))
	require.NoError(t, err)
	defer func() { require.NoError(t, db.Close()) }()
	var logs bytes.Buffer
	service := New(db, zerolog.New(&logs), http.DefaultTransport)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	service.pollLogged(ctx, "missing")
	require.Empty(t, logs.String())
}
