// SPDX-License-Identifier: GPL-2.0-or-later

package dispatch_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
	"github.com/curatebrr/curatebrr/internal/store/storetest"
)

// owedFixture drives imports, pauses and source edits for one shared folder.
// albums holds what each Lidarr address currently reports.
type owedFixture struct {
	*passFixture
	music  store.Connection
	pause  func(bool)
	albums map[string][]string
	down   bool
	gone   bool
	failed bool
	sends  int
	reads  []string
	onSend func()
}

func newOwedFixture(t *testing.T) *owedFixture {
	t.Helper()
	f := &owedFixture{passFixture: newPassFixture(t), albums: map[string][]string{}}
	f.pause = f.pauseFirstServer(t, true)
	f.pause(false)
	f.music = f.lidarr(t, "music")
	return f
}

func (f *owedFixture) lidarr(t *testing.T, name string) store.Connection {
	t.Helper()
	c, err := f.db.CreateConnection(t.Context(), store.Connection{Kind: "lidarr", URL: "http://" + name + ".invalid", Uses: &groups.Uses{Refreshes: true}, Webhook: &store.WebhookCredentials{Username: name, PasswordHash: "fixture"}}, "key")
	require.NoError(t, err)
	return c
}

// pausable returns the server that setPaused acts on, not the second Silo.
func (f *owedFixture) pausable(t *testing.T) store.Connection {
	t.Helper()
	all, err := f.db.Connections(t.Context())
	require.NoError(t, err)
	i := slices.IndexFunc(all, func(c store.Connection) bool { return c.URL == "http://silo.invalid" })
	require.NotEqual(t, -1, i)
	return all[i]
}

func (f *owedFixture) album(t *testing.T, c store.Connection, id string) {
	t.Helper()
	f.now = f.now.Add(time.Minute)
	f.albums[c.URL] = append(f.albums[c.URL], id)
	require.NoError(t, f.db.SaveLidarrWebhook(t.Context(), c, store.ArrEvent{Type: "Download", Date: f.now, Payload: json.RawMessage(`{"album":{"mbId":"` + id + `"}}`)}, []string{f.title().Path}))
}

func (f *owedFixture) remove(c store.Connection, id string) {
	f.albums[c.URL] = slices.DeleteFunc(f.albums[c.URL], func(a string) bool { return a == id })
}

func (f *owedFixture) replace(t *testing.T, name string) {
	t.Helper()
	f.music.URL = "http://" + name + ".invalid"
	key := "changed"
	c, err := f.db.UpdateConnection(t.Context(), f.music, &key)
	require.NoError(t, err)
	f.music = c
}

func (f *owedFixture) setPaused(paused bool) {
	f.now = f.now.Add(time.Minute)
	f.pause(paused)
}

func (f *owedFixture) restart(t *testing.T) {
	t.Helper()
	require.NoError(t, f.db.Close())
	var err error
	f.db, err = storetest.Open(t.Context(), f.dbPath, store.WithClock(func() time.Time { return f.now }))
	require.NoError(t, err)
}

func (f *owedFixture) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Method == http.MethodPost {
		if r.URL.Host == "silo.invalid" {
			if during := f.onSend; during != nil {
				f.onSend = nil
				during()
			}
			if f.failed {
				return recoveryResponse(http.StatusServiceUnavailable, ""), nil
			}
			f.sends++
		}
		return recoveryResponse(http.StatusAccepted, ""), nil
	}
	if r.URL.Host == "radarr.invalid" {
		if f.gone {
			return recoveryResponse(http.StatusNotFound, ""), nil
		}
		return recoveryResponse(http.StatusOK, `{"id":7,"title":"Test","tmdbId":7,"path":"/Movies/Test {tmdb-7}","hasFile":true,"movieFile":{"path":"/Movies/Test {tmdb-7}/movie.mkv","size":123}}`), nil
	}
	id := r.URL.Query().Get("foreignAlbumId")
	f.reads = append(f.reads, strings.TrimSuffix(r.URL.Host, ".invalid")+"/"+id)
	if f.down {
		return recoveryResponse(http.StatusServiceUnavailable, ""), nil
	}
	if slices.Contains(f.albums["http://"+r.URL.Host], id) {
		return recoveryResponse(http.StatusOK, `[{"foreignAlbumId":"`+id+`"}]`), nil
	}
	return recoveryResponse(http.StatusOK, `[]`), nil
}

func (f *owedFixture) dispatch(t *testing.T) error {
	t.Helper()
	f.now = f.now.Add(time.Hour)
	return newDispatcher(t, f.db, 0, zerolog.Nop(), f).Dispatch(t.Context(), f.now)
}

func (f *owedFixture) settled(t *testing.T) {
	t.Helper()
	pending, err := f.db.PendingRefreshes(t.Context())
	require.NoError(t, err)
	require.Empty(t, pending)
	held, err := f.db.HeldRefreshes(t.Context())
	require.NoError(t, err)
	require.Empty(t, held)
}

func TestHeldAlbumSurvivesReplacedLidarr(t *testing.T) {
	for _, restart := range []bool{false, true} {
		for _, tc := range []struct{ name, second string }{
			{"second album removed", "removed"},
			{"second album present", "present"},
			{"no second album", "none"},
		} {
			name := tc.name
			if restart {
				name += " after restart"
			}
			t.Run(name, func(t *testing.T) {
				f := newOwedFixture(t)
				f.album(t, f.music, "b1")
				f.setPaused(true)
				require.NoError(t, f.dispatch(t))
				require.Zero(t, f.sends)
				f.replace(t, "replacement")
				if tc.second != "none" {
					f.album(t, f.music, "b2")
				}
				if tc.second == "removed" {
					f.remove(f.music, "b2")
				}
				if restart {
					f.restart(t)
				}
				f.setPaused(false)
				for range 3 {
					require.NoError(t, f.dispatch(t))
				}
				require.Equal(t, 1, f.sends)
				require.Empty(t, f.reads, "the replacement cannot answer for the old installation")
				f.settled(t)
			})
		}
	}
}

func TestPausedAlbumChecksOnlyWhatIsOwed(t *testing.T) {
	for _, held := range []bool{false, true} {
		for _, restart := range []bool{false, true} {
			for _, tc := range []struct {
				name string
				want int
			}{
				{"removed", 0},
				{"present", 1},
				{"unavailable then removed", 0},
				{"two owed and one remains", 1},
			} {
				name := "pending/" + tc.name
				if held {
					name = "held/" + tc.name
				}
				if restart {
					name += " after restart"
				}
				t.Run(name, func(t *testing.T) {
					f := newOwedFixture(t)
					f.album(t, f.music, "a")
					require.NoError(t, f.dispatch(t))
					require.Equal(t, 1, f.sends)
					f.album(t, f.music, "b")
					if tc.name == "two owed and one remains" {
						f.album(t, f.music, "c")
					}
					f.setPaused(true)
					if held {
						require.NoError(t, f.dispatch(t))
					}
					if tc.name != "present" {
						f.remove(f.music, "b")
					}
					if restart {
						f.restart(t)
					}
					f.setPaused(false)
					if tc.name == "unavailable then removed" {
						f.down = true
						require.Error(t, f.dispatch(t))
						require.Equal(t, 1, f.sends)
						rows, err := f.db.HeldRefreshes(t.Context())
						require.NoError(t, err)
						require.Len(t, rows, 1)
						f.down = false
					}
					for range 3 {
						require.NoError(t, f.dispatch(t))
					}
					require.Equal(t, 1+tc.want, f.sends)
					require.NotContains(t, f.reads, "music/a")
					f.settled(t)
				})
			}
		}
	}
}

func TestReplacedLidarrDropsPendingAlbum(t *testing.T) {
	f := newOwedFixture(t)
	f.album(t, f.music, "b1")
	f.setPaused(true)
	f.replace(t, "replacement")
	f.album(t, f.music, "b2")
	f.setPaused(false)
	for range 2 {
		require.NoError(t, f.dispatch(t))
	}
	require.Zero(t, f.sends, "work never held by the server ends with its installation")
	require.Empty(t, f.reads)
	f.settled(t)
}

func TestOwedAlbumInSharedFolder(t *testing.T) {
	for _, held := range []bool{false, true} {
		for _, tc := range []struct {
			name  string
			setup func(*testing.T, *owedFixture)
			reads []string
			want  int
		}{
			{"paid album from another Lidarr", func(t *testing.T, f *owedFixture) {
				f.album(t, f.lidarr(t, "other"), "a")
				require.NoError(t, f.dispatch(t))
				f.album(t, f.music, "b")
				f.remove(f.music, "b")
			}, []string{"music/b"}, 1},
			{"same album owed by both and one remains", func(t *testing.T, f *owedFixture) {
				other := f.lidarr(t, "other")
				f.album(t, f.music, "b")
				f.album(t, other, "b")
				f.remove(f.music, "b")
			}, nil, 1},
			{"video still current", func(t *testing.T, f *owedFixture) {
				f.importTitle(t)
				f.album(t, f.music, "b")
				f.remove(f.music, "b")
			}, []string{}, 1},
		} {
			name := "pending/" + tc.name
			if held {
				name = "held/" + tc.name
			}
			t.Run(name, func(t *testing.T) {
				f := newOwedFixture(t)
				tc.setup(t, f)
				f.setPaused(true)
				if held {
					require.NoError(t, f.dispatch(t))
				}
				f.setPaused(false)
				for range 2 {
					require.NoError(t, f.dispatch(t))
				}
				require.Equal(t, tc.want, f.sends)
				if tc.reads != nil {
					require.ElementsMatch(t, tc.reads, f.reads)
				}
				f.settled(t)
			})
		}
	}
}

// An import can replace the queue row while the server is still answering for
// the album before it. The answer pays for that album and not for the new one.
// The held video has no target left to recheck once Radarr is replaced. An
// album that owes nothing must not decide for it.
func TestHeldVideoSurvivesRemovedPaidAlbum(t *testing.T) {
	f := newOwedFixture(t)
	f.album(t, f.music, "a")
	require.NoError(t, f.dispatch(t))
	f.importTitle(t)
	f.setPaused(true)
	require.NoError(t, f.dispatch(t))
	f.source.URL = "http://radarr-two.invalid"
	key := "changed"
	_, err := f.db.UpdateConnection(t.Context(), f.source, &key)
	require.NoError(t, err)
	f.remove(f.music, "a")
	f.setPaused(false)
	for range 2 {
		require.NoError(t, f.dispatch(t))
	}
	require.Equal(t, 2, f.sends)
	require.Empty(t, f.reads)
	f.settled(t)
}

func TestAnswerPaysOnlyForAlbumsItCovered(t *testing.T) {
	for _, tc := range []struct {
		name, during, remove string
		want                 int
	}{
		{"new album removed", "b", "b", 1},
		{"new album present", "b", "", 2},
		{"same album imported again", "a", "", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newOwedFixture(t)
			f.album(t, f.music, "a")
			f.onSend = func() { f.album(t, f.music, tc.during) }
			require.NoError(t, f.dispatch(t))
			require.Equal(t, 1, f.sends)
			f.setPaused(true)
			f.remove(f.music, tc.remove)
			f.setPaused(false)
			for range 2 {
				require.NoError(t, f.dispatch(t))
			}
			require.Equal(t, tc.want, f.sends)
			require.Equal(t, []string{"music/" + tc.during}, f.reads)
			f.settled(t)
		})
	}
}

// v0.2.3 stopped at schema 57. Its rows name the source but not the albums.
func TestUpgradeKeepsAlbumWithoutDetail(t *testing.T) {
	for _, tc := range []struct {
		name           string
		held, replaced bool
		removed        []string
		importedAfter  string
		removedAfter   string
		unavailable    bool
		want           int
	}{
		{name: "held album present", held: true, want: 1},
		{name: "pending album present", want: 1},
		{name: "held albums all removed", held: true, removed: []string{"a", "b"}},
		{name: "pending albums all removed", removed: []string{"a", "b"}},
		{name: "held album unavailable", held: true, unavailable: true, want: 1},
		{name: "held for a replaced Lidarr", held: true, replaced: true, removed: []string{"b2"}, want: 1},
		{name: "pending gains an album that is removed", importedAfter: "c", removedAfter: "c", want: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newOwedFixture(t)
			f.album(t, f.music, "a")
			require.NoError(t, f.dispatch(t))
			f.album(t, f.music, "b")
			f.setPaused(true)
			if tc.held {
				require.NoError(t, f.dispatch(t))
			}
			if tc.replaced {
				f.replace(t, "replacement")
				f.album(t, f.music, "b2")
			}
			require.NoError(t, f.db.Close())
			storetest.DowngradeTo57(t, f.dbPath)
			var err error
			f.db, err = storetest.Open(t.Context(), f.dbPath, store.WithClock(func() time.Time { return f.now }))
			require.NoError(t, err)
			for _, id := range tc.removed {
				f.remove(f.music, id)
			}
			f.setPaused(false)
			if tc.importedAfter != "" {
				f.album(t, f.music, tc.importedAfter)
				f.setPaused(true)
				f.remove(f.music, tc.removedAfter)
				f.setPaused(false)
			}
			if tc.unavailable {
				f.down = true
				require.Error(t, f.dispatch(t))
				require.Equal(t, 1, f.sends)
				f.down = false
			}
			for range 2 {
				require.NoError(t, f.dispatch(t))
			}
			require.Equal(t, 1+tc.want, f.sends)
			f.settled(t)
		})
	}
}

// Before 0056 a hold named no source at all. v0.2.3 carried such rows along.
func TestUpgradeKeepsHoldWithoutSource(t *testing.T) {
	for _, tc := range []struct {
		name    string
		older   bool
		deleted bool
		video   bool
		noAlbum bool
		second  string
		removed []string
		want    int
	}{
		{name: "same Lidarr", older: true, second: "music", removed: []string{"b"}, want: 1},
		{name: "second Lidarr", older: true, second: "other", removed: []string{"b"}, want: 1},
		{name: "first Lidarr deleted", older: true, deleted: true, second: "other", removed: []string{"b"}, want: 1},
		{name: "shared video gone", older: true, video: true, want: 1},
		{name: "video only", older: true, video: true, noAlbum: true},
		{name: "every album removed", older: true, second: "music", removed: []string{"a", "b"}},
		{name: "current hold without albums", second: "music", removed: []string{"b"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newOwedFixture(t)
			second := f.music
			if tc.second == "other" {
				second = f.lidarr(t, tc.second)
			}
			if !tc.noAlbum {
				f.album(t, f.music, "a")
			}
			require.NoError(t, f.dispatch(t))
			sent := f.sends
			if tc.video {
				f.importTitle(t)
			}
			f.setPaused(true)
			require.NoError(t, f.dispatch(t))
			require.NoError(t, f.db.HoldRefresh(t.Context(), f.pausable(t), f.title().Path, f.now))
			f.setPaused(false)
			if tc.older {
				require.NoError(t, f.db.Close())
				storetest.DowngradeTo57(t, f.dbPath)
				var err error
				f.db, err = storetest.Open(t.Context(), f.dbPath, store.WithClock(func() time.Time { return f.now }))
				require.NoError(t, err)
			}
			if tc.deleted {
				require.NoError(t, f.db.DeleteConnection(t.Context(), f.music.ID))
			}
			f.gone = tc.video
			if tc.second != "" {
				f.album(t, second, "b")
			}
			f.setPaused(true)
			require.NoError(t, f.dispatch(t))
			for _, id := range tc.removed {
				f.remove(f.music, id)
				f.remove(second, id)
			}
			f.restart(t)
			f.setPaused(false)
			for range 2 {
				require.NoError(t, f.dispatch(t))
			}
			require.Equal(t, sent+tc.want, f.sends)
			f.settled(t)
		})
	}
}

func TestFailedSendKeepsAlbumWhenAnotherSourceImports(t *testing.T) {
	for _, tc := range []struct {
		name    string
		removed []string
		want    int
	}{
		{"second album removed", []string{"b"}, 1},
		{"both removed", []string{"a", "b"}, 0},
		{"both present", nil, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newOwedFixture(t)
			other := f.lidarr(t, "other")
			f.album(t, f.music, "a")
			f.failed = true
			f.onSend = func() { f.album(t, other, "b") }
			require.Error(t, f.dispatch(t))
			f.failed = false
			f.setPaused(true)
			for _, id := range tc.removed {
				f.remove(f.music, id)
				f.remove(other, id)
			}
			f.restart(t)
			f.setPaused(false)
			for range 3 {
				require.NoError(t, f.dispatch(t))
			}
			require.Equal(t, tc.want, f.sends)
			f.settled(t)
		})
	}
}

func TestFailedSendSkipsPaidAlbum(t *testing.T) {
	f := newOwedFixture(t)
	other := f.lidarr(t, "other")
	f.album(t, f.music, "a")
	f.now = f.now.Add(time.Hour)
	require.Error(t, newDispatcher(t, stopAfterReceipt{Store: f.db}, 0, zerolog.Nop(), f).Dispatch(t.Context(), f.now))
	require.Equal(t, 1, f.sends)
	f.restart(t)
	f.album(t, other, "b")
	f.onSend = func() { f.album(t, other, "b") }
	f.failed = true
	require.Error(t, f.dispatch(t))
	f.failed = false
	f.setPaused(true)
	f.remove(other, "b")
	f.setPaused(false)
	for range 3 {
		require.NoError(t, f.dispatch(t))
	}
	require.Equal(t, 1, f.sends)
	f.settled(t)
}

// movingLidarr changes a connection between reading its albums and its address.
type movingLidarr struct {
	*store.Store
	ids  []string
	move func()
}

func (s *movingLidarr) ConnectionWithCredential(ctx context.Context, id string) (store.Connection, string, error) {
	if move := s.move; slices.Contains(s.ids, id) && move != nil {
		s.move = nil
		move()
	}
	return s.Store.ConnectionWithCredential(ctx, id)
}

func TestLidarrReplacedDuringRecheckIsNotAsked(t *testing.T) {
	for _, tc := range []struct {
		name  string
		held  bool
		other string
		want  int
	}{
		{name: "pending work ends"},
		{name: "held work stays owed", held: true, want: 1},
		{name: "second Lidarr imported during the pause", other: "paused"},
		{name: "second Lidarr removed its album", other: "removed"},
		{name: "second Lidarr is still owed", other: "owed", want: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newOwedFixture(t)
			second := f.lidarr(t, "other")
			f.album(t, f.music, "a")
			if tc.other == "removed" || tc.other == "owed" {
				f.album(t, second, "b")
			}
			f.setPaused(true)
			if tc.held {
				require.NoError(t, f.dispatch(t))
			}
			if tc.other == "paused" {
				f.album(t, second, "b")
			}
			if tc.other == "removed" {
				f.remove(second, "b")
			}
			f.setPaused(false)
			db := &movingLidarr{Store: f.db, ids: []string{f.music.ID, second.ID}, move: func() { f.replace(t, "replacement") }}
			f.now = f.now.Add(time.Hour)
			require.NoError(t, newDispatcher(t, db, 0, zerolog.Nop(), f).Dispatch(t.Context(), f.now))
			require.Nil(t, db.move)
			require.NoError(t, f.dispatch(t))
			require.NotContains(t, f.reads, "replacement/a")
			require.Equal(t, tc.want, f.sends)
			f.settled(t)
		})
	}
}

// movedAt replaces Lidarr just before the numbered call to one store read.
type movedAt struct {
	*store.Store
	read  string
	calls atomic.Int32
	nth   int32
	move  func()
}

func (s *movedAt) at(read string, server store.Connection) {
	if read == s.read && server.URL == "http://silo.invalid" && s.calls.Add(1) == s.nth {
		s.move()
	}
}

func (s *movedAt) PendingRefreshes(ctx context.Context) ([]store.PendingRefresh, error) {
	rows, err := s.Store.PendingRefreshes(ctx)
	s.at("queue", store.Connection{URL: "http://silo.invalid"})
	return rows, err
}

func (s *movedAt) RefreshTargets(ctx context.Context, server store.Connection, folder string, observed []store.PendingRefresh) ([]store.RefreshConfirmation, error) {
	s.at("targets", server)
	return s.Store.RefreshTargets(ctx, server, folder, observed)
}

func (s *movedAt) PendingReceipt(ctx context.Context, server store.Connection, pending []store.PendingRefresh) (*store.RefreshReceipt, error) {
	s.at("receipt", server)
	return s.Store.PendingReceipt(ctx, server, pending)
}

func (s *movedAt) PendingAlbums(ctx context.Context, server store.Connection, pending []store.PendingRefresh) (store.AlbumWork, error) {
	s.at("albums", server)
	return s.Store.PendingAlbums(ctx, server, pending)
}

func TestLidarrReplacedAnywhereInAPassEndsPendingWork(t *testing.T) {
	for _, paid := range []bool{false, true} {
		for _, point := range []struct {
			read string
			nth  int32
		}{{"queue", 1}, {"targets", 1}, {"receipt", 1}, {"targets", 2}, {"receipt", 2}, {"albums", 1}} {
			name := fmt.Sprintf("other paused, %s %d", point.read, point.nth)
			if paid {
				name = fmt.Sprintf("other paid, %s %d", point.read, point.nth)
			}
			t.Run(name, func(t *testing.T) {
				f := newOwedFixture(t)
				second := f.lidarr(t, "other")
				if paid {
					f.album(t, second, "b")
					require.NoError(t, f.dispatch(t))
				}
				f.album(t, f.music, "a")
				f.setPaused(true)
				if !paid {
					f.album(t, second, "b")
				}
				f.remove(second, "b")
				f.setPaused(false)
				sent := f.sends
				db := &movedAt{Store: f.db, read: point.read, nth: point.nth, move: func() { f.replace(t, "replacement") }}
				f.now = f.now.Add(time.Hour)
				require.NoError(t, newDispatcher(t, db, 0, zerolog.Nop(), f).Dispatch(t.Context(), f.now))
				require.GreaterOrEqual(t, db.calls.Load(), point.nth)
				require.NoError(t, f.dispatch(t))
				require.Equal(t, sent, f.sends)
				require.NotContains(t, f.reads, "replacement/a")
				f.settled(t)
			})
		}
	}
}
