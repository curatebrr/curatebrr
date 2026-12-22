// SPDX-License-Identifier: GPL-2.0-or-later

package arr_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/arr"
	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
)

func TestPollRequestDeadline(t *testing.T) {
	const timeout = 500 * time.Millisecond
	for _, tc := range []struct {
		name   string
		budget time.Duration
		want   time.Duration
	}{
		{"request timeout", time.Minute, timeout},
		{"earlier caller deadline", 250 * time.Millisecond, 125 * time.Millisecond},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				db := reviewStore(t)
				c, err := db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Requests: true}, Kind: "sonarr", URL: "https://sonarr.invalid"}, "key")
				require.NoError(t, err)
				var remaining time.Duration
				poller := arr.New(db, zerolog.Nop(), reviewTransport(func(r *http.Request) (*http.Response, error) {
					deadline, ok := r.Context().Deadline()
					require.True(t, ok)
					remaining = time.Until(deadline)
					return nil, context.Canceled
				}))
				require.Equal(t, 2*time.Minute, poller.SetRequestTimeoutForTest(timeout))
				ctx, cancel := context.WithTimeout(t.Context(), tc.budget)
				defer cancel()
				time.Sleep(125 * time.Millisecond)
				require.Error(t, poller.Poll(ctx, c.ID))
				require.Equal(t, tc.want, remaining)
			})
		})
	}
}

func TestBodyDeadlineReleasesArrAndPreservesOtherPolls(t *testing.T) {
	const timeout = 500 * time.Millisecond
	for _, kind := range []string{"radarr", "sonarr"} {
		for _, ready := range []bool{false, true} {
			name := kind + "/initial-import"
			if ready {
				name = kind + "/history"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				var stall atomic.Bool
				stall.Store(true)
				started := make(chan struct{}, 1)
				blocked := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if stall.Load() {
						w.Header().Set("Content-Type", "application/json")
						w.WriteHeader(http.StatusOK)
						_ = http.NewResponseController(w).Flush()
						started <- struct{}{}
						<-r.Context().Done()
						return
					}
					_, _ = w.Write([]byte(`[]`))
				}))
				defer blocked.Close()
				healthy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					_, _ = w.Write([]byte(`[]`))
				}))
				defer healthy.Close()
				db := reviewStore(t)
				c, err := db.CreateConnection(ctx, store.Connection{Uses: &groups.Uses{Requests: true, Refreshes: true}, Kind: kind, URL: blocked.URL}, "private-key")
				require.NoError(t, err)
				other, err := db.CreateConnection(ctx, store.Connection{Uses: &groups.Uses{Requests: true, Refreshes: true}, Kind: kind, URL: healthy.URL}, "private-key")
				require.NoError(t, err)
				if ready {
					require.NoError(t, db.SaveArrPoll(ctx, c, time.Now().UTC(), nil, nil, true))
				}
				deadlines := make(chan time.Time, 4)
				poller := arr.New(db, zerolog.Nop(), reviewTransport(func(r *http.Request) (*http.Response, error) {
					if r.URL.Host == blocked.Listener.Addr().String() {
						deadline, _ := r.Context().Deadline()
						deadlines <- deadline
					}
					return http.DefaultTransport.RoundTrip(r)
				}))
				require.Equal(t, 2*time.Minute, poller.SetRequestTimeoutForTest(timeout), "production requests default to two minutes")
				done := make(chan error, 1)
				go func() { done <- poller.Poll(ctx, c.ID) }()
				defer func() {
					cancel()
					require.Error(t, <-done, "the stalled poll must fail or be cancelled before cleanup completes")
				}()
				select {
				case <-started:
				case <-time.After(5 * time.Second):
					t.Fatal("arr never flushed its response headers")
				}
				deadline := <-deadlines
				require.False(t, deadline.IsZero(), "a body stalled after headers needs a per-request deadline")
				require.LessOrEqual(t, time.Until(deadline), timeout)
				healthyStarted := time.Now()
				require.NoError(t, poller.Poll(ctx, other.ID))
				require.Less(t, time.Since(healthyStarted), time.Second, "one hung arr cannot block another")
				select {
				case err := <-done:
					done <- err
					require.ErrorIs(t, err, arr.ErrTimeout)
				case <-time.After(time.Until(deadline) + 5*time.Second):
					t.Fatal("headers arrived, but the body outlived the request deadline")
				}
				require.WithinRange(t, time.Now(), deadline, deadline.Add(5*time.Second))
				status, err := db.Connection(ctx, c.ID)
				require.NoError(t, err)
				require.NotNil(t, status.Health)
				require.True(t, status.Health.Unhealthy)
				require.Equal(t, "arr request timed out", status.Health.LastError)
				stall.Store(false)
				require.NoError(t, poller.Poll(ctx, c.ID), "the next poll must acquire the released connection")
				status, err = db.Connection(ctx, c.ID)
				require.NoError(t, err)
				require.False(t, status.Health.Unhealthy)
				require.Empty(t, status.Health.LastError)
			})
		}
	}
}
