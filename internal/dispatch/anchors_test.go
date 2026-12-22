// SPDX-License-Identifier: GPL-2.0-or-later

package dispatch_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/dispatch"
	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/health"
	"github.com/curatebrr/curatebrr/internal/silo"
	"github.com/curatebrr/curatebrr/internal/store"
	"github.com/curatebrr/curatebrr/internal/store/storetest"
)

func TestMissingAnchorHoldsFiftyEventsAcrossRestart(t *testing.T) {
	clock := time.Date(2026, time.November, 5, 12, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	refreshes := make(map[string]int)
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			var input struct {
				Path string `json:"path"`
			}
			assert.NoError(t, json.NewDecoder(r.Body).Decode(&input))
			mu.Lock()
			refreshes[input.Path]++
			mu.Unlock()
		}
		w.WriteHeader(http.StatusAccepted)
	}))
	defer remote.Close()
	dir := t.TempDir()
	anchor := filepath.Join(dir, "remote-storage.anchor")
	require.NoError(t, os.WriteFile(anchor, nil, 0o600))
	file := filepath.Join(dir, "held.db")
	db, err := storetest.Open(t.Context(), file, store.WithClock(func() time.Time { return clock }))
	require.NoError(t, err)
	config, err := json.Marshal(map[string]any{
		"kind": "silo", "url": remote.URL,
		"libraries":         []store.Library{{ID: "tv", Paths: []string{"/TV"}}},
		"selectedLibraries": []string{"tv"},
	})
	require.NoError(t, err)
	var media store.Connection
	require.NoError(t, json.Unmarshal(config, &media))
	media.Uses = &groups.Uses{Refreshes: true}
	_, err = db.CreateConnection(t.Context(), media, "token")
	require.NoError(t, err)
	source, err := db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Refreshes: true}, Kind: "sonarr", URL: "http://sonarr.invalid"}, "key")
	require.NoError(t, err)
	service := dispatch.New(db, 2*time.Minute, zerolog.Nop(), nil, dispatch.WithAnchorPath(anchor))
	require.NoError(t, os.Remove(anchor))
	for event := 1; event <= 50; event++ {
		payload := fmt.Sprintf(`{"data":{"importedPath":"/TV/Show/Season %02d/episode-%02d.mkv"}}`, (event-1)%5+1, event)
		require.NoError(t, db.SaveArrPoll(t.Context(), source, clock, []store.ArrEvent{{
			HistoryID: int64(event), TitleID: 7, Type: "downloadFolderImported", Date: clock, Payload: json.RawMessage(payload),
		}}, nil, false))
		clock = clock.Add(3 * time.Minute)
		require.NoError(t, service.Dispatch(t.Context(), clock))
	}
	mu.Lock()
	assert.Empty(t, refreshes, "no refresh may be sent with a missing anchor")
	mu.Unlock()
	require.NoError(t, db.Close())
	db, err = storetest.Open(t.Context(), file, store.WithClock(func() time.Time { return clock }))
	require.NoError(t, err)
	defer func() { require.NoError(t, db.Close()) }()
	service = dispatch.New(db, 2*time.Minute, zerolog.Nop(), nil, dispatch.WithAnchorPath(anchor))
	require.NoError(t, service.Dispatch(t.Context(), clock))
	mu.Lock()
	assert.Empty(t, refreshes, "restart must preserve the hold")
	mu.Unlock()
	require.NoError(t, os.WriteFile(anchor, nil, 0o600))
	require.NoError(t, service.Dispatch(t.Context(), clock))
	require.NoError(t, service.Dispatch(t.Context(), clock.Add(time.Hour)))
	mu.Lock()
	defer mu.Unlock()
	require.Equal(t, map[string]int{
		"/TV/Show/Season 01": 1, "/TV/Show/Season 02": 1, "/TV/Show/Season 03": 1,
		"/TV/Show/Season 04": 1, "/TV/Show/Season 05": 1,
	}, refreshes, "held activity merges to exactly one refresh per folder after recovery")
}

type pausedAvailability struct {
	dispatch.Availability
	pause   atomic.Bool
	started chan struct{}
	release chan struct{}
}

func (g *pausedAvailability) Available(ctx context.Context, c store.Connection) (bool, error) {
	if g.pause.Swap(false) {
		close(g.started)
		select {
		case <-g.release:
		case <-ctx.Done():
			return false, ctx.Err()
		}
	}
	return g.Availability.Available(ctx, c)
}

func TestNewDueActivityConsumesPausedHeldRevisionExactlyOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		clock := time.Now()
		db, err := storetest.Open(t.Context(), filepath.Join(t.TempDir(), "race.db"), store.WithClock(func() time.Time { return clock }))
		require.NoError(t, err)
		defer func() { require.NoError(t, db.Close()) }()
		_, err = db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Refreshes: true}, Kind: "silo", URL: "http://silo.invalid",
			Libraries: []store.Library{{ID: "tv", Paths: []string{"/TV"}}}, SelectedLibraries: []string{"tv"}}, "token")
		require.NoError(t, err)
		source, err := db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Refreshes: true}, Kind: "sonarr", URL: "http://sonarr.invalid"}, "key")
		require.NoError(t, err)
		var present atomic.Bool
		var sent atomic.Int64
		transport := dispatchTransport(func(*http.Request) (*http.Response, error) {
			sent.Add(1)
			return &http.Response{StatusCode: 202, Body: http.NoBody}, nil
		})
		gate := &pausedAvailability{Availability: health.New(db, "/anchor", zerolog.Nop(), transport,
			health.WithStat(func(string) (os.FileInfo, error) {
				if !present.Load() {
					return nil, os.ErrNotExist
				}
				return nil, nil
			})), started: make(chan struct{}), release: make(chan struct{})}
		service := dispatch.New(db, time.Second, zerolog.Nop(), transport, dispatch.WithAvailability(gate))
		queueRunnerEpisode(t, db, source, 1)
		clock = clock.Add(time.Second)
		require.NoError(t, service.Dispatch(t.Context(), clock))
		present.Store(true)
		gate.pause.Store(true)
		done := make(chan error, 1)
		go func() { done <- service.Dispatch(t.Context(), clock) }()
		<-gate.started
		queueRunnerEpisode(t, db, source, 2)
		clock = clock.Add(time.Second)
		next := make(chan error, 1)
		go func() { next <- service.Dispatch(t.Context(), clock) }()
		synctest.Wait()
		require.Zero(t, sent.Load())
		close(gate.release)
		require.NoError(t, <-next)
		require.NoError(t, <-done)
		require.EqualValues(t, 1, sent.Load(), "a consumed held revision must not send after newer activity completes")
	})
}

type failedHealthRecord struct{ dispatch.Availability }

func (g failedHealthRecord) RecordRefresh(context.Context, store.Connection, error) error {
	return errors.New("health storage unavailable after HTTP")
}

func TestPostAttemptHealthErrorDoesNotRetryCompletedHTTP(t *testing.T) {
	for _, status := range []int{202, 401} {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			db, source := runnerStore(t)
			var sent atomic.Int64
			transport := dispatchTransport(func(*http.Request) (*http.Response, error) {
				sent.Add(1)
				return &http.Response{StatusCode: status, Body: http.NoBody}, nil
			})
			gate := failedHealthRecord{health.New(db, "/anchor", zerolog.Nop(), transport, health.WithStat(func(string) (os.FileInfo, error) { return nil, nil }))}
			service := dispatch.New(db, time.Second, zerolog.Nop(), transport, dispatch.WithAvailability(gate))
			queueRunnerEpisode(t, db, source, 1)
			now := time.Now().Add(2 * time.Second)
			require.Error(t, service.Dispatch(t.Context(), now))
			require.NoError(t, service.Dispatch(t.Context(), now.Add(time.Minute)))
			require.EqualValues(t, 1, sent.Load(), "post-attempt bookkeeping never schedules another refresh")
		})
	}
}

func TestHeldServerDoesNotReplayHealthyPeerOrBypassNewQuietDeadline(t *testing.T) {
	clock := time.Now()
	db, err := storetest.Open(t.Context(), filepath.Join(t.TempDir(), "peers.db"), store.WithClock(func() time.Time { return clock }))
	require.NoError(t, err)
	defer func() { require.NoError(t, db.Close()) }()
	servers := make([]store.Connection, 0, 2)
	for _, host := range []string{"sick", "healthy"} {
		c, err := db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Refreshes: true}, Kind: "silo", URL: "http://" + host + ".invalid",
			Libraries: []store.Library{{ID: "tv", Paths: []string{"/TV"}}}, SelectedLibraries: []string{"tv"}}, "token")
		require.NoError(t, err)
		servers = append(servers, c)
	}
	source, err := db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Refreshes: true}, Kind: "sonarr", URL: "http://sonarr.invalid"}, "key")
	require.NoError(t, err)
	var mu sync.Mutex
	sent := make(map[string]int)
	transport := dispatchTransport(func(r *http.Request) (*http.Response, error) {
		mu.Lock()
		sent[r.URL.Host]++
		mu.Unlock()
		return &http.Response{StatusCode: 202, Body: http.NoBody}, nil
	})
	gate := health.New(db, "", zerolog.Nop(), transport)
	for range 3 {
		require.NoError(t, gate.Observe(t.Context(), servers[0], &silo.Error{Kind: silo.ErrUnreachable}))
	}
	service := dispatch.New(db, 2*time.Minute, zerolog.Nop(), transport)
	queueRunnerEpisode(t, db, source, 1)
	clock = clock.Add(2 * time.Minute)
	require.NoError(t, service.Dispatch(t.Context(), clock))
	mu.Lock()
	require.Equal(t, map[string]int{"healthy.invalid": 1}, sent)
	mu.Unlock()
	held, err := db.HeldRefreshes(t.Context())
	require.NoError(t, err)
	require.Len(t, held, 1)
	require.Equal(t, servers[0].ID, held[0].ServerID)
	require.NoError(t, gate.Observe(t.Context(), servers[0], nil))
	queueRunnerEpisode(t, db, source, 2)
	require.NoError(t, service.Dispatch(t.Context(), clock.Add(2*time.Minute-time.Nanosecond)))
	mu.Lock()
	require.Equal(t, map[string]int{"healthy.invalid": 1}, sent)
	mu.Unlock()
	clock = clock.Add(2 * time.Minute)
	require.NoError(t, service.Dispatch(t.Context(), clock))
	require.NoError(t, service.Dispatch(t.Context(), clock.Add(time.Hour)))
	mu.Lock()
	require.Equal(t, map[string]int{"healthy.invalid": 2, "sick.invalid": 1}, sent)
	mu.Unlock()
	held, err = db.HeldRefreshes(t.Context())
	require.NoError(t, err)
	require.Empty(t, held)
}

func TestRunnerRechecksHeldAnchorWithoutNewEvents(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		db, source := runnerStore(t)
		var present atomic.Bool
		var sent atomic.Int64
		transport := dispatchTransport(func(*http.Request) (*http.Response, error) {
			sent.Add(1)
			return &http.Response{StatusCode: 202, Body: http.NoBody}, nil
		})
		gate := health.New(db, "/anchor", zerolog.Nop(), transport, health.WithStat(func(string) (os.FileInfo, error) {
			if !present.Load() {
				return nil, os.ErrNotExist
			}
			return nil, nil
		}))
		queueRunnerEpisode(t, db, source, 1)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		service := dispatch.New(db, 2*time.Minute, zerolog.Nop(), transport, dispatch.WithAvailability(gate))
		done := make(chan error, 1)
		go func() { done <- service.Run(ctx) }()
		synctest.Wait()
		time.Sleep(2 * time.Minute)
		synctest.Wait()
		require.Zero(t, sent.Load())
		held, err := db.HeldRefreshes(t.Context())
		require.NoError(t, err)
		require.Len(t, held, 1)
		present.Store(true)
		time.Sleep(30 * time.Second)
		synctest.Wait()
		require.EqualValues(t, 1, sent.Load(), "a held folder recovers on the 30-second check without new source activity")
		time.Sleep(10 * time.Minute)
		synctest.Wait()
		require.EqualValues(t, 1, sent.Load())
		cancel()
		synctest.Wait()
		require.NoError(t, <-done)
	})
}

func TestCancelledHeldAttemptRemainsDurable(t *testing.T) {
	db, source := runnerStore(t)
	var present atomic.Bool
	var accepted atomic.Int64
	started := make(chan struct{})
	transport := dispatchTransport(func(r *http.Request) (*http.Response, error) {
		close(started)
		<-r.Context().Done()
		return nil, r.Context().Err()
	})
	stat := func(string) (os.FileInfo, error) {
		if !present.Load() {
			return nil, os.ErrNotExist
		}
		return nil, nil
	}
	gate := health.New(db, "/anchor", zerolog.Nop(), transport, health.WithStat(stat))
	queueRunnerEpisode(t, db, source, 1)
	service := dispatch.New(db, 2*time.Minute, zerolog.Nop(), transport, dispatch.WithAvailability(gate))
	now := time.Now().Add(3 * time.Minute)
	require.NoError(t, service.Dispatch(t.Context(), now))
	present.Store(true)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- service.Dispatch(ctx, now) }()
	<-started
	cancel()
	require.Error(t, <-done)
	held, err := db.HeldRefreshes(t.Context())
	require.NoError(t, err)
	require.Len(t, held, 1, "shutdown must not lose a held attempt that never completed")
	transport = dispatchTransport(func(*http.Request) (*http.Response, error) {
		accepted.Add(1)
		return &http.Response{StatusCode: 202, Body: http.NoBody}, nil
	})
	gate = health.New(db, "/anchor", zerolog.Nop(), transport, health.WithStat(stat))
	service = dispatch.New(db, 2*time.Minute, zerolog.Nop(), transport, dispatch.WithAvailability(gate))
	require.NoError(t, service.Dispatch(t.Context(), now))
	require.EqualValues(t, 1, accepted.Load())
}
