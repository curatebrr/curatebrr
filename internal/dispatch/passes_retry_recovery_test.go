// SPDX-License-Identifier: GPL-2.0-or-later

package dispatch_test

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
	"testing/synctest"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/dispatch"
	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
	"github.com/curatebrr/curatebrr/internal/store/storetest"
)

func TestAcceptanceLostAnchorBeforeRetryKeepsDeliveryAndSettlementTime(t *testing.T) {
	f := newAcceptanceFixture(t, "silo", time.Hour)
	remote := &retryRecoveryTransport{}
	wrapped := &retryAnchorLossStore{Store: f.db, afterReservation: func() error { return os.Remove(f.anchor) }}
	f.service = newRecoveryService(f, wrapped, remote)
	f.save(t, 1, "downloadFolderImported", f.title(), map[string]any{"data": map[string]string{"importedPath": f.title().Files[0].Path}})
	f.dispatch(t)
	first := f.now
	f.now = first.Add(time.Hour)
	require.NoError(t, f.service.Pass(t.Context(), f.now))
	require.Equal(t, 1, int(remote.posts.Load()), "an anchor lost after the readable result must prevent HTTP")
	require.Equal(t, store.ConfirmationRetry, f.records(t)[0].State)
	held, err := f.db.HeldRefreshes(t.Context())
	require.NoError(t, err)
	require.Len(t, held, 1)
	require.True(t, held[0].Retry)
	f.now = first.Add(2 * time.Hour)
	require.NoError(t, f.service.Pass(t.Context(), f.now))
	require.Equal(t, 1, remote.reads, "an undelivered retry must not be judged")
	require.Equal(t, store.ConfirmationRetry, f.records(t)[0].State)
	require.NoError(t, os.WriteFile(f.anchor, nil, 0o600))
	f.now = first.Add(3 * time.Hour)
	require.NoError(t, f.service.Dispatch(t.Context(), f.now))
	require.Equal(t, 2, int(remote.posts.Load()))
	require.Equal(t, f.now, f.records(t)[0].RetryAt)
	f.now = first.Add(4*time.Hour - time.Nanosecond)
	require.NoError(t, f.service.Pass(t.Context(), f.now))
	require.Equal(t, 1, remote.reads, "the successful retry gets its full hour")
	f.now = first.Add(4 * time.Hour)
	require.NoError(t, f.service.Pass(t.Context(), f.now))
	require.Equal(t, store.ConfirmationMismatch, f.records(t)[0].State)
	require.Equal(t, 2, int(remote.posts.Load()))
}

func TestAcceptanceFailedRetrySurvivesRestartWithoutFalseMismatch(t *testing.T) {
	f := newAcceptanceFixture(t, "silo", time.Hour)
	remote := &retryRecoveryTransport{}
	f.service = newRecoveryService(f, f.db, remote)
	f.save(t, 1, "downloadFolderImported", f.title(), map[string]any{"data": map[string]string{"importedPath": f.title().Files[0].Path}})
	f.dispatch(t)
	first := f.now
	remote.fail = true
	f.now = first.Add(time.Hour)
	require.Error(t, f.service.Pass(t.Context(), f.now))
	require.Equal(t, 2, int(remote.posts.Load()))
	require.Equal(t, 1, remote.accepted)
	require.Equal(t, store.ConfirmationRetry, f.records(t)[0].State)
	require.NoError(t, f.db.Close())
	var err error
	f.db, err = storetest.Open(t.Context(), f.database, store.WithClock(func() time.Time { return f.now }))
	require.NoError(t, err)
	f.service = newRecoveryService(f, f.db, remote)
	held, err := f.db.HeldRefreshes(t.Context())
	require.NoError(t, err)
	require.Len(t, held, 1)
	require.True(t, held[0].Retry)
	f.now = first.Add(2 * time.Hour)
	require.NoError(t, f.service.Pass(t.Context(), f.now))
	require.Equal(t, store.ConfirmationRetry, f.records(t)[0].State)
	require.Equal(t, 1, remote.reads, "restart cannot count an undelivered retry as a second miss")
	remote.fail = false
	f.now = first.Add(3 * time.Hour)
	require.NoError(t, f.service.Dispatch(t.Context(), f.now))
	require.Equal(t, 3, int(remote.posts.Load()), "one failed attempt plus the initial and recovered deliveries")
	require.Equal(t, 2, remote.accepted)
	require.Equal(t, first, f.records(t)[0].FirstSentAt)
	require.Equal(t, f.now, f.records(t)[0].RetryAt)
	held, err = f.db.HeldRefreshes(t.Context())
	require.NoError(t, err)
	require.Empty(t, held)
	f.now = first.Add(4*time.Hour - time.Nanosecond)
	require.NoError(t, f.service.Pass(t.Context(), f.now))
	require.Equal(t, store.ConfirmationRetry, f.records(t)[0].State)
	f.now = first.Add(4 * time.Hour)
	require.NoError(t, f.service.Pass(t.Context(), f.now))
	require.Equal(t, store.ConfirmationMismatch, f.records(t)[0].State)
	require.Equal(t, f.now, f.records(t)[0].FinishedAt)
	require.NoError(t, f.service.Pass(t.Context(), f.now.Add(time.Hour)))
	require.Equal(t, 3, int(remote.posts.Load()))
}

func TestAcceptanceSonarrUsesSeriesIdentityWithTMDBFolder(t *testing.T) {
	for _, kind := range []string{"silo", "plex"} {
		t.Run(kind, func(t *testing.T) {
			f := newAcceptanceFixture(t, kind, time.Hour)
			var err error
			f.source, err = f.db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Refreshes: true}, Kind: "sonarr", URL: "http://sonarr.invalid"}, "sonarr-token")
			require.NoError(t, err)
			title := f.title()
			title.Path, title.Key = "/arr/Movies/Show {tmdb-7}", "/arr/Movies/Show {tmdb-7}"
			title.Files[0].Path = title.Path + "/Season 01/episode.mkv"
			var requests []string
			transport := dispatchTransport(func(r *http.Request) (*http.Response, error) {
				if r.Method == http.MethodPost || strings.HasSuffix(r.URL.Path, "/refresh") {
					return recoveryResponse(http.StatusAccepted, ""), nil
				}
				requests = append(requests, r.URL.Path)
				if kind == "plex" {
					require.Equal(t, "4", r.URL.Query().Get("type"), "Sonarr reads episodes even with a TMDB identity")
					return recoveryResponse(http.StatusOK, `{"MediaContainer":{"size":1,"Metadata":[{"Media":[{"Part":[{"file":"/media/Movies/Show {tmdb-7}/Season 01/episode.mkv","size":123}]}]}]}}`), nil
				}
				switch r.URL.Path {
				case "/api/v2/catalog/items/series-tmdb-7":
					return recoveryResponse(http.StatusOK, `{"type":"series","versions":[]}`), nil
				case "/api/v2/catalog/series/series-tmdb-7/seasons":
					return recoveryResponse(http.StatusOK, `{"items":[{"season_number":1}]}`), nil
				case "/api/v2/catalog/series/series-tmdb-7/seasons/1/episodes":
					return recoveryResponse(http.StatusOK, `{"items":[{"content_id":"episode-7-1"}]}`), nil
				case "/api/v2/catalog/items/episode-7-1":
					return recoveryResponse(http.StatusOK, `{"type":"episode","versions":[{"file_path":"/media/Movies/Show {tmdb-7}/Season 01/episode.mkv","file_size":999}]}`), nil
				default:
					return nil, errors.New("unexpected native Silo confirmation route: " + r.URL.Path)
				}
			})
			f.service = newRecoveryService(f, f.db, transport)
			f.save(t, 1, "downloadFolderImported", title, map[string]any{"data": map[string]string{"importedPath": title.Files[0].Path}})
			f.dispatch(t)
			f.now = f.now.Add(time.Hour)
			require.NoError(t, f.service.Pass(t.Context(), f.now))
			require.Equal(t, store.ConfirmationConfirmed, f.records(t)[0].State)
			wantReads := 1
			if kind == "silo" {
				wantReads = 4
			}
			require.Len(t, requests, wantReads)
		})
	}
}

func TestAcceptanceIdleDispatcherResumesRetryAfterAnchorRecovery(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newAcceptanceFixture(t, "silo", time.Hour)
		f.now, f.clock = time.Now(), time.Now
		remote := &retryRecoveryTransport{}
		wrapped := &retryAnchorLossStore{Store: f.db, afterReservation: func() error { return os.Remove(f.anchor) }}
		f.service = newRecoveryService(f, wrapped, remote)
		f.save(t, 1, "downloadFolderImported", f.title(), map[string]any{"data": map[string]string{"importedPath": f.title().Files[0].Path}})
		time.Sleep(2 * time.Minute)
		f.now = time.Now()
		require.NoError(t, f.service.Dispatch(t.Context(), f.now))
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		done := make(chan error, 1)
		go func() { done <- f.service.Run(ctx) }()
		synctest.Wait()
		time.Sleep(time.Hour)
		f.now = time.Now()
		require.NoError(t, f.service.Pass(t.Context(), f.now))
		synctest.Wait()
		require.Equal(t, 1, int(remote.posts.Load()))
		require.NoError(t, os.WriteFile(f.anchor, nil, 0o600))
		time.Sleep(30 * time.Second)
		synctest.Wait()
		require.Equal(t, 2, int(remote.posts.Load()), "the idle dispatcher must wake for retry work without new arr activity")
		require.Equal(t, time.Now().UTC(), f.records(t)[0].RetryAt)
		held, err := f.db.HeldRefreshes(t.Context())
		require.NoError(t, err)
		require.Empty(t, held)
		cancel()
		synctest.Wait()
		require.NoError(t, <-done)
	})
}

func TestAcceptanceTwoSourcesShareOneRetryWhileDispatcherRuns(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newAcceptanceFixture(t, "silo", time.Hour)
		f.now, f.clock = time.Now(), time.Now
		remote := &retryRecoveryTransport{}
		wrapped := &retryAnchorLossStore{Store: f.db}
		f.service = newRecoveryService(f, wrapped, remote)
		payload := map[string]any{"data": map[string]string{"importedPath": f.title().Files[0].Path}}
		f.save(t, 1, "downloadFolderImported", f.title(), payload)
		second, err := f.db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Refreshes: true}, Kind: "radarr", URL: "http://second-arr.invalid"}, "second-token")
		require.NoError(t, err)
		f.source = second
		f.save(t, 1, "downloadFolderImported", f.title(), payload)
		time.Sleep(2 * time.Minute)
		f.now = time.Now()
		require.NoError(t, f.service.Dispatch(t.Context(), f.now))
		require.Equal(t, 1, int(remote.posts.Load()))
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		runnerDone := make(chan error, 1)
		go func() { runnerDone <- f.service.Run(ctx) }()
		synctest.Wait()
		time.Sleep(time.Hour)
		f.now = time.Now()
		started, release := make(chan struct{}), make(chan struct{})
		var once sync.Once
		releasePass := func() { once.Do(func() { close(release) }) }
		defer releasePass()
		var first sync.Once
		wrapped.afterReservation = func() error {
			first.Do(func() {
				close(started)
				<-release
			})
			return nil
		}
		passDone := make(chan error, 1)
		go func() { passDone <- f.service.Pass(t.Context(), f.now) }()
		synctest.Wait()
		select {
		case <-started:
		default:
			t.Fatal("the first source did not reserve its retry")
		}
		time.Sleep(30 * time.Second)
		synctest.Wait()
		require.Equal(t, 1, int(remote.posts.Load()), "the dispatcher must not send between the folder's two state transitions")
		releasePass()
		synctest.Wait()
		require.NoError(t, <-passDone)
		require.Equal(t, 1, remote.reads, "the two sources share the same Silo title")
		require.Equal(t, 2, int(remote.posts.Load()), "two sources in one folder share exactly one retry")
		rows := f.records(t)
		require.Len(t, rows, 2)
		for _, row := range rows {
			require.Equal(t, store.ConfirmationRetry, row.State)
			require.Equal(t, f.now.UTC(), row.RetryAt, "slow reads must retain the pass timestamp")
		}
		cancel()
		synctest.Wait()
		require.NoError(t, <-runnerDone)
	})
}

func TestAcceptanceRemovalRetry400WaitsUntilAfterFive(t *testing.T) {
	f := newAcceptanceFixture(t, "silo", time.Hour)
	f.now = time.Date(2026, 11, 5, 0, 0, 0, 0, time.Local)
	remote := &retryRecoveryTransport{goneAfterFirst: true, readBody: `{"versions":[{"file_path":"/media/Movies/Old {tmdb-7}/movie.mkv","file_size":123}]}`}
	f.service = newRecoveryService(f, f.db, remote)
	title := f.title()
	title.Removed, title.Files = true, nil
	require.NoError(t, f.db.SaveArrWebhook(t.Context(), f.source, store.ArrEvent{TitleID: title.ID, TitleKey: title.Key, Type: "MovieDelete", Date: f.now,
		Payload: []byte(`{"movie":{"folderPath":"/arr/Movies/Old {tmdb-7}"}}`)}, title))
	f.dispatch(t)
	first := f.now
	f.now = first.Add(time.Hour)
	require.Error(t, f.service.Pass(t.Context(), f.now))
	require.Equal(t, 2, int(remote.posts.Load()))
	require.False(t, f.records(t)[0].DailyScanAfter.IsZero())
	f.now = first.Add(2 * time.Hour)
	require.NoError(t, f.service.Pass(t.Context(), f.now))
	require.Equal(t, store.ConfirmationRetry, f.records(t)[0].State)
	require.Equal(t, 1, remote.reads)
	f.now = time.Date(2026, 11, 5, 5, 0, 0, 0, time.Local)
	require.NoError(t, f.service.Pass(t.Context(), f.now))
	require.Equal(t, 1, remote.reads)
	f.now = f.now.Add(time.Minute)
	require.NoError(t, f.service.Pass(t.Context(), f.now))
	require.Equal(t, store.ConfirmationMismatch, f.records(t)[0].State)
	require.Equal(t, 2, int(remote.posts.Load()), "the 400 retry must not cause any further refresh")
}

type retryAnchorLossStore struct {
	*store.Store
	afterReservation func() error
}

func (s *retryAnchorLossStore) AdvanceConfirmation(ctx context.Context, previous, next store.RefreshConfirmation) (bool, error) {
	changed, err := s.Store.AdvanceConfirmation(ctx, previous, next)
	if err == nil && changed && previous.State == store.ConfirmationPending && next.State == store.ConfirmationRetry {
		err = s.afterReservation()
	}
	return changed, err
}

type retryRecoveryTransport struct {
	fail           bool
	posts          atomic.Int64
	accepted       int
	reads          int
	readBody       string
	goneAfterFirst bool
}

func (r *retryRecoveryTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	if request.Method == http.MethodPost {
		posts := r.posts.Add(1)
		if r.goneAfterFirst && posts > 1 {
			return recoveryResponse(http.StatusBadRequest, `{"detail":"Path does not exist"}`), nil
		}
		if r.fail {
			return nil, errors.New("fixture network unavailable")
		}
		r.accepted++
		return recoveryResponse(http.StatusAccepted, ""), nil
	}
	r.reads++
	body := r.readBody
	if body == "" {
		body = `{"versions":[]}`
	}
	return recoveryResponse(http.StatusOK, body), nil
}

func recoveryResponse(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}
}

func newRecoveryService(f *acceptanceFixture, db dispatch.Store, transport http.RoundTripper) *dispatch.Service {
	return dispatch.New(db, 2*time.Minute, zerolog.Nop(), transport, dispatch.WithAnchorPath(f.anchor), dispatch.WithClock(func() time.Time {
		if f.clock != nil {
			return f.clock()
		}
		return f.now
	}), dispatch.WithPassInterval(time.Hour))
}

func TestCompareSharesRecoveredRetrySettlement(t *testing.T) {
	for _, difference := range []string{"unknown", "arr-owned"} {
		t.Run(difference, func(t *testing.T) {
			f := newAcceptanceFixture(t, "silo", time.Hour)
			remote := &retryRecoveryTransport{}
			f.service = newRecoveryService(f, f.db, remote)
			f.save(t, 1, "downloadFolderImported", f.title(), map[string]any{"data": map[string]string{"importedPath": f.title().Files[0].Path}})
			f.dispatch(t)
			first := f.now
			remote.fail = true
			f.now = first.Add(time.Hour)
			require.Error(t, f.service.Pass(t.Context(), f.now))
			known := f.records(t)[0]
			require.Equal(t, store.ConfirmationRetry, known.State)
			f.now = first.Add(2 * time.Hour)
			server, err := f.db.Connection(t.Context(), known.ServerID)
			require.NoError(t, err)
			source, err := f.db.Connection(t.Context(), f.source.ID)
			require.NoError(t, err)
			before, err := f.db.ArrTitles(t.Context(), source.ID)
			require.NoError(t, err)
			const unknownPath = "/arr/Movies/Old {tmdb-7}/unknown.mkv"
			unknown := store.RefreshConfirmation{Origin: "compare", ServerID: server.ID, ServerRevision: server.Revision, ServerTitleID: "local-unknown", ConnectionID: server.ID, SourceKind: "radarr", TitleID: 99, Title: store.ArrTitle{ID: 99, Key: unknownPath, Path: known.Folder}, Folder: known.Folder, Absent: []string{unknownPath}, Removal: true, State: store.ConfirmationMismatch, TargetRevision: "compare"}
			sources := []store.CompareSource{{Connection: source, Before: before, Titles: before}}
			files := []store.LibraryFile{{LibraryID: "movies", Path: "/media/Movies/Old {tmdb-7}/unknown.mkv", Size: 100}}
			if difference == "arr-owned" {
				second, err := f.db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Refreshes: true}, Kind: "radarr", URL: "http://second-arr.invalid"}, "token")
				require.NoError(t, err)
				title := store.ArrTitle{ID: 2, Key: unknownPath, Path: known.Folder, Files: []store.ArrFile{{Path: unknownPath, Size: 100}}}
				require.NoError(t, f.db.SaveArrPoll(t.Context(), second, f.now, nil, []store.ArrTitle{title}, true))
				titles, err := f.db.ArrTitles(t.Context(), second.ID)
				require.NoError(t, err)
				sources = append(sources, store.CompareSource{Connection: second, Before: titles, Titles: titles})
				unknown.ConnectionID, unknown.TitleID, unknown.Title = second.ID, title.ID, title
				unknown.Expected, unknown.Absent, unknown.Removal = title.Files, nil, false
				files = nil
			}
			require.NoError(t, f.db.SaveLibraryCompare(t.Context(), server, sources, files, []store.RefreshConfirmation{unknown}, false, f.now, "2026-11-05", nil, ""))
			require.NoError(t, f.db.Close())
			f.db, err = storetest.Open(t.Context(), f.database, store.WithClock(func() time.Time { return f.now }))
			require.NoError(t, err)
			f.service = newRecoveryService(f, f.db, remote)
			remote.fail = false
			f.now = first.Add(4 * time.Hour)
			require.NoError(t, f.service.Dispatch(t.Context(), f.now))
			require.Equal(t, 2, remote.accepted, "initial and one shared recovered refresh")
			records := f.records(t)
			require.Len(t, records, 2)
			for _, r := range records {
				if r.ConnectionID == source.ID {
					require.Equal(t, f.now, r.RetryAt, "recovery must settle existing retry as well as starting new unknown target")
				}
			}
			reads := remote.reads
			f.now = f.now.Add(time.Hour - time.Nanosecond)
			require.NoError(t, f.service.Pass(t.Context(), f.now))
			require.Equal(t, reads, remote.reads, "shared recovery must give both observations their full hour")
			f.now = f.now.Add(time.Nanosecond)
			require.NoError(t, f.service.Pass(t.Context(), f.now))
			for _, r := range f.records(t) {
				if r.ConnectionID == source.ID {
					require.Equal(t, store.ConfirmationMismatch, r.State)
				}
			}
		})
	}
}
