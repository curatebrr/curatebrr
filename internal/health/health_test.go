// SPDX-License-Identifier: GPL-2.0-or-later

package health_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/health"
	"github.com/curatebrr/curatebrr/internal/plex"
	"github.com/curatebrr/curatebrr/internal/silo"
	"github.com/curatebrr/curatebrr/internal/store"
)

type clock struct {
	mu     sync.Mutex
	now    time.Time
	timers []timer
}
type timer struct {
	at time.Time
	ch chan time.Time
}

func newClock() *clock          { return &clock{now: time.Date(2026, 11, 5, 12, 0, 0, 0, time.UTC)} }
func (c *clock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.now }
func (c *clock) After(d time.Duration) <-chan time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	ch := make(chan time.Time, 1)
	c.timers = append(c.timers, timer{c.now.Add(d), ch})
	return ch
}
func (c *clock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
	var pending []timer
	for _, t := range c.timers {
		if !t.at.After(c.now) {
			t.ch <- c.now
		} else {
			pending = append(pending, t)
		}
	}
	c.timers = pending
}
func (c *clock) waiting() bool { c.mu.Lock(); defer c.mu.Unlock(); return len(c.timers) > 0 }

type memoryStore struct {
	mu          sync.Mutex
	connections []store.Connection
	states      map[string]store.ServerHealth
	deliveries  map[string][]store.OutageDelivery
	held        []store.HeldRefresh
	saveErr     error
	saves       int
}

func (m *memoryStore) Runtime(ctx context.Context) (store.Runtime, error) {
	providers := groups.Providers{Anchor: true}
	settings := groups.Existing(providers)
	inventory := map[string]groups.Connection{"source": {Kind: "radarr"}}
	settings.Connections["source"] = groups.Uses{Refreshes: true}
	connections, err := m.Connections(ctx)
	if err != nil {
		return store.Runtime{}, err
	}
	for _, c := range connections {
		inventory[c.ID] = groups.Connection{Kind: c.Kind, Selected: true}
		settings.Connections[c.ID] = groups.Uses{Refreshes: true}
	}
	return store.Runtime{Resolution: settings.Resolve(inventory, providers)}, nil
}

func newStore() (*memoryStore, store.Connection) {
	c := store.Connection{ID: "silo", Kind: "silo", Name: "Silo", URL: "http://silo.invalid", Revision: "one"}
	return &memoryStore{connections: []store.Connection{c}, states: make(map[string]store.ServerHealth), deliveries: make(map[string][]store.OutageDelivery)}, c
}
func (m *memoryStore) Connections(context.Context) ([]store.Connection, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]store.Connection(nil), m.connections...), nil
}
func (m *memoryStore) ConnectionWithCredential(_ context.Context, id string) (store.Connection, string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, c := range m.connections {
		if c.ID == id {
			return c, "", nil
		}
	}
	return store.Connection{}, "", store.ErrConnectionNotFound
}
func (m *memoryStore) ServerHealth(_ context.Context, id string) (store.ServerHealth, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := m.states[id]
	s.ConnectionID = id
	s.PendingRecovered = ""
	for _, d := range m.deliveries[id] {
		if d.Recovered {
			s.PendingRecovered = d.OutageID
			break
		}
	}
	return s, nil
}
func (*memoryStore) RecordAccount(context.Context, store.Connection, store.Account) error { return nil }

func (m *memoryStore) SaveServerHealth(_ context.Context, c store.Connection, s store.ServerHealth) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.saveErr != nil {
		return m.saveErr
	}
	for _, current := range m.connections {
		if current.ID == c.ID && current.Revision == c.Revision {
			previous := m.states[c.ID]
			if s.OutageID == "" && previous.OutageID != "" {
				var retained []store.OutageDelivery
				for _, d := range m.deliveries[c.ID] {
					if d.DownDelivered {
						if !d.Recovered {
							d.Recovered = true
							d.RetryDelay, d.RetryAt = 0, time.Time{}
						}
						retained = append(retained, d)
					}
				}
				m.deliveries[c.ID] = retained
			}
			m.states[c.ID] = s
			m.saves++
			return nil
		}
	}
	return store.ErrConnectionChanged
}
func (m *memoryStore) OutageDeliveries(_ context.Context, c store.Connection, downID string) ([]store.OutageDelivery, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.saveErr != nil {
		return nil, m.saveErr
	}
	var retained []store.OutageDelivery
	for _, target := range m.connections {
		if target.Kind != "discord" {
			continue
		}
		found := false
		for _, d := range m.deliveries[c.ID] {
			if d.DestinationID == target.ID && d.DestinationRevision == target.Revision {
				retained = append(retained, d)
				found = found || d.OutageID == downID
			}
		}
		if downID != "" && !found {
			retained = append(retained, store.OutageDelivery{OutageID: downID, DestinationID: target.ID, DestinationRevision: target.Revision})
		}
	}
	m.deliveries[c.ID] = retained
	var pending []store.OutageDelivery
	for _, d := range retained {
		if d.Recovered {
			pending = append(pending, d)
		}
	}
	for _, d := range retained {
		if !d.Recovered && !d.DownDelivered && d.OutageID == downID {
			pending = append(pending, d)
		}
	}
	return pending, nil
}
func (m *memoryStore) SaveOutageDelivery(_ context.Context, c store.Connection, delivery store.OutageDelivery) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.saveErr != nil {
		return m.saveErr
	}
	for i, d := range m.deliveries[c.ID] {
		if d.OutageID != delivery.OutageID || d.DestinationID != delivery.DestinationID {
			continue
		}
		if delivery.Recovered && delivery.RecoveredDelivered {
			m.deliveries[c.ID] = append(m.deliveries[c.ID][:i], m.deliveries[c.ID][i+1:]...)
		} else {
			m.deliveries[c.ID][i] = delivery
			h := m.states[c.ID]
			if delivery.DownDelivered && h.OutageID == delivery.OutageID {
				h.DownEmitted = true
				m.states[c.ID] = h
			}
		}
		break
	}
	return nil
}
func (m *memoryStore) HeldRefreshes(context.Context) ([]store.HeldRefresh, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]store.HeldRefresh(nil), m.held...), nil
}
func (m *memoryStore) state(id string) store.ServerHealth {
	s, _ := m.ServerHealth(context.Background(), id)
	return s
}

type transport func(*http.Request) (*http.Response, error)

func (f transport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func present(string) (os.FileInfo, error)                             { return nil, nil }

func TestDisabledAnchorSkipsStatAndHonorsCancellation(t *testing.T) {
	db, c := newStore()
	var calls atomic.Int32
	s := health.New(db, "", zerolog.Nop(), nil, health.WithStat(func(string) (os.FileInfo, error) {
		calls.Add(1)
		return nil, os.ErrNotExist
	}))
	available, err := s.AnchorState(t.Context())
	require.NoError(t, err)
	require.True(t, available)
	require.NoError(t, s.Observe(t.Context(), c, nil))
	available, err = s.Available(t.Context(), c)
	require.NoError(t, err)
	require.True(t, available)

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	available, err = s.AnchorState(ctx)
	require.ErrorIs(t, err, context.Canceled)
	require.False(t, available)
	require.Zero(t, calls.Load())
}

func TestAnchorTimeoutBoundsStuckStatAcrossCallers(t *testing.T) {
	db, c := newStore()
	clock := newClock()
	started, release := make(chan struct{}), make(chan struct{})
	defer close(release)
	var calls atomic.Int32
	s := health.New(db, "/anchor", zerolog.Nop(), nil, health.WithClock(clock), health.WithStat(func(string) (os.FileInfo, error) {
		if calls.Add(1) == 1 {
			close(started)
		}
		<-release
		return nil, nil
	}))
	done := make(chan bool, 1)
	go func() { available, _ := s.Available(t.Context(), c); done <- available }()
	<-started
	require.Eventually(t, clock.waiting, time.Second, time.Millisecond)
	clock.advance(5 * time.Second)
	select {
	case available := <-done:
		require.False(t, available)
	case <-time.After(time.Second):
		t.Fatal("anchor timeout did not return")
	}
	for range 50 {
		ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
		available, err := s.Available(ctx, c)
		cancel()
		require.NoError(t, err)
		require.False(t, available)
	}
	require.EqualValues(t, 1, calls.Load(), "a hung FUSE stat must not accumulate goroutines")
}

func TestCancelledAnchorCheckCannotReuseOldSuccess(t *testing.T) {
	db, c := newStore()
	started, release, finished := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	s := health.New(db, "/anchor", zerolog.Nop(), nil, health.WithStat(func(string) (os.FileInfo, error) {
		if calls.Add(1) == 1 {
			close(started)
			<-release
			close(finished)
			return nil, nil
		}
		return nil, os.ErrNotExist
	}))
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { _, err := s.Available(ctx, c); done <- err }()
	<-started
	cancel()
	select {
	case err := <-done:
		require.ErrorIs(t, err, context.Canceled)
	case <-time.After(time.Second):
		t.Fatal("cancellation waited for FUSE")
	}
	close(release)
	<-finished
	available, err := s.Available(t.Context(), c)
	require.NoError(t, err)
	require.False(t, available, "a completion from a cancelled check cannot permit a refresh")
}

func TestOnlyReachabilityFailuresMakeServerUnhealthy(t *testing.T) {
	for _, tc := range []struct {
		name  string
		err   error
		fails bool
	}{
		{"transport", &silo.Error{Kind: silo.ErrUnreachable}, true},
		{"timeout", context.DeadlineExceeded, true},
		{"silo500", &silo.Error{Kind: silo.ErrResponse, StatusCode: 500}, true},
		{"plex503", &plex.Error{Kind: plex.ErrUnreachable, StatusCode: 503}, true},
		{"missingPath", &silo.Error{Kind: silo.ErrPathNotFound, StatusCode: 400}, false},
		{"unauthorized", &silo.Error{Kind: silo.ErrUnauthorized, StatusCode: 401}, false},
		{"missingTitle", &plex.Error{Kind: plex.ErrNotFound, StatusCode: 404}, false},
		{"invalidBody", &silo.Error{Kind: silo.ErrResponse, StatusCode: 200}, false},
		{"cancelled", context.Canceled, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, c := newStore()
			s := health.New(db, "/anchor", zerolog.Nop(), nil, health.WithStat(present))
			for i := range 3 {
				require.NoError(t, s.Observe(t.Context(), c, tc.err))
				require.Equal(t, tc.fails && i == 2, db.state(c.ID).Unhealthy)
			}
			require.NoError(t, s.Observe(t.Context(), c, nil))
			require.False(t, db.state(c.ID).Unhealthy)
			require.Zero(t, db.state(c.ID).Failures)
		})
	}
}

func TestTwoHourOutageWithShortFlapsAndRestartSendsOneDownAndRecovery(t *testing.T) {
	db, c := newStore()
	clock := newClock()
	db.connections = append(db.connections, store.Connection{ID: "discord", Kind: "discord", URL: "http://discord.invalid"})
	missing := true
	var messages []string
	var outageID string
	post := transport(func(r *http.Request) (*http.Response, error) {
		if r.Method == http.MethodGet {
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"server_version":"1353"}`))}, nil
		}
		body, err := io.ReadAll(r.Body)
		require.NoError(t, err)
		state := db.state(c.ID)
		if strings.Contains(string(body), "down") {
			assert.False(t, state.DownEmitted, "Down is delivered only after a successful POST")
			require.NotEmpty(t, state.OutageID)
			outageID = state.OutageID
		}
		messages = append(messages, string(body))
		return &http.Response{StatusCode: 204, Body: io.NopCloser(strings.NewReader(""))}, nil
	})
	makeService := func() *health.Service {
		return health.New(db, "/anchor", zerolog.Nop(), post, health.WithClock(clock), health.WithStat(func(string) (os.FileInfo, error) {
			if missing {
				return nil, os.ErrNotExist
			}
			return nil, nil
		}))
	}
	s := makeService()
	available, err := s.Available(t.Context(), c)
	require.NoError(t, err)
	require.False(t, available)
	for i := range 3 {
		clock.advance(30 * time.Minute)
		missing = false
		available, err = s.Available(t.Context(), c)
		require.NoError(t, err)
		require.True(t, available, "refresh resumes before the recovery announcement")
		clock.advance(45 * time.Second)
		missing = true
		available, err = s.Available(t.Context(), c)
		require.NoError(t, err)
		require.False(t, available)
		require.Equal(t, outageID, db.state(c.ID).OutageID)
		if i == 1 {
			s = makeService()
		}
	}
	clock.advance(30*time.Minute - 135*time.Second)
	missing = false
	available, err = s.Available(t.Context(), c)
	require.NoError(t, err)
	require.True(t, available)
	require.Len(t, messages, 1)
	clock.advance(119 * time.Second)
	require.NoError(t, s.Check(t.Context()))
	require.Len(t, messages, 1)
	clock.advance(time.Second)
	require.NoError(t, s.Check(t.Context()))
	require.Len(t, messages, 2)
	assert.Contains(t, messages[0], "down")
	assert.Contains(t, messages[1], "recovered")
	assert.Empty(t, db.state(c.ID).OutageID)
}

func TestFailedDownIsRetriedOnHealthTickBeforeOneRecovery(t *testing.T) {
	db, c := newStore()
	clock := newClock()
	db.connections = append(db.connections, store.Connection{ID: "discord", Kind: "discord", URL: "http://discord.invalid"})
	missing := true
	attempts := 0
	var messages []string
	post := transport(func(r *http.Request) (*http.Response, error) {
		if r.Method == http.MethodGet {
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"server_version":"1353"}`))}, nil
		}
		attempts++
		if attempts == 1 {
			return &http.Response{StatusCode: 503, Body: http.NoBody}, nil
		}
		body, err := io.ReadAll(r.Body)
		require.NoError(t, err)
		messages = append(messages, string(body))
		return &http.Response{StatusCode: 204, Body: http.NoBody}, nil
	})
	makeService := func() *health.Service {
		return health.New(db, "/anchor", zerolog.Nop(), post, health.WithClock(clock), health.WithStat(func(string) (os.FileInfo, error) {
			if missing {
				return nil, os.ErrNotExist
			}
			return nil, nil
		}))
	}
	s := makeService()
	available, err := s.Available(t.Context(), c)
	require.NoError(t, err)
	require.False(t, available)
	require.False(t, db.state(c.ID).DownEmitted, "a failed POST must remain retryable after restart")
	require.Empty(t, messages)
	outageID := db.state(c.ID).OutageID
	s = makeService()
	clock.advance(30 * time.Second)
	require.NoError(t, s.Check(t.Context()))
	require.True(t, db.state(c.ID).DownEmitted)
	require.Equal(t, outageID, db.state(c.ID).OutageID)
	require.Len(t, messages, 1)
	require.Contains(t, messages[0], "down")
	for range 3 {
		clock.advance(30 * time.Second)
		require.NoError(t, s.Check(t.Context()))
	}
	require.Equal(t, 2, attempts)
	missing = false
	require.NoError(t, s.Check(t.Context()))
	clock.advance(2 * time.Minute)
	require.NoError(t, s.Check(t.Context()))
	require.NoError(t, s.Check(t.Context()))
	require.Len(t, messages, 2)
	require.Contains(t, messages[1], "recovered")
	require.Equal(t, 3, attempts)
}

func TestPendingRecoveredIsPresentedDuringANewerOutage(t *testing.T) {
	db, c := newStore()
	clock := newClock()
	db.connections = append(db.connections, store.Connection{ID: "discord", Kind: "discord", URL: "http://discord.invalid"})
	missing, failRecovery, failDown := true, true, false
	attempts := 0
	var acknowledged []string
	post := transport(func(r *http.Request) (*http.Response, error) {
		attempts++
		body, err := io.ReadAll(r.Body)
		require.NoError(t, err)
		if (strings.Contains(string(body), "recovered") && failRecovery) || (strings.Contains(string(body), "down") && failDown) {
			return &http.Response{StatusCode: 503, Body: http.NoBody}, nil
		}
		acknowledged = append(acknowledged, string(body))
		return &http.Response{StatusCode: 204, Body: http.NoBody}, nil
	})
	s := health.New(db, "/anchor", zerolog.Nop(), post, health.WithClock(clock), health.WithStat(func(string) (os.FileInfo, error) {
		if missing {
			return nil, os.ErrNotExist
		}
		return nil, nil
	}))
	_, err := s.Available(t.Context(), c)
	require.NoError(t, err)
	first := db.state(c.ID).OutageID
	missing = false
	_, err = s.Available(t.Context(), c)
	require.NoError(t, err)
	clock.advance(2 * time.Minute)
	_, err = s.Available(t.Context(), c)
	require.NoError(t, err)
	require.Equal(t, first, db.state(c.ID).PendingRecovered)
	require.Equal(t, 2, attempts)
	missing, failRecovery, failDown = true, false, true
	clock.advance(30 * time.Second)
	available, err := s.Available(t.Context(), c)
	require.NoError(t, err)
	require.False(t, available)
	require.Equal(t, 4, attempts, "the retained Recovered and newer Down each get an independent attempt")
	require.Len(t, acknowledged, 2, "a newer Down failure must not starve the pending Recovered")
	require.Contains(t, acknowledged[1], "recovered")
	second := db.state(c.ID).OutageID
	require.NotEmpty(t, second)
	require.NotEqual(t, first, second)
	require.False(t, db.state(c.ID).DownEmitted)
	require.Empty(t, db.state(c.ID).PendingRecovered)
	failDown = false
	clock.advance(30 * time.Second)
	_, err = s.Available(t.Context(), c)
	require.NoError(t, err)
	require.Equal(t, second, db.state(c.ID).OutageID)
	require.True(t, db.state(c.ID).DownEmitted)
	missing = false
	_, err = s.Available(t.Context(), c)
	require.NoError(t, err)
	clock.advance(2 * time.Minute)
	_, err = s.Available(t.Context(), c)
	require.NoError(t, err)
	require.Equal(t, 6, attempts)
	require.Len(t, acknowledged, 4)
	require.Contains(t, acknowledged[2], "down")
	require.Contains(t, acknowledged[3], "recovered")
}

func TestOutageWithoutDeliveredDownEndsWithoutRecoveryMessage(t *testing.T) {
	db, c := newStore()
	clock := newClock()
	db.connections = append(db.connections, store.Connection{ID: "discord", Kind: "discord", URL: "http://discord.invalid"})
	missing := true
	var posts []string
	s := health.New(db, "/anchor", zerolog.Nop(), transport(func(r *http.Request) (*http.Response, error) {
		body, err := io.ReadAll(r.Body)
		require.NoError(t, err)
		posts = append(posts, string(body))
		return &http.Response{StatusCode: 503, Body: http.NoBody}, nil
	}), health.WithClock(clock), health.WithStat(func(string) (os.FileInfo, error) {
		if missing {
			return nil, os.ErrNotExist
		}
		return nil, nil
	}))
	_, err := s.Available(t.Context(), c)
	require.NoError(t, err)
	missing = false
	_, err = s.Available(t.Context(), c)
	require.NoError(t, err)
	clock.advance(2 * time.Minute)
	_, err = s.Available(t.Context(), c)
	require.NoError(t, err)
	require.Len(t, posts, 1, "an outage without a delivered Down has no Recovered")
	require.Contains(t, posts[0], "down")
	require.Empty(t, db.state(c.ID).OutageID)
}

func TestConcurrentDownAttemptsPersistOnlyAfterDeliveryAndKeepPeersIndependent(t *testing.T) {
	db, c := newStore()
	peer := c
	peer.ID = "peer"
	db.connections = append(db.connections, peer, store.Connection{ID: "discord", Kind: "discord", URL: "http://discord.invalid"})
	started, release := make(chan struct{}), make(chan struct{})
	releasePost := sync.OnceFunc(func() { close(release) })
	defer releasePost()
	var posts atomic.Int32
	s := health.New(db, "/anchor", zerolog.Nop(), transport(func(_ *http.Request) (*http.Response, error) {
		if posts.Add(1) == 1 {
			close(started)
		}
		<-release
		return &http.Response{StatusCode: 204, Body: http.NoBody}, nil
	}), health.WithStat(func(string) (os.FileInfo, error) { return nil, os.ErrNotExist }))
	var callers sync.WaitGroup
	results := make(chan error, 10)
	for range 10 {
		callers.Go(func() { _, err := s.Available(t.Context(), c); results <- err })
	}
	<-started
	require.False(t, db.state(c.ID).DownEmitted)
	peerDone := make(chan error, 1)
	go func() { peerDone <- s.Observe(t.Context(), peer, nil) }()
	// This peer also has a missing anchor, so its own notification may wait on
	// Discord. Its health state must still be saved independently.
	require.Eventually(t, func() bool { return db.state(peer.ID).OutageID != "" }, time.Second, time.Millisecond)
	releasePost()
	callers.Wait()
	close(results)
	for err := range results {
		require.NoError(t, err)
	}
	require.NoError(t, <-peerDone)
	require.True(t, db.state(c.ID).DownEmitted)
	require.EqualValues(t, 2, posts.Load(), "one Down for each media server")
}

func TestSlowDownPostCannotDelayAvailabilityPastItsAnchorObservation(t *testing.T) {
	db, c := newStore()
	db.connections = append(db.connections, store.Connection{ID: "discord", Kind: "discord", URL: "http://discord.invalid"})
	var missing atomic.Bool
	missing.Store(true)
	started, release := make(chan struct{}), make(chan struct{})
	releasePost := sync.OnceFunc(func() { close(release) })
	defer releasePost()
	var posts atomic.Int32
	s := health.New(db, "/anchor", zerolog.Nop(), transport(func(_ *http.Request) (*http.Response, error) {
		if posts.Add(1) == 1 {
			close(started)
		}
		<-release
		return &http.Response{StatusCode: http.StatusNoContent, Body: http.NoBody}, nil
	}), health.WithStat(func(string) (os.FileInfo, error) {
		if missing.Load() {
			return nil, os.ErrNotExist
		}
		return nil, nil
	}))
	type availability struct {
		available bool
		err       error
	}
	first := make(chan availability, 1)
	go func() { available, err := s.Available(t.Context(), c); first <- availability{available, err} }()
	<-started
	check := func() availability {
		done := make(chan availability, 1)
		go func() { available, err := s.Available(t.Context(), c); done <- availability{available, err} }()
		select {
		case result := <-done:
			return result
		case <-time.After(time.Second):
			t.Fatal("availability waited on Discord after observing the anchor; that observation can become stale")
			return availability{}
		}
	}
	missing.Store(false)
	result := check()
	require.NoError(t, result.err)
	require.True(t, result.available)
	// The mount disappears again while the original Down POST still waits.
	// A caller must check that state immediately, rather than queue behind POST.
	missing.Store(true)
	result = check()
	require.NoError(t, result.err)
	require.False(t, result.available)
	require.False(t, db.state(c.ID).DownEmitted)
	require.EqualValues(t, 1, posts.Load(), "pending Down attempts cannot be mistaken for successful delivery")
	releasePost()
	result = <-first
	require.NoError(t, result.err)
	require.False(t, result.available)
	require.True(t, db.state(c.ID).DownEmitted)
}

func TestRecoveryWaitsForInFlightDownDelivery(t *testing.T) {
	db, c := newStore()
	clock := newClock()
	db.connections = append(db.connections, store.Connection{ID: "discord", Kind: "discord", URL: "http://discord.invalid"})
	var missing atomic.Bool
	missing.Store(true)
	started, release := make(chan struct{}), make(chan struct{})
	releasePost := sync.OnceFunc(func() { close(release) })
	defer releasePost()
	var posts atomic.Int32
	s := health.New(db, "/anchor", zerolog.Nop(), transport(func(_ *http.Request) (*http.Response, error) {
		if posts.Add(1) == 1 {
			close(started)
			<-release
		}
		return &http.Response{StatusCode: http.StatusNoContent, Body: http.NoBody}, nil
	}), health.WithClock(clock), health.WithStat(func(string) (os.FileInfo, error) {
		if missing.Load() {
			return nil, os.ErrNotExist
		}
		return nil, nil
	}))
	first := make(chan error, 1)
	go func() { _, err := s.Available(t.Context(), c); first <- err }()
	<-started
	outageID := db.state(c.ID).OutageID
	missing.Store(false)
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	available, err := s.Available(ctx, c)
	require.NoError(t, err, "a pending Down POST must not block recovery observations")
	require.True(t, available)
	clock.advance(2 * time.Minute)
	available, err = s.Available(ctx, c)
	require.NoError(t, err)
	require.True(t, available)
	require.Equal(t, outageID, db.state(c.ID).OutageID, "pending delivery keeps the outage available for its receipt")
	require.EqualValues(t, 1, posts.Load(), "Recovered must wait until Down is delivered")
	releasePost()
	require.NoError(t, <-first)
	require.True(t, db.state(c.ID).DownEmitted)
	_, err = s.Available(t.Context(), c)
	require.NoError(t, err)
	require.EqualValues(t, 2, posts.Load())
	require.Empty(t, db.state(c.ID).OutageID)
}

func TestRecoveryPostRechecksAnchorBeforeAllowingRefresh(t *testing.T) {
	for _, status := range []int{http.StatusNoContent, http.StatusServiceUnavailable} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			db, c := newStore()
			clock := newClock()
			db.connections = append(db.connections, store.Connection{ID: "discord", Kind: "discord", URL: "http://discord.invalid"})
			var missing atomic.Bool
			missing.Store(true)
			started, release := make(chan struct{}), make(chan struct{})
			releasePost := sync.OnceFunc(func() { close(release) })
			defer releasePost()
			var posts atomic.Int32
			s := health.New(db, "/anchor", zerolog.Nop(), transport(func(r *http.Request) (*http.Response, error) {
				posts.Add(1)
				body, err := io.ReadAll(r.Body)
				if err != nil {
					return nil, err
				}
				if strings.Contains(string(body), "recovered") {
					close(started)
					<-release
					return &http.Response{StatusCode: status, Body: http.NoBody}, nil
				}
				return &http.Response{StatusCode: http.StatusNoContent, Body: http.NoBody}, nil
			}), health.WithClock(clock), health.WithStat(func(string) (os.FileInfo, error) {
				if missing.Load() {
					return nil, os.ErrNotExist
				}
				return nil, nil
			}))
			available, err := s.Available(t.Context(), c)
			require.NoError(t, err)
			require.False(t, available)
			outageID := db.state(c.ID).OutageID
			missing.Store(false)
			available, err = s.Available(t.Context(), c)
			require.NoError(t, err)
			require.True(t, available)
			clock.advance(2 * time.Minute)
			type availability struct {
				available bool
				err       error
			}
			done := make(chan availability, 1)
			go func() { available, err := s.Available(t.Context(), c); done <- availability{available, err} }()
			<-started
			missing.Store(true)
			releasePost()
			result := <-done
			require.NoError(t, result.err)
			require.False(t, result.available, "a mount lost during Recovered delivery must hold this refresh")
			require.NotEmpty(t, db.state(c.ID).OutageID)
			require.NotEqual(t, outageID, db.state(c.ID).OutageID)
			require.False(t, db.state(c.ID).DownEmitted)
			require.EqualValues(t, 2, posts.Load(), "the pending recovery attempt defers a new outage notification")
		})
	}
}

func TestHealthStorageFailuresReachCaller(t *testing.T) {
	db, c := newStore()
	failure := errors.New("storage unavailable")
	db.saveErr = failure
	s := health.New(db, "/anchor", zerolog.Nop(), nil, health.WithStat(present))
	require.ErrorIs(t, s.Observe(t.Context(), c, &silo.Error{Kind: silo.ErrUnreachable}), failure)
	_, err := s.Available(t.Context(), c)
	require.ErrorIs(t, err, failure)
}

func TestUnchangedAvailabilityDoesNotWakeDispatcher(t *testing.T) {
	db, c := newStore()
	s := health.New(db, "/anchor", zerolog.Nop(), nil, health.WithStat(present))
	for range 10 {
		available, err := s.Available(t.Context(), c)
		require.NoError(t, err)
		require.True(t, available)
	}
	require.Equal(t, 1, db.saves, "unchanged health writes would keep waking the dispatcher")
	for range 10 {
		require.NoError(t, s.Observe(t.Context(), c, nil))
	}
	require.Equal(t, 1, db.saves)
}

func TestSiloStartupStillProbesCapabilitiesAfterReachabilityRecovers(t *testing.T) {
	db, c := newStore()
	db.states[c.ID] = store.ServerHealth{ConnectionID: c.ID, Revision: c.Revision, Failures: 1}
	var requests []string
	s := health.New(db, "/anchor", zerolog.Nop(), transport(func(r *http.Request) (*http.Response, error) {
		requests = append(requests, r.URL.Path)
		body := `{"server_id":"test","server_version":"1353"}`
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
	}), health.WithStat(present))
	for range 3 {
		require.NoError(t, s.Check(t.Context()))
	}
	require.Equal(t, []string{"/api/v2/system/identity", "/api/v2/system/info"}, requests)
	require.Equal(t, "1353", db.state(c.ID).Build)
}

func TestRealRefreshProvesCapabilityWithoutInventingProbeScan(t *testing.T) {
	db, c := newStore()
	var requests []string
	s := health.New(db, "/anchor", zerolog.Nop(), transport(func(r *http.Request) (*http.Response, error) {
		requests = append(requests, r.Method+" "+r.URL.Path)
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"server_version":"1353"}`))}, nil
	}), health.WithStat(present))
	require.NoError(t, s.Probe(t.Context(), c, "token"))
	require.Equal(t, []string{"GET /api/v2/system/info"}, requests)
	h := db.state(c.ID)
	require.Equal(t, "1353", h.Build)
	require.Equal(t, "unproven", h.RefreshStatus)
	require.Equal(t, "unproven", h.ItemFilesStatus)
	require.NoError(t, s.RecordRefresh(t.Context(), c, &silo.Error{Kind: silo.ErrPathNotFound, StatusCode: 400}))
	h = db.state(c.ID)
	require.True(t, h.RefreshCapable)
	require.Equal(t, "proven", h.RefreshStatus)
	require.NoError(t, s.RecordRefresh(t.Context(), c, &silo.Error{Kind: silo.ErrMissingCapability, StatusCode: 405}))
	h = db.state(c.ID)
	require.False(t, h.RefreshCapable)
	require.Equal(t, "missing", h.RefreshStatus)
	require.False(t, h.Unhealthy)
}

func TestSuccessfulFilesReadPersistsProbeSample(t *testing.T) {
	db, c := newStore()
	var requests []string
	s := health.New(db, "/anchor", zerolog.Nop(), transport(func(r *http.Request) (*http.Response, error) {
		requests = append(requests, r.Method+" "+r.URL.Path)
		body := `{"type":"movie","versions":[{"file_path":"/Movies/Title/movie.mkv","file_size":123}]}`
		if r.URL.Path == "/api/v2/system/info" {
			body = `{"server_version":"1353"}`
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
	}), health.WithStat(present))
	files, err := s.Files(t.Context(), c, "movie-tmdb-530915")
	require.NoError(t, err)
	require.Equal(t, []silo.File{{Path: "/Movies/Title/movie.mkv", Size: 123}}, files)
	h := db.state(c.ID)
	require.Equal(t, "movie-tmdb-530915", h.ProbeTitleID)
	require.True(t, h.ItemFiles)
	require.Equal(t, "proven", h.ItemFilesStatus)
	require.NoError(t, s.Probe(t.Context(), c, "token"))
	require.Equal(t, []string{"GET /api/v2/catalog/items/movie-tmdb-530915", "GET /api/v2/system/info", "GET /api/v2/catalog/items/movie-tmdb-530915"}, requests)
}

func TestLateResultsCannotMutateReplacementConnection(t *testing.T) {
	db, c := newStore()
	s := health.New(db, "/anchor", zerolog.Nop(), nil, health.WithStat(present))
	db.connections[0].Revision = "replacement"
	err := s.RecordRefresh(t.Context(), c, nil)
	require.ErrorIs(t, err, store.ErrConnectionChanged)
	require.Empty(t, db.states)
}

func TestLocalValidationCannotRestoreUnreachableServer(t *testing.T) {
	db, c := newStore()
	s := health.New(db, "/anchor", zerolog.Nop(), nil, health.WithStat(present))
	for range 3 {
		require.NoError(t, s.Observe(t.Context(), c, &silo.Error{Kind: silo.ErrUnreachable}))
	}
	require.True(t, db.state(c.ID).Unhealthy)
	require.NoError(t, s.RecordRefresh(t.Context(), c, &silo.Error{Kind: silo.ErrLibraryRoot}))
	require.True(t, db.state(c.ID).Unhealthy, "a local refusal makes no successful server call")
	require.NoError(t, s.Observe(t.Context(), c, &silo.Error{Kind: silo.ErrNotFound, StatusCode: 404}))
	require.False(t, db.state(c.ID).Unhealthy, "an actual HTTP response proves reachability")
}

func TestEmptyOrVanishedProbeSampleBecomesUnproven(t *testing.T) {
	for _, tc := range []struct {
		name    string
		callErr error
		sample  string
	}{
		{"empty", nil, "movie-tmdb-530915"},
		{"vanished", &silo.Error{Kind: silo.ErrNotFound, StatusCode: 404}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, c := newStore()
			db.states[c.ID] = store.ServerHealth{ConnectionID: c.ID, Revision: c.Revision, ItemFiles: true, ItemFilesStatus: "proven", ProbeTitleID: "movie-tmdb-530915"}
			s := health.New(db, "/anchor", zerolog.Nop(), nil, health.WithStat(present))
			require.NoError(t, s.RecordProbe(t.Context(), c, silo.ProbeResult{Build: "1353"}, tc.callErr))
			h := db.state(c.ID)
			require.False(t, h.ItemFiles)
			require.Equal(t, "unproven", h.ItemFilesStatus)
			require.Equal(t, tc.sample, h.ProbeTitleID)
			require.Equal(t, "1353", h.Build)
			require.False(t, h.Unhealthy)
		})
	}
}

func TestMonitorKeepsThirtySecondCadenceWhileAnotherServerWaits(t *testing.T) {
	db, slow := newStore()
	clock := newClock()
	fast := slow
	fast.ID, fast.URL = "fast", "http://fast.invalid"
	db.connections = append(db.connections, fast)
	db.held = []store.HeldRefresh{{ServerID: slow.ID}, {ServerID: fast.ID}}
	var slowCalls, fastCalls atomic.Int32
	s := health.New(db, "/anchor", zerolog.Nop(), transport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host == "silo.invalid" {
			slowCalls.Add(1)
			<-r.Context().Done()
			return nil, r.Context().Err()
		}
		fastCalls.Add(1)
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"server_version":"1353"}`))}, nil
	}), health.WithClock(clock), health.WithStat(present))
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- s.Run(ctx) }()
	require.Eventually(t, func() bool { return fastCalls.Load() == 1 && db.state(fast.ID).Build == "1353" }, time.Second, time.Millisecond)
	require.Eventually(t, func() bool { return slowCalls.Load() == 1 }, time.Second, time.Millisecond)
	// Fast's worker clears its checking flag after its state is saved, so a
	// tick can land before fast is eligible again. Keep advancing until it reruns.
	require.Eventually(t, func() bool { clock.advance(30 * time.Second); return fastCalls.Load() >= 2 }, time.Second, time.Millisecond)
	require.EqualValues(t, 1, slowCalls.Load(), "monitoring never overlaps a server's unfinished check")
	cancel()
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(time.Second):
		t.Fatal("shutdown did not join monitor workers")
	}
}

func TestSiloRecoversWithUnavailableSample(t *testing.T) {
	db, c := newStore()
	db.states[c.ID] = store.ServerHealth{ConnectionID: c.ID, Revision: c.Revision, Unhealthy: true, Failures: 3, OutageID: "down", ProbeTitleID: "movie-tmdb-1", ItemFiles: true, ItemFilesStatus: "proven"}
	s := health.New(db, "/anchor", zerolog.Nop(), transport(func(r *http.Request) (*http.Response, error) {
		if strings.Contains(r.URL.Path, "/catalog/") {
			return &http.Response{StatusCode: 503, Body: http.NoBody}, nil
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"server_id":"test","server_version":"1353"}`))}, nil
	}), health.WithStat(present))
	require.NoError(t, s.Check(t.Context()))
	require.False(t, db.state(c.ID).Unhealthy)
	require.NoError(t, s.Check(t.Context()))
	h := db.state(c.ID)
	require.False(t, h.Unhealthy)
	require.Zero(t, h.Failures)
	require.False(t, h.ItemFiles)
	require.Equal(t, "unproven", h.ItemFilesStatus)
	require.Equal(t, "movie-tmdb-1", h.ProbeTitleID)
}
