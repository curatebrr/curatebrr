// SPDX-License-Identifier: GPL-2.0-or-later

package dispatch_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/dispatch"
	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
	"github.com/curatebrr/curatebrr/internal/store/storetest"
)

func TestRunnerWakesAtTrailingDeadlineAndStopsOnCancellation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		db, source := runnerStore(t)
		var sent []time.Time
		transport := dispatchTransport(func(request *http.Request) (*http.Response, error) {
			assert.Equal(t, http.MethodPost, request.Method)
			assert.Equal(t, "/api/v2/scan", request.URL.Path)
			var payload struct {
				Path string `json:"path"`
			}
			require.NoError(t, json.NewDecoder(request.Body).Decode(&payload))
			assert.Equal(t, "/TV/Show/Season 01", payload.Path)
			sent = append(sent, time.Now())
			return &http.Response{StatusCode: http.StatusAccepted, Body: io.NopCloser(strings.NewReader(""))}, nil
		})
		queueRunnerEpisode(t, db, source, 1)
		service := newDispatcher(t, db, 2*time.Minute, zerolog.Nop(), transport)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		done := make(chan error, 1)
		go func() { done <- service.Run(ctx) }()
		synctest.Wait()
		require.Empty(t, sent)
		time.Sleep(time.Minute)
		queueRunnerEpisode(t, db, source, 2)
		synctest.Wait()
		time.Sleep(2*time.Minute - time.Nanosecond)
		synctest.Wait()
		require.Empty(t, sent, "the committed activity must reset the timer")
		time.Sleep(time.Nanosecond)
		synctest.Wait()
		require.Equal(t, []time.Time{start.Add(3 * time.Minute)}, sent, "the real runner sends at the exact trailing deadline without polling delay")
		time.Sleep(10 * time.Minute)
		synctest.Wait()
		require.Len(t, sent, 1)
		cancel()
		synctest.Wait()
		require.NoError(t, <-done)
	})
}

func TestRunnerResumesDurableFolderWithoutNewActivity(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		db, source := runnerStore(t)
		queueRunnerEpisode(t, db, source, 1)
		<-db.RefreshChanges() // Restart has no in-memory wake-up from prior activity.
		var sent int
		transport := dispatchTransport(func(_ *http.Request) (*http.Response, error) {
			sent++
			return &http.Response{StatusCode: http.StatusAccepted, Body: io.NopCloser(strings.NewReader(""))}, nil
		})
		time.Sleep(2 * time.Minute)
		service := newDispatcher(t, db, 2*time.Minute, zerolog.Nop(), transport)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		done := make(chan error, 1)
		go func() { done <- service.Run(ctx) }()
		synctest.Wait()
		require.Equal(t, 1, sent, "startup must consume already-due durable work")
		cancel()
		synctest.Wait()
		require.NoError(t, <-done)
	})
}

func TestRunnerRecomputesEarlierDeadlineAfterSourceChange(t *testing.T) {
	for _, change := range []string{"replace", "delete"} {
		t.Run(change, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				start := time.Now()
				db, source := runnerStore(t)
				queueRunnerEpisode(t, db, source, 1)
				other, err := db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Refreshes: true}, Kind: "sonarr", URL: "http://other.invalid"}, "key")
				require.NoError(t, err)
				var sent []time.Time
				transport := dispatchTransport(func(_ *http.Request) (*http.Response, error) {
					sent = append(sent, time.Now())
					return &http.Response{StatusCode: http.StatusAccepted, Body: io.NopCloser(strings.NewReader(""))}, nil
				})
				service := newDispatcher(t, db, 2*time.Minute, zerolog.Nop(), transport)
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				done := make(chan error, 1)
				go func() { done <- service.Run(ctx) }()
				synctest.Wait()
				time.Sleep(time.Minute)
				queueRunnerEpisode(t, db, other, 1)
				synctest.Wait()
				time.Sleep(30 * time.Second)
				if change == "delete" {
					require.NoError(t, db.DeleteConnection(t.Context(), other.ID))
				} else {
					other.URL = "http://replaced.invalid"
					_, err := db.UpdateConnection(t.Context(), other, nil)
					require.NoError(t, err)
				}
				synctest.Wait()
				time.Sleep(30 * time.Second)
				synctest.Wait()
				require.Equal(t, []time.Time{start.Add(2 * time.Minute)}, sent, "removing newer source activity must restore the earlier source's deadline")
				cancel()
				synctest.Wait()
				require.NoError(t, <-done)
			})
		})
	}
}

func TestRunnerConsumesHTTPFailureAndStillHandlesLaterActivity(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		db, source := runnerStore(t)
		queueRunnerEpisode(t, db, source, 1)
		var calls int
		transport := dispatchTransport(func(_ *http.Request) (*http.Response, error) {
			calls++
			status, body := http.StatusAccepted, ""
			if calls == 1 {
				status, body = http.StatusBadRequest, `{"detail":"Path does not exist"}`
			}
			return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}, nil
		})
		var logs bytes.Buffer
		service := newDispatcher(t, db, 2*time.Minute, zerolog.New(&logs), transport)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		done := make(chan error, 1)
		go func() { done <- service.Run(ctx) }()
		synctest.Wait()
		time.Sleep(2 * time.Minute)
		synctest.Wait()
		require.Equal(t, 1, calls)
		require.NotZero(t, logs.Len(), "the failure is logged")
		require.NotContains(t, logs.String(), "silo-token")
		require.NotContains(t, logs.String(), "arr-token")
		time.Sleep(10 * time.Minute)
		synctest.Wait()
		require.Equal(t, 1, calls, "a failed fire-and-forget attempt must not become a retry loop")
		queueRunnerEpisode(t, db, source, 2)
		synctest.Wait()
		time.Sleep(2 * time.Minute)
		synctest.Wait()
		require.Equal(t, 2, calls, "HTTP failure must not stop future activity")
		cancel()
		synctest.Wait()
		require.NoError(t, <-done)
	})
}

func TestRunnerSurvivesStorageFailureAndDispatchesLaterFolder(t *testing.T) {
	for _, operation := range []string{"pending", "complete"} {
		t.Run(operation, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				db, source := runnerStore(t)
				queueRunnerEpisode(t, db, source, 1)
				failing := &failingRefreshStore{Store: db, operation: operation, failures: 1}
				var sent []string
				transport := dispatchTransport(func(request *http.Request) (*http.Response, error) {
					var payload struct {
						Path string `json:"path"`
					}
					if err := json.NewDecoder(request.Body).Decode(&payload); err != nil {
						return nil, err
					}
					sent = append(sent, payload.Path)
					return &http.Response{StatusCode: http.StatusAccepted, Body: io.NopCloser(strings.NewReader(""))}, nil
				})
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				done := make(chan error, 1)
				service := newDispatcher(t, failing, 2*time.Minute, zerolog.Nop(), transport)
				go func() { done <- service.Run(ctx) }()
				synctest.Wait()
				time.Sleep(3 * time.Minute)
				synctest.Wait()
				select {
				case err := <-done:
					t.Fatalf("storage failure stopped the dispatcher: %v", err)
				default:
				}
				pending, err := db.PendingRefreshes(t.Context())
				require.NoError(t, err)
				require.Empty(t, pending, "durable work must recover without new activity")
				saveDispatchEvent(t, db, source, 2, "downloadFolderImported", `{"data":{"importedPath":"/TV/Later/episode.mkv"}}`)
				synctest.Wait()
				time.Sleep(2 * time.Minute)
				synctest.Wait()
				require.Contains(t, sent, "/TV/Later", "later due folders must still dispatch")
				cancel()
				synctest.Wait()
				require.NoError(t, <-done)
			})
		})
	}
}

func TestRunnerPersistentStorageFailureDoesNotSpinAndStillCancels(t *testing.T) {
	for _, operation := range []string{"pending", "complete"} {
		t.Run(operation, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				db, source := runnerStore(t)
				queueRunnerEpisode(t, db, source, 1)
				<-db.RefreshChanges()
				time.Sleep(2 * time.Minute)
				// Enough failures that an immediate retry loop would exhaust them
				// before the fake clock can advance and send repeated HTTP calls.
				failing := &failingRefreshStore{Store: db, operation: operation, failures: 1000}
				var calls int
				transport := dispatchTransport(func(_ *http.Request) (*http.Response, error) {
					calls++
					return &http.Response{StatusCode: http.StatusAccepted, Body: io.NopCloser(strings.NewReader(""))}, nil
				})
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				done := make(chan error, 1)
				service := newDispatcher(t, failing, 2*time.Minute, zerolog.Nop(), transport)
				go func() { done <- service.Run(ctx) }()
				synctest.Wait()
				time.Sleep(100 * time.Millisecond)
				synctest.Wait()
				if operation == "pending" {
					require.Zero(t, calls, "persistent reads must not spin until the failure budget is exhausted")
				} else {
					require.Equal(t, 1, calls, "failed completion must not immediately repeat accepted HTTP calls")
				}
				select {
				case err := <-done:
					t.Fatalf("persistent storage failure stopped the dispatcher: %v", err)
				default:
				}
				cancel()
				synctest.Wait()
				require.NoError(t, <-done)
			})
		})
	}
}

type failingRefreshStore struct {
	*store.Store
	operation string
	failures  int
}

func (s *failingRefreshStore) PendingRefreshes(ctx context.Context) ([]store.PendingRefresh, error) {
	if s.operation == "pending" && s.failures > 0 {
		s.failures--
		return nil, errors.New("read pending refreshes failed")
	}
	return s.Store.PendingRefreshes(ctx)
}

func (s *failingRefreshStore) CompleteRefresh(ctx context.Context, rows []store.PendingRefresh, connections []store.Connection) error {
	if s.operation == "complete" && s.failures > 0 {
		s.failures--
		return errors.New("complete refresh failed")
	}
	return s.Store.CompleteRefresh(ctx, rows, connections)
}

type dispatchTransport func(*http.Request) (*http.Response, error)

func (f dispatchTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	return f(request)
}

func runnerStore(t *testing.T) (*store.Store, store.Connection) {
	t.Helper()
	db, err := storetest.Open(t.Context(), filepath.Join(t.TempDir(), "runner.db"))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	_, err = db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Refreshes: true}, Kind: "silo", URL: "http://silo.invalid", Libraries: []store.Library{{ID: "tv", Paths: []string{"/TV"}}}, SelectedLibraries: []string{"tv"}}, "silo-token")
	require.NoError(t, err)
	source, err := db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Refreshes: true}, Kind: "sonarr", URL: "http://sonarr.invalid"}, "arr-token")
	require.NoError(t, err)
	return db, source
}

func queueRunnerEpisode(t *testing.T, db *store.Store, source store.Connection, id int64) {
	t.Helper()
	event := store.ArrEvent{HistoryID: id, TitleID: 7, Type: "downloadFolderImported", Date: time.Now(),
		Payload: json.RawMessage(`{"data":{"importedPath":"/TV/Show/Season 01/episode.mkv"}}`)}
	require.NoError(t, db.SaveArrPoll(t.Context(), source, time.Now(), []store.ArrEvent{event}, nil, false))
}

// Existing dispatcher contracts run with reachable storage. Fault tests supply
// their own shared anchor and exercise the same production gate.
func newDispatcher(t *testing.T, db dispatch.Store, quiet time.Duration, log zerolog.Logger, transport http.RoundTripper) *dispatch.Service {
	t.Helper()
	anchor := filepath.Join(t.TempDir(), "mounted.bin")
	require.NoError(t, os.WriteFile(anchor, nil, 0o600))
	return dispatch.New(db, quiet, log, transport, dispatch.WithAnchorPath(anchor))
}
