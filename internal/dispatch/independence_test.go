// SPDX-License-Identifier: GPL-2.0-or-later

package dispatch_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
)

func TestSlowRefreshDoesNotDelayRenameDeadline(t *testing.T) {
	for _, later := range []time.Duration{0, 5 * time.Second} {
		t.Run(later.String(), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				start := time.Now()
				db, source := runnerStore(t)
				saveDispatchEvent(t, db, source, 1, "downloadFolderImported", `{"data":{"importedPath":"/TV/A/episode.mkv"}}`)
				slowReleased := make(chan struct{})
				defer close(slowReleased)
				started := make(map[string]time.Time)
				var mu sync.Mutex
				transport := dispatchTransport(func(request *http.Request) (*http.Response, error) {
					var payload struct {
						Path string `json:"path"`
					}
					if err := json.NewDecoder(request.Body).Decode(&payload); err != nil {
						return nil, err
					}
					mu.Lock()
					started[payload.Path] = time.Now()
					mu.Unlock()
					if payload.Path == "/TV/A" {
						select {
						case <-slowReleased:
						case <-request.Context().Done():
							return nil, request.Context().Err()
						}
					}
					return &http.Response{StatusCode: http.StatusAccepted, Body: io.NopCloser(strings.NewReader(""))}, nil
				})
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				done := make(chan error, 1)
				service := newDispatcher(t, db, 2*time.Minute, zerolog.Nop(), transport)
				go func() { done <- service.Run(ctx) }()
				synctest.Wait()
				time.Sleep(later)
				saveDispatchEvent(t, db, source, 2, "episodeFileRenamed", `{"data":{"sourcePath":"/TV/Z/old.mkv","path":"/TV/Z/new.mkv"}}`)
				synctest.Wait()
				time.Sleep(2 * time.Minute)
				synctest.Wait()
				mu.Lock()
				aStarted, zStarted := started["/TV/A"], started["/TV/Z"]
				mu.Unlock()
				require.Equal(t, start.Add(2*time.Minute), aStarted)
				require.Equal(t, start.Add(later+2*time.Minute), zStarted, "the rename must start at its own quiet deadline while another folder's HTTP response is held")
				cancel()
				synctest.Wait()
				require.NoError(t, <-done)
			})
		})
	}
}

func TestSlowMediaServerDoesNotDelayOtherEligibleServer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		db, source := runnerStore(t)
		_, err := db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Refreshes: true}, Kind: "silo", URL: "http://another.invalid", Libraries: []store.Library{{ID: "tv", Paths: []string{"/TV"}}}, SelectedLibraries: []string{"tv"}}, "token")
		require.NoError(t, err)
		all, err := db.Connections(t.Context())
		require.NoError(t, err)
		media := make([]store.Connection, 0, 2)
		for _, connection := range all {
			if connection.Kind == "silo" {
				media = append(media, connection)
			}
		}
		require.Len(t, media, 2)
		media[0].URL, media[1].URL = "http://slow.invalid", "http://fast.invalid"
		for _, connection := range media {
			_, err := db.UpdateConnection(t.Context(), connection, nil)
			require.NoError(t, err)
		}
		queueRunnerEpisode(t, db, source, 1)
		slowReleased := make(chan struct{})
		defer close(slowReleased)
		started := make(map[string]time.Time)
		var mu sync.Mutex
		transport := dispatchTransport(func(request *http.Request) (*http.Response, error) {
			mu.Lock()
			started[request.URL.Host] = time.Now()
			mu.Unlock()
			if request.URL.Host == "slow.invalid" {
				select {
				case <-slowReleased:
				case <-request.Context().Done():
					return nil, request.Context().Err()
				}
			}
			return &http.Response{StatusCode: http.StatusAccepted, Body: io.NopCloser(strings.NewReader(""))}, nil
		})
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		done := make(chan error, 1)
		service := newDispatcher(t, db, 2*time.Minute, zerolog.Nop(), transport)
		go func() { done <- service.Run(ctx) }()
		synctest.Wait()
		time.Sleep(2 * time.Minute)
		synctest.Wait()
		mu.Lock()
		slowStarted, fastStarted := started["slow.invalid"], started["fast.invalid"]
		mu.Unlock()
		require.Equal(t, start.Add(2*time.Minute), slowStarted)
		require.Equal(t, start.Add(2*time.Minute), fastStarted, "each eligible media server must start at the folder's deadline independently")
		cancel()
		synctest.Wait()
		require.NoError(t, <-done)
	})
}

func TestNewRevisionWaitsForSameFolderDelivery(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		db, source := runnerStore(t)
		queueRunnerEpisode(t, db, source, 1)
		slowReleased := make(chan struct{})
		var mu sync.Mutex
		var started []time.Time
		transport := dispatchTransport(func(request *http.Request) (*http.Response, error) {
			mu.Lock()
			started = append(started, time.Now())
			first := len(started) == 1
			mu.Unlock()
			if first {
				select {
				case <-slowReleased:
				case <-request.Context().Done():
					return nil, request.Context().Err()
				}
			}
			return &http.Response{StatusCode: http.StatusAccepted, Body: io.NopCloser(strings.NewReader(""))}, nil
		})
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		done := make(chan error, 1)
		service := newDispatcher(t, db, time.Second, zerolog.Nop(), transport)
		go func() { done <- service.Run(ctx) }()
		synctest.Wait()
		time.Sleep(time.Second)
		synctest.Wait()
		time.Sleep(500 * time.Millisecond)
		queueRunnerEpisode(t, db, source, 2)
		synctest.Wait()
		time.Sleep(time.Second)
		synctest.Wait()
		mu.Lock()
		observed := append([]time.Time(nil), started...)
		mu.Unlock()
		require.Equal(t, []time.Time{start.Add(time.Second)}, observed)
		time.Sleep(time.Second)
		close(slowReleased)
		synctest.Wait()
		require.Equal(t, []time.Time{start.Add(time.Second), start.Add(3500 * time.Millisecond)}, started, "the overdue revision starts as soon as the first delivery finishes")
		cancel()
		synctest.Wait()
		require.NoError(t, <-done)
	})
}

func TestOlderCompletionDoesNotRescheduleReservedSubset(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		db, source := runnerStore(t)
		other, err := db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Refreshes: true}, Kind: "sonarr", URL: "http://other.invalid"}, "key")
		require.NoError(t, err)
		queueRunnerEpisode(t, db, source, 1)
		queueRunnerEpisode(t, db, other, 1)
		oldRelease, newRelease := make(chan struct{}), make(chan struct{})
		var mu sync.Mutex
		calls := 0
		transport := dispatchTransport(func(request *http.Request) (*http.Response, error) {
			mu.Lock()
			calls++
			call := calls
			mu.Unlock()
			var release <-chan struct{}
			switch call {
			case 1:
				release = oldRelease
			case 2:
				release = newRelease
			}
			if release != nil {
				select {
				case <-release:
				case <-request.Context().Done():
					return nil, request.Context().Err()
				}
			}
			return &http.Response{StatusCode: http.StatusAccepted, Body: io.NopCloser(strings.NewReader(""))}, nil
		})
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		done := make(chan error, 1)
		service := newDispatcher(t, db, time.Second, zerolog.Nop(), transport)
		go func() { done <- service.Run(ctx) }()
		synctest.Wait()
		time.Sleep(time.Second)
		synctest.Wait()
		time.Sleep(100 * time.Millisecond)
		queueRunnerEpisode(t, db, other, 2)
		synctest.Wait()
		time.Sleep(time.Second)
		synctest.Wait()
		close(oldRelease)
		synctest.Wait()
		mu.Lock()
		observed := calls
		mu.Unlock()
		require.Equal(t, 2, observed, "removing unchanged old source activity must not dispatch the newer reserved subset again")
		close(newRelease)
		synctest.Wait()
		mu.Lock()
		observed = calls
		mu.Unlock()
		require.Equal(t, 2, observed)
		cancel()
		synctest.Wait()
		require.NoError(t, <-done)
	})
}

func saveDispatchEvent(t *testing.T, db *store.Store, source store.Connection, id int64, kind, payload string) {
	t.Helper()
	event := store.ArrEvent{HistoryID: id, TitleID: 7, Type: kind, Date: time.Now(), Payload: json.RawMessage(payload)}
	require.NoError(t, db.SaveArrPoll(t.Context(), source, time.Now(), []store.ArrEvent{event}, nil, false))
}
