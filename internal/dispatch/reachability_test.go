// SPDX-License-Identifier: GPL-2.0-or-later

package dispatch_test

import (
	"context"
	"encoding/json"
	"maps"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/dispatch"
	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/health"
	"github.com/curatebrr/curatebrr/internal/store"
	"github.com/curatebrr/curatebrr/internal/store/storetest"
)

func TestUnreachableRefreshesAreHeldBeforeHealthThresholdAndResentOnce(t *testing.T) {
	for _, kind := range []string{"silo", "plex"} {
		for _, failure := range []string{"connection", "timeout", "503"} {
			t.Run(kind+"/"+failure, func(t *testing.T) {
				db, err := storetest.Open(t.Context(), filepath.Join(t.TempDir(), "unreachable.db"))
				require.NoError(t, err)
				defer func() { require.NoError(t, db.Close()) }()
				media, err := db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Refreshes: true}, Kind: kind, URL: "http://media.invalid",
					Libraries: []store.Library{{ID: "tv", Paths: []string{"/TV"}}}, SelectedLibraries: []string{"tv"}}, "token")
				require.NoError(t, err)
				source, err := db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Refreshes: true}, Kind: "sonarr", URL: "http://sonarr.invalid"}, "key")
				require.NoError(t, err)
				var recovered atomic.Bool
				var attempts, accepted atomic.Int32
				var mu sync.Mutex
				delivered := make(map[string]int)
				transport := dispatchTransport(func(r *http.Request) (*http.Response, error) {
					attempts.Add(1)
					if !recovered.Load() {
						switch failure {
						case "connection":
							return nil, &net.OpError{Op: "dial", Net: "tcp", Err: net.ErrClosed}
						case "timeout":
							return nil, context.DeadlineExceeded
						default:
							return &http.Response{StatusCode: http.StatusServiceUnavailable, Body: http.NoBody}, nil
						}
					}
					folder := r.URL.Query().Get("path")
					if kind == "silo" {
						var payload struct {
							Path string `json:"path"`
						}
						require.NoError(t, json.NewDecoder(r.Body).Decode(&payload))
						folder = payload.Path
					}
					mu.Lock()
					delivered[folder]++
					mu.Unlock()
					accepted.Add(1)
					return &http.Response{StatusCode: http.StatusAccepted, Body: http.NoBody}, nil
				})
				gate := health.New(db, "/anchor", zerolog.Nop(), transport, health.WithStat(func(string) (os.FileInfo, error) { return nil, nil }))
				service := dispatch.New(db, 2*time.Minute, zerolog.Nop(), transport, dispatch.WithAvailability(gate))
				queueRunnerEpisode(t, db, source, 1)
				now := time.Now().Add(3 * time.Minute)
				require.Error(t, service.Dispatch(t.Context(), now))
				held, err := db.HeldRefreshes(t.Context())
				require.NoError(t, err)
				require.Len(t, held, 1, "the first failed refresh must survive before the three-failure threshold")
				h, err := db.ServerHealth(t.Context(), media.ID)
				require.NoError(t, err)
				require.Equal(t, 1, h.Failures)
				require.False(t, h.Unhealthy)
				// Another folder becomes due before the threshold. The older held
				// folder also fails its resend; neither delivery may be discarded.
				saveDispatchEvent(t, db, source, 2, "downloadFolderImported", `{"data":{"importedPath":"/TV/Other/episode.mkv"}}`)
				require.Error(t, service.Dispatch(t.Context(), now))
				held, err = db.HeldRefreshes(t.Context())
				require.NoError(t, err)
				require.Len(t, held, 2)
				require.EqualValues(t, 3, attempts.Load(), "both fresh sends and the held resend count toward health")
				h, err = db.ServerHealth(t.Context(), media.ID)
				require.NoError(t, err)
				require.Equal(t, 3, h.Failures)
				require.True(t, h.Unhealthy)
				recovered.Store(true)
				require.NoError(t, gate.Observe(t.Context(), media, nil))
				require.NoError(t, service.Dispatch(t.Context(), now.Add(30*time.Second)))
				require.NoError(t, service.Dispatch(t.Context(), now.Add(time.Hour)))
				require.EqualValues(t, 2, accepted.Load(), "each held folder is delivered once after recovery")
				mu.Lock()
				require.Equal(t, map[string]int{"/TV/Show/Season 01": 1, "/TV/Other": 1}, delivered)
				mu.Unlock()
				held, err = db.HeldRefreshes(t.Context())
				require.NoError(t, err)
				require.Empty(t, held)
				pending, err := db.PendingRefreshes(t.Context())
				require.NoError(t, err)
				require.Empty(t, pending)
			})
		}
	}
}

func TestHeldFoldersKeepTheirOwnQuietDeadlinesInsideRecoveryInterval(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		db, _ := runnerStore(t)
		servers, err := db.Connections(t.Context())
		require.NoError(t, err)
		for _, server := range servers {
			if server.Kind == "silo" {
				require.NoError(t, db.HoldRefresh(t.Context(), server, "/TV/First", start.Add(-2*time.Minute+10*time.Second)))
				require.NoError(t, db.HoldRefresh(t.Context(), server, "/TV/Second", start.Add(-2*time.Minute+20*time.Second)))
			}
		}
		var sentMu sync.Mutex
		sent := make(map[string]time.Time)
		sentSnapshot := func() map[string]time.Time {
			sentMu.Lock()
			defer sentMu.Unlock()
			return maps.Clone(sent)
		}
		transport := dispatchTransport(func(r *http.Request) (*http.Response, error) {
			var payload struct {
				Path string `json:"path"`
			}
			require.NoError(t, json.NewDecoder(r.Body).Decode(&payload))
			sentMu.Lock()
			sent[payload.Path] = time.Now()
			sentMu.Unlock()
			return &http.Response{StatusCode: http.StatusAccepted, Body: http.NoBody}, nil
		})
		service := newDispatcher(t, db, 2*time.Minute, zerolog.Nop(), transport)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		done := make(chan error, 1)
		go func() { done <- service.Run(ctx) }()
		synctest.Wait()
		time.Sleep(10 * time.Second)
		synctest.Wait()
		require.Equal(t, map[string]time.Time{"/TV/First": start.Add(10 * time.Second)}, sentSnapshot())
		time.Sleep(10 * time.Second)
		synctest.Wait()
		require.Equal(t, map[string]time.Time{"/TV/First": start.Add(10 * time.Second), "/TV/Second": start.Add(20 * time.Second)}, sentSnapshot())
		cancel()
		synctest.Wait()
		require.NoError(t, <-done)
	})
}

func TestNewerRefreshClearsHoldAfterOlderFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		db, source := runnerStore(t)
		queueRunnerEpisode(t, db, source, 1)
		release := make(chan struct{})
		releaseOlder := sync.OnceFunc(func() { close(release) })
		defer releaseOlder()
		var calls atomic.Int32
		transport := dispatchTransport(func(r *http.Request) (*http.Response, error) {
			if calls.Add(1) == 1 {
				select {
				case <-release:
					return &http.Response{StatusCode: http.StatusServiceUnavailable, Body: http.NoBody}, nil
				case <-r.Context().Done():
					return nil, r.Context().Err()
				}
			}
			return &http.Response{StatusCode: http.StatusAccepted, Body: http.NoBody}, nil
		})
		service := newDispatcher(t, db, time.Second, zerolog.Nop(), transport)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		done := make(chan error, 1)
		go func() { done <- service.Run(ctx) }()
		synctest.Wait()
		time.Sleep(time.Second)
		synctest.Wait()
		require.EqualValues(t, 1, calls.Load())
		time.Sleep(500 * time.Millisecond)
		queueRunnerEpisode(t, db, source, 2)
		synctest.Wait()
		time.Sleep(time.Second)
		synctest.Wait()
		require.EqualValues(t, 1, calls.Load(), "the older delivery still holds the folder lock")
		releaseOlder()
		synctest.Wait()
		require.EqualValues(t, 2, calls.Load())
		pending, err := db.PendingRefreshes(t.Context())
		require.NoError(t, err)
		require.Empty(t, pending, "newer successful delivery has completed the folder")
		time.Sleep(time.Minute)
		synctest.Wait()
		held, err := db.HeldRefreshes(t.Context())
		require.NoError(t, err)
		require.Empty(t, held)
		require.EqualValues(t, 2, calls.Load(), "the older failure cannot resurrect already-covered activity")
		cancel()
		synctest.Wait()
		require.NoError(t, <-done)
	})
}
