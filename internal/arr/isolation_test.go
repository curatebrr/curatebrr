// SPDX-License-Identifier: GPL-2.0-or-later

package arr_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/arr"
	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
	"github.com/curatebrr/curatebrr/internal/store/storetest"
)

func TestStalledArrPollIsolation(t *testing.T) {
	const healthyKind, stalledKind = "radarr", "sonarr"
	for _, trigger := range []string{"timer", "nudge"} {
		for _, backfill := range []bool{false, true} {
			name := trigger + "/poll"
			if backfill {
				name = trigger + "/backfill"
			}
			t.Run(name, func(t *testing.T) {
				const hangGuard = 30 * time.Second
				var stalledReads, refreshes atomic.Int32
				var stalledBodyClosed atomic.Bool
				started := make(chan struct{}, 1)
				stalled := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					stalledReads.Add(1)
					// Flush valid headers, then hold the JSON body open until shutdown.
					// A header-only timeout would not release this read.
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusOK)
					assert.NoError(t, http.NewResponseController(w).Flush())
					select {
					case started <- struct{}{}:
					default:
					}
					<-r.Context().Done()
					stalledBodyClosed.Store(true)
				}))
				defer stalled.Close()
				var replay atomic.Int64
				initialRead := make(chan struct{}, 1)
				healthy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.Method != http.MethodGet {
						refreshes.Add(1)
					}
					var value any
					switch r.URL.Path {
					case "/api/v3/history/since":
						rows := make([]any, 0, 257)
						limit := replay.Load()
						for id := int64(1); id <= limit; id++ {
							rows = append(rows, history(healthyKind, id, "2026-11-04T10:00:00Z", "downloadFolderImported"))
						}
						if len(rows) != 0 {
							rows = append(rows, rows[0])
						}
						value = rows
						if limit == 0 {
							select {
							case initialRead <- struct{}{}:
							default:
							}
						}
					case "/api/v3/movie", "/api/v3/series", "/api/v3/episodefile":
						value = []any{}
					case "/api/v3/movie/7":
						value = movie()
					case "/api/v3/series/7":
						value = series()
					default:
						t.Errorf("unexpected request: %s", r.URL.Path)
						w.WriteHeader(http.StatusNotFound)
						return
					}
					err := json.NewEncoder(w).Encode(value)
					if !errors.Is(err, syscall.EPIPE) && !errors.Is(err, syscall.ECONNRESET) {
						assert.NoError(t, err)
					}
				}))
				defer healthy.Close()
				db, err := storetest.Open(t.Context(), filepath.Join(t.TempDir(), "arr.db"))
				require.NoError(t, err)
				defer func() { require.NoError(t, db.Close()) }()
				blocked, err := db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Requests: true, Refreshes: true}, Kind: stalledKind, URL: stalled.URL}, "secret")
				require.NoError(t, err)
				if !backfill {
					require.NoError(t, db.SaveArrPoll(t.Context(), blocked, time.Time{}, nil, nil, true))
				}
				connection, err := db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Requests: true, Refreshes: true}, Kind: healthyKind, URL: healthy.URL}, "secret")
				require.NoError(t, err)
				poller := arr.New(db, zerolog.Nop(), nil)
				require.NoError(t, poller.Poll(t.Context(), connection.ID))
				ctx, cancel := context.WithCancel(t.Context())
				pollDone := make(chan struct{})
				var pollErr error
				go func() {
					pollErr = poller.Poll(ctx, blocked.ID)
					close(pollDone)
				}()
				defer func() {
					cancel()
					select {
					case <-pollDone:
						require.Error(t, pollErr, "shutdown must cancel the stalled read")
					case <-time.After(hangGuard):
						t.Fatal("shutdown did not cancel the stalled read")
					}
				}()
				select {
				case <-started:
				case <-time.After(hangGuard):
					t.Fatal("stalled arr never received its first request")
				}
				ticks := make(chan time.Time)
				runDone := make(chan struct{})
				go func() { defer close(runDone); poller.Run(ctx, ticks) }()
				defer func() {
					cancel()
					select {
					case <-runDone:
						require.EqualValues(t, 1, stalledReads.Load(), "shutdown must leave only the original stalled read")
						require.Zero(t, refreshes.Load(), "polling and backfill send no refreshes")
					case <-time.After(hangGuard):
						t.Fatal("shutdown did not stop the scheduler")
					}
				}()
				select {
				case <-initialRead:
				case <-time.After(hangGuard):
					t.Fatal("stalled arr blocked the healthy startup poll")
				}
				// Startup captured an empty replay. Each round introduces new
				// history so only that round's trigger can satisfy the proof.
				// The last round always ticks, to prove the scheduler still
				// runs after the stalled nudges.
				for round, wantEvents := range []int64{256, 512, 513} {
					replay.Store(wantEvents)
					roundTrigger := trigger
					if round == 2 {
						roundTrigger = "timer"
					}
					if roundTrigger == "timer" {
						select {
						case ticks <- time.Now():
						case <-time.After(hangGuard):
							t.Fatal("stalled arr blocked the scheduler from accepting its tick")
						}
					} else {
						poller.Wake(connection.ID)
					}
					require.Eventually(t, func() bool {
						found, err := db.ArrHasHistoryID(t.Context(), connection.ID, wantEvents)
						return err == nil && found
					}, hangGuard, 5*time.Millisecond, "stalled arr blocked the healthy replay from reaching the event log")
					events, err := db.ArrEvents(t.Context(), connection.ID)
					require.NoError(t, err)
					require.Len(t, events, int(wantEvents), "entire replay must reach the event log")
					select {
					case <-pollDone:
						t.Fatalf("stalled poll returned before shutdown: %v", pollErr)
					default:
					}
					require.False(t, stalledBodyClosed.Load(), "healthy replay must finish while the stalled body is open")
					require.EqualValues(t, 1, stalledReads.Load(), "timer and repeated nudges must not overlap the stalled poll")
					if round < 2 {
						for range 100 {
							poller.Wake(blocked.ID)
						}
					}
				}
				require.Zero(t, refreshes.Load(), "polling and backfill send no refreshes")
			})
		}
	}
}
