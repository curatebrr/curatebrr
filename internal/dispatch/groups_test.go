// SPDX-License-Identifier: GPL-2.0-or-later

package dispatch_test

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/dispatch"
	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
	"github.com/curatebrr/curatebrr/internal/store/storetest"
)

func TestRefreshPauseKeepsInventoryAndRechecksOlderWork(t *testing.T) {
	for _, tc := range []struct {
		name, size string
		sends      int
	}{{"still current", "123", 1}, {"superseded", "456", 0}} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			f := newPassFixture(t)
			save := func(paused bool) {
				snap, err := f.db.GroupSettings(ctx, groups.Providers{})
				require.NoError(t, err)
				for id, c := range snap.Connections {
					if c.Kind == "silo" {
						snap.Settings.Connections[id] = groups.Uses{Refreshes: true, Paused: paused}
					}
				}
				snap.Settings.Groups[groups.Refreshes].Options[groups.Confirmation] = false
				require.NoError(t, f.db.SaveGroupSettings(ctx, snap, snap.Settings))
			}
			save(false)
			f.importTitle(t)
			f.now = f.now.Add(time.Minute)
			save(true)
			gap := f.now.Add(time.Second)
			late := func(id int64) {
				title := store.ArrTitle{ID: id, Key: "/Movies/Gap", Name: "Gap", Path: "/Movies/Gap"}
				require.NoError(t, f.db.SaveArrPoll(ctx, f.source, gap, []store.ArrEvent{{TitleID: id, TitleKey: title.Key, Type: "downloadFolderImported", HistoryID: id, Date: gap, Payload: json.RawMessage(`{"data":{"importedPath":"/Movies/Gap/movie.mkv"}}`)}}, []store.ArrTitle{title}, false))
			}
			late(8)
			titles, err := f.db.ArrTitles(ctx, f.source.ID)
			require.NoError(t, err)
			require.Len(t, titles, 2)
			require.NoError(t, f.service.Dispatch(ctx, f.now.Add(time.Hour)))
			require.Zero(t, f.refreshes)
			f.now = f.now.Add(time.Minute)
			save(false)
			late(9)
			rows, err := f.db.PendingRefreshes(ctx)
			require.NoError(t, err)
			require.Len(t, rows, 1)
			calls := 0
			transport := dispatchTransport(func(r *http.Request) (*http.Response, error) {
				body := ""
				status := 202
				if r.Method == http.MethodGet {
					calls++
					status = 200
					body = `{"id":7,"title":"Test","tmdbId":7,"path":"/Movies/Test {tmdb-7}","hasFile":true,"movieFile":{"path":"/Movies/Test {tmdb-7}/movie.mkv","size":` + tc.size + `}}`
				} else {
					f.refreshes++
				}
				return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}, nil
			})
			service := dispatch.New(f.db, 0, zerolog.Nop(), transport)
			for range 2 {
				require.NoError(t, service.Dispatch(ctx, f.now.Add(time.Hour)))
			}
			require.Equal(t, 1, calls)
			require.Equal(t, tc.sends, f.refreshes)
			rows, err = f.db.PendingRefreshes(ctx)
			require.NoError(t, err)
			require.Empty(t, rows)
			confirmations, err := f.db.RefreshConfirmations(ctx)
			require.NoError(t, err)
			require.Len(t, confirmations, tc.sends)
			if tc.sends != 0 {
				require.Equal(t, store.ConfirmationSent, confirmations[0].State)
			}
			owed, err := f.db.PendingConfirmations(ctx)
			require.NoError(t, err)
			require.Empty(t, owed)
		})
	}
}

func TestAcceptedDispatchFinishesAcrossPause(t *testing.T) {
	ctx := t.Context()
	f := newPassFixture(t)
	save := func(enabled bool) {
		snap, err := f.db.GroupSettings(ctx, groups.Providers{})
		require.NoError(t, err)
		choice := snap.Settings.Groups[groups.Refreshes]
		choice.Enabled = enabled
		snap.Settings.Groups[groups.Refreshes] = choice
		require.NoError(t, f.db.SaveGroupSettings(ctx, snap, snap.Settings))
	}
	save(true)
	f.importTitle(t)
	started, finish := make(chan struct{}), make(chan struct{})
	transport := dispatchTransport(func(_ *http.Request) (*http.Response, error) {
		close(started)
		<-finish
		return &http.Response{StatusCode: 202, Body: http.NoBody}, nil
	})
	service := dispatch.New(f.db, 0, zerolog.Nop(), transport)
	done := make(chan error, 1)
	go func() { done <- service.Dispatch(ctx, f.now.Add(time.Minute)) }()
	select {
	case <-started:
	case err := <-done:
		t.Fatalf("no refresh: %v", err)
	}
	save(false)
	close(finish)
	require.NoError(t, <-done)
	save(true)
	require.NoError(t, f.service.Dispatch(ctx, f.now.Add(time.Hour)))
	require.Zero(t, f.refreshes)
	pending, err := f.db.PendingRefreshes(ctx)
	require.NoError(t, err)
	require.Empty(t, pending)
}

func TestPauseDuringInventoryRecheckHoldsUntilNextResume(t *testing.T) {
	ctx := t.Context()
	f := newPassFixture(t)
	// A second source keeps Refreshes ready when the first is paused.
	_, err := f.db.CreateConnection(ctx, store.Connection{Uses: &groups.Uses{Refreshes: true}, Kind: "radarr", URL: "http://other.invalid", Name: "Other movies"}, "other")
	require.NoError(t, err)
	choose := func(paused bool) {
		snap, err := f.db.GroupSettings(ctx, groups.Providers{})
		require.NoError(t, err)
		snap.Settings.Connections[f.source.ID] = groups.Uses{Refreshes: true, Paused: paused}
		require.NoError(t, f.db.SaveGroupSettings(ctx, snap, snap.Settings))
	}
	choose(false)
	f.importTitle(t)
	f.now = f.now.Add(time.Minute)
	choose(true)
	f.now = f.now.Add(time.Minute)
	choose(false)
	started, finish := make(chan struct{}), make(chan struct{})
	calls := 0
	transport := dispatchTransport(func(r *http.Request) (*http.Response, error) {
		if r.Method == http.MethodPost {
			calls++
			return &http.Response{StatusCode: 202, Body: http.NoBody}, nil
		}
		select {
		case <-started:
		default:
			close(started)
			<-finish
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"id":7,"title":"Test","tmdbId":7,"path":"/Movies/Test {tmdb-7}","hasFile":true,"movieFile":{"path":"/Movies/Test {tmdb-7}/movie.mkv","size":123}}`))}, nil
	})
	service := dispatch.New(f.db, 0, zerolog.Nop(), transport)
	done := make(chan error, 1)
	go func() { done <- service.Dispatch(ctx, f.now) }()
	select {
	case <-started:
	case err := <-done:
		t.Fatalf("no inventory read: %v", err)
	}
	choose(true)
	close(finish)
	require.NoError(t, <-done)
	require.Zero(t, calls)
	held, err := f.db.HeldRefreshes(ctx)
	require.NoError(t, err)
	require.Len(t, held, 1)
	require.NoError(t, service.SendHeldNow(ctx, held[0].ServerID))
	require.Zero(t, calls)
	f.now = f.now.Add(time.Minute)
	choose(false)
	require.NoError(t, service.SendHeldNow(ctx, held[0].ServerID))
	require.Equal(t, 1, calls)
}

func TestPausedAlbumRechecksReleaseBeforeSending(t *testing.T) {
	ctx := t.Context()
	f := newPassFixture(t)
	source, err := f.db.CreateConnection(ctx, store.Connection{Uses: &groups.Uses{Refreshes: true}, Kind: "lidarr", URL: "http://music.invalid", Name: "Albums", Webhook: &store.WebhookCredentials{Username: "test", PasswordHash: "fixture"}}, "key")
	require.NoError(t, err)
	choose := func(paused bool) {
		snap, err := f.db.GroupSettings(ctx, groups.Providers{})
		require.NoError(t, err)
		snap.Settings.Connections[source.ID] = groups.Uses{Refreshes: true, Paused: paused}
		require.NoError(t, f.db.SaveGroupSettings(ctx, snap, snap.Settings))
	}
	choose(false)
	folder := "/Movies/Music/Album"
	require.NoError(t, f.db.SaveLidarrWebhook(ctx, source, store.ArrEvent{Type: "Download", Date: f.now, Payload: json.RawMessage(`{"album":{"mbId":"old-release"}}`)}, []string{folder}))
	f.now = f.now.Add(time.Minute)
	choose(true)
	f.now = f.now.Add(time.Minute)
	choose(false)
	var paths []string
	service := dispatch.New(f.db, 0, zerolog.Nop(), dispatchTransport(func(r *http.Request) (*http.Response, error) {
		paths = append(paths, r.URL.RequestURI())
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("[]"))}, nil
	}))
	require.NoError(t, service.Dispatch(ctx, f.now))
	require.Equal(t, []string{"/api/v1/album?foreignAlbumId=old-release"}, paths)
	pending, err := f.db.PendingRefreshes(ctx)
	require.NoError(t, err)
	require.Empty(t, pending)
}

func TestPausedSourceDoesNotBlockAnotherArrInSameFolder(t *testing.T) {
	ctx := t.Context()
	f := newPassFixture(t)
	other, err := f.db.CreateConnection(ctx, store.Connection{Uses: &groups.Uses{Refreshes: true}, Kind: "radarr", Name: "Other movies", URL: "http://other.invalid"}, "other")
	require.NoError(t, err)
	f.importTitle(t)
	f.now = f.now.Add(time.Minute)
	snap, err := f.db.GroupSettings(ctx, groups.Providers{})
	require.NoError(t, err)
	snap.Settings.Connections[f.source.ID] = groups.Uses{Refreshes: true, Paused: true}
	require.NoError(t, f.db.SaveGroupSettings(ctx, snap, snap.Settings))
	title := f.title()
	require.NoError(t, f.db.SaveArrPoll(ctx, other, f.now, []store.ArrEvent{{
		HistoryID: 2, TitleID: title.ID, TitleKey: title.Key, Type: "downloadFolderImported", Date: f.now, Payload: json.RawMessage(`{"data":{"importedPath":"/Movies/Test {tmdb-7}/movie.mkv"}}`),
	}}, []store.ArrTitle{title}, false))
	require.NoError(t, f.service.Dispatch(ctx, f.now.Add(time.Hour)))
	require.Equal(t, 1, f.refreshes)
	pending, err := f.db.PendingRefreshes(ctx)
	require.NoError(t, err)
	require.Len(t, pending, 1)
	require.Equal(t, f.source.ID, pending[0].ConnectionID)
}

func (f *passFixture) pauseFirstServer(t *testing.T, confirmation bool) func(bool) {
	t.Helper()
	ctx := t.Context()
	b, err := f.db.CreateConnection(ctx, store.Connection{Uses: &groups.Uses{Refreshes: true}, Kind: "silo", Name: "Silo B", URL: "http://silob.invalid", ProfileID: "admin",
		Libraries: []store.Library{{ID: "movies", Paths: []string{"/Movies"}}}, SelectedLibraries: []string{"movies"}}, "silo-b")
	require.NoError(t, err)
	return func(paused bool) {
		snap, err := f.db.GroupSettings(ctx, groups.Providers{})
		require.NoError(t, err)
		for id, c := range snap.Connections {
			if c.Kind == "silo" {
				snap.Settings.Connections[id] = groups.Uses{Refreshes: true, Paused: paused && id != b.ID}
			}
		}
		snap.Settings.Groups[groups.Refreshes].Options[groups.Confirmation] = confirmation
		require.NoError(t, f.db.SaveGroupSettings(ctx, snap, snap.Settings))
	}
}

func TestRequeueWhileOneDestinationPaused(t *testing.T) {
	for _, tc := range []struct {
		name                                 string
		current, dispatchPaused, late, prior bool
	}{
		{"restart with both imports pending", true, false, false, true},
		{"restart with earlier import held", true, true, false, true},
		{"replaced before resume", false, true, false, true},
		{"replaced before pending dispatch", false, false, false, true},
		{"late history after resume", true, false, true, true},
		{"only activity during pause", true, false, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			f := newPassFixture(t)
			save := f.pauseFirstServer(t, false)
			save(false)
			if tc.prior {
				f.importTitle(t)
			}
			f.now = f.now.Add(30 * time.Second)
			save(true)
			f.now = f.now.Add(30 * time.Second)
			imported := f.now
			if tc.late {
				f.now = f.now.Add(time.Minute)
				save(false)
			}

			title := f.title()
			title.Files = append(title.Files, store.ArrFile{Path: "/Movies/Test {tmdb-7}/extra.mkv", Size: 50})
			require.NoError(t, f.db.SaveArrPoll(ctx, f.source, f.now, []store.ArrEvent{{HistoryID: 2, TitleID: 7, TitleKey: title.Key,
				Type: "downloadFolderImported", Date: imported, Payload: json.RawMessage(`{"data":{"importedPath":"/Movies/Test {tmdb-7}/extra.mkv"}}`)}}, []store.ArrTitle{title}, false))
			sends := map[string]int{}
			var mu sync.Mutex
			transport := dispatchTransport(func(r *http.Request) (*http.Response, error) {
				body, status := "", 202
				if r.Method == http.MethodGet {
					status = 200
					body = `{"id":7,"title":"Test","tmdbId":7,"path":"/Movies/Test {tmdb-7}","hasFile":true,"movieFile":{"path":"/Movies/Test {tmdb-7}/movie.mkv","size":123}}`
					if !tc.current {
						body = strings.Replace(body, "123", "456", 1)
					}
				} else {
					mu.Lock()
					sends[r.URL.Host]++
					mu.Unlock()
				}
				return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}, nil
			})
			run := func() {
				service := dispatch.New(f.db, 2*time.Minute, zerolog.Nop(), transport, dispatch.WithClock(func() time.Time { return f.now }))
				require.NoError(t, service.Dispatch(ctx, f.now.Add(time.Hour)))
			}
			if tc.dispatchPaused {
				run()
				require.Equal(t, map[string]int{"silob.invalid": 1}, sends)
			}
			require.NoError(t, f.db.Close())
			var err error
			f.db, err = storetest.Open(ctx, f.dbPath, store.WithClock(func() time.Time { return f.now }))
			require.NoError(t, err)
			f.now = f.now.Add(5 * time.Minute)
			if !tc.late {
				save(false)
			}
			run()
			run()
			pending, err := f.db.PendingRefreshes(ctx)
			require.NoError(t, err)
			held, err := f.db.HeldRefreshes(ctx)
			require.NoError(t, err)
			require.Empty(t, pending)
			require.Empty(t, held)
			expected := map[string]int{"silob.invalid": 1}
			if tc.prior && tc.current {
				expected["silo.invalid"] = 1
			}
			require.Equal(t, expected, sends)
		})
	}
}

func TestPauseAndRequeueDuringAcceptedDispatch(t *testing.T) {
	ctx := t.Context()
	f := newPassFixture(t)
	save := f.pauseFirstServer(t, true)
	save(false)
	f.importTitle(t)
	f.now = f.now.Add(time.Minute)
	var sent atomic.Int32
	started, finish := make(chan struct{}), make(chan struct{})
	transport := dispatchTransport(func(r *http.Request) (*http.Response, error) {
		if r.Method == "GET" {
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"id":7,"title":"Test","tmdbId":7,"path":"/Movies/Test {tmdb-7}","hasFile":true,"movieFile":{"path":"/Movies/Test {tmdb-7}/movie.mkv","size":123}}`))}, nil
		}
		if r.URL.Host == "silo.invalid" && sent.Add(1) == 1 {
			close(started)
			<-finish
		}
		return &http.Response{StatusCode: 202, Body: http.NoBody}, nil
	})
	service := dispatch.New(f.db, 0, zerolog.Nop(), transport)
	done := make(chan error, 1)
	go func() { done <- service.Dispatch(ctx, f.now.Add(time.Hour)) }()
	select {
	case <-started:
	case err := <-done:
		t.Fatalf("no refresh: %v", err)
	}
	save(true)
	title := f.title()
	require.NoError(t, f.db.SaveArrPoll(ctx, f.source, f.now, []store.ArrEvent{{HistoryID: 2, TitleID: 7, TitleKey: title.Key, Type: "downloadFolderImported", Date: f.now, Payload: json.RawMessage(`{"data":{"importedPath":"/Movies/Test {tmdb-7}/extra.mkv"}}`)}}, []store.ArrTitle{title}, false))
	close(finish)
	require.NoError(t, <-done)
	f.now = f.now.Add(time.Minute)
	save(false)
	require.NoError(t, service.Dispatch(ctx, f.now.Add(time.Hour)))
	require.Equal(t, int32(1), sent.Load())
}

func TestPauseKeepsSeparateConfirmationRetry(t *testing.T) {
	for _, tc := range []struct {
		name                           string
		pauseInitial, replaced, manual bool
	}{
		{name: "initial send after resume", pauseInitial: true},
		{name: "retry held before pause"},
		{name: "replacement supersedes held retry", replaced: true},
		{name: "owner retries a mismatch", pauseInitial: true, manual: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			f := newAcceptanceFixture(t, "silo", time.Hour)
			remote := &retryRecoveryTransport{}
			size := "123"
			transport := dispatchTransport(func(r *http.Request) (*http.Response, error) {
				if r.URL.Host == "arr.invalid" {
					return recoveryResponse(http.StatusOK, `{"id":7,"title":"Test","tmdbId":7,"path":"/arr/Movies/Old {tmdb-7}","hasFile":true,"movieFile":{"path":"/arr/Movies/Old {tmdb-7}/movie.mkv","size":`+size+`}}`), nil
				}
				return remote.RoundTrip(r)
			})
			f.service = newRecoveryService(f, f.db, transport)
			save := func(paused, retries bool) {
				snap, err := f.db.GroupSettings(ctx, groups.Providers{})
				require.NoError(t, err)
				for id, c := range snap.Connections {
					if c.Kind == "silo" {
						snap.Settings.Connections[id] = groups.Uses{Refreshes: true, Paused: paused}
					}
				}
				snap.Settings.Groups[groups.Refreshes].Options[groups.Confirmation] = true
				snap.Settings.Groups[groups.Refreshes].Options[groups.Retries] = retries
				require.NoError(t, f.db.SaveGroupSettings(ctx, snap, snap.Settings))
			}
			save(false, true)
			f.save(t, 1, "downloadFolderImported", f.title(), map[string]any{"data": map[string]string{"importedPath": f.title().Files[0].Path}})
			if tc.pauseInitial {
				f.now = f.now.Add(30 * time.Second)
				save(true, true)
				f.now = f.now.Add(time.Minute)
				save(false, true)
			}
			f.dispatch(t)
			first := f.now
			f.now = first.Add(time.Hour)
			if tc.manual {
				save(false, false)
				require.NoError(t, f.service.Pass(ctx, f.now))
				row := f.records(t)[0]
				require.Equal(t, store.ConfirmationMismatch, row.State)
				save(false, true)
				remote.fail = true
				require.Error(t, f.service.RefreshNow(ctx, row.ServerID, store.UIRefreshTitleID(row)))
				remote.fail = false
				save(false, false)
				f.dispatch(t)
				require.Equal(t, 1, remote.accepted)
				save(false, true)
				f.dispatch(t)
				require.Equal(t, 2, remote.accepted)
				require.Equal(t, f.now, f.records(t)[0].FirstSentAt)
				return
			}
			remote.fail = true
			require.Error(t, f.service.Pass(ctx, f.now))
			require.Equal(t, int64(2), remote.posts.Load())
			if !tc.pauseInitial {
				save(true, true)
			}
			require.NoError(t, f.db.Close())
			var err error
			f.db, err = storetest.Open(ctx, f.database, store.WithClock(func() time.Time { return f.now }))
			require.NoError(t, err)
			f.service = newRecoveryService(f, f.db, transport)
			remote.fail = false
			f.now = first.Add(2 * time.Hour)
			save(false, false)
			f.dispatch(t)
			require.NoError(t, f.service.Pass(ctx, f.now))
			require.Equal(t, int64(2), remote.posts.Load())
			require.Equal(t, store.ConfirmationRetry, f.records(t)[0].State)
			held, err := f.db.HeldRefreshes(ctx)
			require.NoError(t, err)
			require.Len(t, held, 1)
			require.True(t, held[0].Retry)
			if tc.replaced {
				size = "456"
			}
			save(false, true)
			f.dispatch(t)
			recovered := f.now
			f.dispatch(t)
			held, err = f.db.HeldRefreshes(ctx)
			require.NoError(t, err)
			require.Empty(t, held)
			if tc.replaced {
				require.Equal(t, int64(2), remote.posts.Load())
				return
			}
			require.Equal(t, int64(3), remote.posts.Load())
			require.Equal(t, 2, remote.accepted)
			require.Equal(t, recovered, f.records(t)[0].RetryAt)
			require.Equal(t, first, f.records(t)[0].FirstSentAt)
		})
	}
}
