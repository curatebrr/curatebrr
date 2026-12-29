// SPDX-License-Identifier: GPL-2.0-or-later

package dispatch_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/health"
	"github.com/curatebrr/curatebrr/internal/store"
	"github.com/curatebrr/curatebrr/internal/store/storetest"
)

func TestRestartWithRecordedDestination(t *testing.T) {
	for _, tc := range []struct {
		name  string
		state store.ConfirmationState
		sends int
	}{
		{"receipt", store.ConfirmationPending, 0},
		{"confirmation disabled", store.ConfirmationSent, 0},
		{"new import", store.ConfirmationPending, 1},
		{"new server", store.ConfirmationPending, 1},
		{"shared with Lidarr", store.ConfirmationPending, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newPassFixture(t)
			ctx := t.Context()
			f.importTitle(t)
			server := f.siloServer(t)
			title := f.title()
			pending, err := f.db.PendingRefreshFolder(ctx, title.Path)
			require.NoError(t, err)
			targets, err := f.db.RefreshTargets(ctx, server, title.Path, pending)
			require.NoError(t, err)
			require.Len(t, targets, 1)
			targets[0].State = tc.state
			require.NoError(t, f.db.RecordRefreshSent(ctx, server, targets, f.now, false))
			switch tc.name {
			case "new import":
				event := store.ArrEvent{HistoryID: 2, TitleID: title.ID, TitleKey: title.Key, Type: "downloadFolderImported", Date: f.now, Payload: json.RawMessage(`{"data":{"importedPath":"/Movies/Test {tmdb-7}/movie.mkv"}}`)}
				require.NoError(t, f.db.SaveArrPoll(ctx, f.source, f.now, []store.ArrEvent{event}, []store.ArrTitle{title}, false))
			case "new server":
				server.URL = "http://replacement.invalid"
				_, err = f.db.UpdateConnection(ctx, server, nil)
				require.NoError(t, err)
			case "shared with Lidarr":
				music, err := f.db.CreateConnection(ctx, store.Connection{Kind: "lidarr", URL: "http://music.invalid", Uses: &groups.Uses{Refreshes: true}, Webhook: &store.WebhookCredentials{Username: "test", PasswordHash: "fixture"}}, "key")
				require.NoError(t, err)
				require.NoError(t, f.db.SaveLidarrWebhook(ctx, music, store.ArrEvent{Type: "Download", Date: f.now, Payload: json.RawMessage(`{}`)}, []string{title.Path}))
			}
			require.NoError(t, f.service.Dispatch(ctx, f.now.Add(time.Hour)))
			require.Equal(t, tc.sends, f.refreshes)
			pending, err = f.db.PendingRefreshes(ctx)
			require.NoError(t, err)
			require.Empty(t, pending)
		})
	}
}

type stopAfterReceipt struct{ *store.Store }

func (s stopAfterReceipt) RecordRefreshSent(ctx context.Context, server store.Connection, targets []store.RefreshConfirmation, at time.Time, gone bool, work ...store.RefreshWork) error {
	if err := s.Store.RecordRefreshSent(ctx, server, targets, at, gone, work...); err != nil {
		return err
	}
	return errors.New("stopped after receipt")
}

func TestInterruptedDelivery(t *testing.T) {
	for _, tc := range []struct {
		name                                                     string
		video, music, hold, pending, newMusic, newHold, replaced bool
		want                                                     int
	}{
		{name: "album", music: true, pending: true, want: 1},
		{name: "album and movie", music: true, video: true, pending: true, want: 1},
		{name: "same clock new activity during HTTP", video: true, music: true, pending: true, newMusic: true, want: 2},
		{name: "held movie", video: true, hold: true, want: 1},
		{name: "held album", music: true, hold: true, want: 1},
		{name: "held album and movie", video: true, music: true, hold: true, want: 1},
		{name: "pending also covers hold", video: true, music: true, hold: true, pending: true, want: 1},
		{name: "same clock new hold", video: true, hold: true, newHold: true, want: 2},
		{name: "album on a replaced server", music: true, pending: true, replaced: true, want: 2},
		{name: "held album on a replaced server", music: true, hold: true, replaced: true, want: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			f := newPassFixture(t)
			server := f.siloServer(t)
			var music store.Connection
			var err error
			save := func() error {
				return f.db.SaveLidarrWebhook(ctx, music, store.ArrEvent{Type: "Download", Date: f.now, Payload: json.RawMessage("{}")}, []string{f.title().Path})
			}
			if tc.music {
				music, err = f.db.CreateConnection(ctx, store.Connection{Kind: "lidarr", URL: "http://music.invalid", Uses: &groups.Uses{Refreshes: true}, Webhook: &store.WebhookCredentials{Username: "test", PasswordHash: "fixture"}}, "key")
				require.NoError(t, err)
				require.NoError(t, save())
			}
			if tc.video {
				f.importTitle(t)
			}
			if tc.hold {
				rows, err := f.db.PendingRefreshes(ctx)
				require.NoError(t, err)
				require.NoError(t, f.db.HoldPendingRefresh(ctx, server, rows))
				if !tc.pending {
					require.NoError(t, f.db.CompleteRefresh(ctx, rows, []store.Connection{server}))
				}
			}
			calls, host := 0, ""
			transport := dispatchTransport(func(r *http.Request) (*http.Response, error) {
				calls++
				host = r.URL.Host
				if calls == 1 && tc.newMusic {
					if err := save(); err != nil {
						return nil, err
					}
				}
				return &http.Response{StatusCode: http.StatusAccepted, Body: http.NoBody}, nil
			})
			first := newDispatcher(t, stopAfterReceipt{f.db}, 0, zerolog.Nop(), transport)
			require.ErrorContains(t, first.Dispatch(ctx, f.now), "stopped after receipt")
			require.Equal(t, 1, calls)
			if tc.newHold {
				require.NoError(t, f.db.HoldRefresh(ctx, server, f.title().Path, f.now))
			}
			require.NoError(t, health.New(f.db, "", zerolog.Nop(), nil).Observe(ctx, server, context.DeadlineExceeded))
			failures, wantHost := 1, "silo.invalid"
			if tc.replaced {
				wantHost = "replacement.invalid"
				server.URL = "http://" + wantHost
				_, err = f.db.UpdateConnection(ctx, server, nil)
				require.NoError(t, err)
			}
			if tc.want > 1 {
				failures = 0
			}
			// A pending delivery can also have a hold. The scheduler won't
			// claim that hold until the pending row has been retired.
			for range 2 {
				require.NoError(t, f.db.Close())
				f.db, err = storetest.Open(ctx, f.dbPath)
				require.NoError(t, err)
				resumed := newDispatcher(t, f.db, 0, zerolog.Nop(), transport)
				require.NoError(t, resumed.Dispatch(ctx, f.now))
				require.Equal(t, tc.want, calls)
				require.Equal(t, wantHost, host)
				status, err := f.db.ServerHealth(ctx, server.ID)
				require.NoError(t, err)
				require.Equal(t, failures, status.Failures, "only a new answer from the server clears its earlier failure")
			}
			rows, err := f.db.PendingRefreshes(ctx)
			require.NoError(t, err)
			require.Empty(t, rows)
			held, err := f.db.HeldRefreshes(ctx)
			require.NoError(t, err)
			require.Empty(t, held)
			if tc.music {
				receipts, err := f.db.LidarrSent(ctx)
				require.NoError(t, err)
				require.Len(t, receipts, 1)
			}
		})
	}
}

func TestUpgradeKeepsReservedRetry(t *testing.T) {
	ctx := t.Context()
	f := newAcceptanceFixture(t, "silo", time.Hour)
	remote := &retryRecoveryTransport{}
	f.service = newRecoveryService(f, f.db, remote)
	title := f.title()
	f.save(t, 1, "downloadFolderImported", title, map[string]any{"data": map[string]string{"importedPath": title.Files[0].Path}})
	f.dispatch(t)
	f.now = f.now.Add(time.Hour)
	remote.fail = true
	require.Error(t, f.service.Pass(ctx, f.now))
	remote.fail = false
	require.Equal(t, store.ConfirmationRetry, f.records(t)[0].State)

	other := title
	other.ID, other.Files = 8, []store.ArrFile{{Path: title.Path + "/other.mkv", Size: 456}}
	f.save(t, 2, "downloadFolderImported", other, map[string]any{"data": map[string]string{"importedPath": other.Files[0].Path}})
	pending, err := f.db.PendingRefreshFolder(ctx, title.Path)
	require.NoError(t, err)
	server, err := f.db.Connection(ctx, f.records(t)[0].ServerID)
	require.NoError(t, err)
	targets, err := f.db.RefreshTargets(ctx, server, title.Path, pending)
	require.NoError(t, err)
	require.Len(t, targets, 2)
	imported := f.now
	require.NoError(t, f.db.RecordRefreshSent(ctx, server, targets, imported, false))

	f.now = f.now.Add(2 * time.Minute)
	recovered := f.now
	for range 2 {
		require.NoError(t, f.db.Close())
		f.db, err = storetest.Open(ctx, f.database, store.WithClock(func() time.Time { return f.now }))
		require.NoError(t, err)
		f.service = newRecoveryService(f, f.db, remote)
		require.NoError(t, f.service.Dispatch(ctx, f.now))
		require.Equal(t, 2, remote.accepted, "an import accepted before queue receipts existed cannot pay for the reserved retry")
		for _, row := range f.records(t) {
			if row.TitleID == title.ID {
				require.Equal(t, recovered, row.RetryAt)
			} else {
				require.Equal(t, imported, row.FirstSentAt)
			}
		}
		f.now = f.now.Add(time.Minute)
	}
}

func (f *passFixture) siloServer(t *testing.T) store.Connection {
	t.Helper()
	servers, err := f.db.Connections(t.Context())
	require.NoError(t, err)
	for _, c := range servers {
		if c.Kind == "silo" {
			return c
		}
	}
	t.Fatal("missing Silo fixture")
	return store.Connection{}
}

func TestPausedAlbumAfterReceipt(t *testing.T) {
	for _, tc := range []struct {
		name  string
		steps []string
		want  int
	}{
		{"reply during pause", []string{"pause", "two", "reply", "resume"}, 0},
		{"reply after second pause", []string{"pause", "two", "resume", "pause", "three", "resume", "reply"}, 0},
		{"reply after fresh import", []string{"pause", "two", "resume", "three", "reply"}, 1},
		{"same source", []string{"pause", "tick", "two", "tick", "resume"}, 0},
		{"before pause at import time", []string{"before", "pause", "tick", "two", "tick", "resume"}, 1},
		{"immediate repause", []string{"pause", "tick", "two", "tick", "resume", "three", "pause", "tick", "resume"}, 1},
		{"resume at import time", []string{"pause", "tick", "two", "resume"}, 0},
		{"second pause", []string{"pause", "tick", "two", "resume", "tick", "pause", "tick", "three", "tick", "resume"}, 0},
		{"new import at resume time", []string{"pause", "tick", "two", "resume", "three"}, 1},
		{"another source", []string{"pause", "switch", "tick", "two", "tick", "resume"}, 0},
		{"fresh after resume", []string{"pause", "switch", "tick", "two", "tick", "resume", "tick", "three"}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			f := newPassFixture(t)
			server := f.siloServer(t)
			pause := f.pauseFirstServer(t, true)
			pause(false)
			folder := f.title().Path
			source := func(url string) store.Connection {
				c, err := f.db.CreateConnection(ctx, store.Connection{Kind: "lidarr", URL: url, Uses: &groups.Uses{Refreshes: true}, Webhook: &store.WebhookCredentials{Username: "test", PasswordHash: "fixture"}}, "key")
				require.NoError(t, err)
				return c
			}
			music := source("http://music.invalid")
			album := func(id string) {
				require.NoError(t, f.db.SaveLidarrWebhook(ctx, music, store.ArrEvent{Type: "Download", Date: f.now, Payload: json.RawMessage(`{"album":{"mbId":"` + id + `"}}`)}, []string{folder}))
			}
			f.now = f.now.Add(time.Minute)
			album("one")
			rows, err := f.db.PendingRefreshes(ctx)
			require.NoError(t, err)
			reply := func() {
				require.NoError(t, f.db.RecordRefreshSent(ctx, server, nil, f.now, false, store.RefreshWork{Pending: rows}))
			}
			if !slices.Contains(tc.steps, "reply") {
				reply()
			}
			f.now = f.now.Add(time.Minute)
			// Adjacent actions commit in order at the same wall clock time.
			for _, step := range tc.steps {
				switch step {
				case "pause", "resume":
					pause(step == "pause")
				case "reply":
					reply()
				case "tick":
					f.now = f.now.Add(time.Minute)
				case "switch":
					music = source("http://other.invalid")
				case "before", "two", "three":
					album(step)
				default:
					t.Fatalf("unknown step %q", step)
				}
			}
			f.now = f.now.Add(time.Hour)
			var a, b atomic.Int32
			transport := dispatchTransport(func(r *http.Request) (*http.Response, error) {
				if r.Method != http.MethodPost {
					return recoveryResponse(http.StatusOK, `[{"foreignAlbumId":"one"},{"foreignAlbumId":"before"},{"foreignAlbumId":"two"},{"foreignAlbumId":"three"}]`), nil
				}
				if r.URL.Host == "silo.invalid" {
					a.Add(1)
				} else {
					b.Add(1)
				}
				return &http.Response{StatusCode: http.StatusAccepted, Body: http.NoBody}, nil
			})
			resumed := newDispatcher(t, f.db, 0, zerolog.Nop(), transport)
			require.NoError(t, resumed.Dispatch(ctx, f.now))
			require.EqualValues(t, tc.want, a.Load())
			require.EqualValues(t, 1, b.Load())
		})
	}
}

func TestAlbumWithRecordedVideo(t *testing.T) {
	for _, tc := range []struct {
		name              string
		duringPause, hold bool
		want              int
	}{
		{"new album", false, false, 1},
		{"held album", false, true, 1},
		{"excluded album", true, false, 0},
		{"excluded while held", true, true, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			f := newPassFixture(t)
			server := f.siloServer(t)
			pause := f.pauseFirstServer(t, true)
			pause(false)
			music, err := f.db.CreateConnection(ctx, store.Connection{Kind: "lidarr", URL: "http://music.invalid", Uses: &groups.Uses{Refreshes: true}, Webhook: &store.WebhookCredentials{Username: "test", PasswordHash: "fixture"}}, "key")
			require.NoError(t, err)
			f.now = f.now.Add(time.Minute)
			f.importTitle(t)
			rows, err := f.db.PendingRefreshes(ctx)
			require.NoError(t, err)
			targets, err := f.db.RefreshTargets(ctx, server, f.title().Path, rows)
			require.NoError(t, err)
			require.Len(t, targets, 1)
			require.NoError(t, f.db.RecordRefreshSent(ctx, server, targets, f.now, false, store.RefreshWork{Pending: rows}))
			if tc.duringPause {
				pause(true)
			}
			require.NoError(t, f.db.SaveLidarrWebhook(ctx, music, store.ArrEvent{Type: "Download", Date: f.now, Payload: json.RawMessage(`{"album":{"mbId":"one"}}`)}, []string{f.title().Path}))
			if !tc.duringPause {
				pause(true)
			}
			var calls atomic.Int32
			transport := dispatchTransport(func(r *http.Request) (*http.Response, error) {
				if r.Method != http.MethodPost {
					return recoveryResponse(http.StatusOK, `[{"foreignAlbumId":"one"}]`), nil
				}
				if r.URL.Host == "silo.invalid" {
					calls.Add(1)
				}
				return recoveryResponse(http.StatusAccepted, ""), nil
			})
			if tc.hold {
				require.NoError(t, newDispatcher(t, f.db, 0, zerolog.Nop(), transport).Dispatch(ctx, f.now))
				require.Zero(t, calls.Load())
			}
			f.now = f.now.Add(time.Minute)
			pause(false)
			require.NoError(t, f.db.Close())
			f.db, err = storetest.Open(ctx, f.dbPath)
			require.NoError(t, err)
			resumed := newDispatcher(t, f.db, 0, zerolog.Nop(), transport)
			for range 2 {
				require.NoError(t, resumed.Dispatch(ctx, f.now.Add(time.Hour)))
			}
			require.EqualValues(t, tc.want, calls.Load())
		})
	}
}

// The first Lidarr has a receipt but its row hasn't been retired yet.
// Only the other source can justify a refresh after a pause.
func TestAlbumSourceRecovery(t *testing.T) {
	for _, tc := range []struct {
		name string
		held bool
		want int
	}{
		{"missing", false, 0},
		{"unavailable then missing", false, 0},
		{"another eligible album", false, 1},
		{"missing", true, 0},
		{"unavailable then missing", true, 0},
		{"another eligible album", true, 1},
		{"deleted", true, 1},
		{"moved", true, 1},
	} {
		route := "pending"
		if tc.held {
			route = "held"
		}
		t.Run(route+"/"+tc.name, func(t *testing.T) {
			ctx := t.Context()
			f := newPassFixture(t)
			server := f.siloServer(t)
			pause := f.pauseFirstServer(t, true)
			pause(false)
			source := func(name string) store.Connection {
				c, err := f.db.CreateConnection(ctx, store.Connection{Kind: "lidarr", URL: "http://" + name + ".invalid", Uses: &groups.Uses{Refreshes: true}, Webhook: &store.WebhookCredentials{Username: name, PasswordHash: "fixture"}}, "key")
				require.NoError(t, err)
				return c
			}
			album := func(c store.Connection, id string) {
				f.now = f.now.Add(time.Minute)
				require.NoError(t, f.db.SaveLidarrWebhook(ctx, c, store.ArrEvent{Type: "Download", Date: f.now, Payload: json.RawMessage(`{"album":{"mbId":"` + id + `"}}`)}, []string{f.title().Path}))
			}
			album(source("paid"), "one")
			rows, err := f.db.PendingRefreshes(ctx)
			require.NoError(t, err)
			require.NoError(t, f.db.RecordRefreshSent(ctx, server, nil, f.now, false, store.RefreshWork{Pending: rows}))
			other := source("other")
			album(other, "two")
			if tc.name == "another eligible album" {
				album(other, "three")
			}
			f.now = f.now.Add(time.Minute)
			pause(true)
			rows, err = f.db.PendingRefreshes(ctx)
			require.NoError(t, err)
			if tc.held {
				require.NoError(t, f.db.HoldPendingRefresh(ctx, server, rows))
				require.NoError(t, f.db.CompleteRefresh(ctx, rows, []store.Connection{server}))
			}
			switch tc.name {
			case "deleted":
				require.NoError(t, f.db.DeleteConnection(ctx, other.ID))
			case "moved":
				other.URL = "http://moved.invalid"
				key := "changed"
				_, err = f.db.UpdateConnection(ctx, other, &key)
				require.NoError(t, err)
			}
			f.now = f.now.Add(time.Minute)
			pause(false)
			var calls, paidReads atomic.Int32
			var unavailable atomic.Bool
			unavailable.Store(tc.name == "unavailable then missing")
			transport := dispatchTransport(func(r *http.Request) (*http.Response, error) {
				if r.Method == http.MethodPost {
					if r.URL.Host == "silo.invalid" {
						calls.Add(1)
					}
					return recoveryResponse(http.StatusAccepted, ""), nil
				}
				if r.URL.Host == "paid.invalid" {
					paidReads.Add(1)
					return recoveryResponse(http.StatusOK, `[{"foreignAlbumId":"one"}]`), nil
				}
				if unavailable.Load() {
					return recoveryResponse(http.StatusServiceUnavailable, ""), nil
				}
				return recoveryResponse(http.StatusOK, `[{"foreignAlbumId":"three"}]`), nil
			})
			run := func() error {
				require.NoError(t, f.db.Close())
				f.now = f.now.Add(time.Hour)
				f.db, err = storetest.Open(ctx, f.dbPath, store.WithClock(func() time.Time { return f.now }))
				require.NoError(t, err)
				return newDispatcher(t, f.db, 0, zerolog.Nop(), transport).Dispatch(ctx, f.now)
			}
			if unavailable.Load() {
				require.Error(t, run())
				require.Zero(t, calls.Load())
				held, err := f.db.HeldRefreshes(ctx)
				require.NoError(t, err)
				require.Len(t, held, 1)
				unavailable.Store(false)
			}
			require.NoError(t, run())
			require.NoError(t, run())
			require.EqualValues(t, tc.want, calls.Load())
			require.Zero(t, paidReads.Load())
			held, err := f.db.HeldRefreshes(ctx)
			require.NoError(t, err)
			require.Empty(t, held)
		})
	}
}
