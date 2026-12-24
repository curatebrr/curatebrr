// SPDX-License-Identifier: GPL-2.0-or-later

package watch

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/mediasession"
	"github.com/curatebrr/curatebrr/internal/profile"
	"github.com/curatebrr/curatebrr/internal/store"
	"github.com/curatebrr/curatebrr/internal/store/storetest"
)

func TestObservationThreshold(t *testing.T) {
	for _, tc := range []struct {
		name              string
		runtime, position *int64
		complete          *bool
	}{
		{"missing position", new(int64(100)), nil, nil},
		{"missing runtime", nil, new(int64(99)), nil},
		{"invalid runtime", new(int64(-1)), new(int64(0)), nil},
		{"zero", new(int64(0)), new(int64(0)), nil},
		{"negative", new(int64(100)), new(int64(-1)), nil},
		{"past end", new(int64(100)), new(int64(101)), nil},
		{"below", new(int64(100)), new(int64(89)), new(false)},
		{"fraction below", new(int64(101)), new(int64(90)), new(false)},
		{"exact", new(int64(100)), new(int64(90)), new(true)},
		{"end", new(int64(100)), new(int64(100)), new(true)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			row := mediasession.Session{NowPlayingItem: &mediasession.Item{RunTimeTicks: tc.runtime}}
			row.PlayState.PositionTicks = tc.position
			p := observation("jellyfin", mediasession.Snapshot{}, row, time.Now()).Play
			require.Equal(t, tc.complete, p.Completed)
			require.Nil(t, p.WatchedSeconds)
			require.Nil(t, p.PausedSeconds)
			require.Nil(t, p.Title)
			require.Nil(t, p.MediaType)
		})
	}
}

const (
	nativeServer  = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	nativeProfile = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	nativeFolder  = "cccccccccccccccccccccccccccccccc"
)

type sessionFixture struct {
	t                          *testing.T
	kind, server, folder, item string
	rows                       []mediasession.Session
	fail, admin                bool
	everyone, remote           bool
	excluded                   string
	reads                      int
	deniedPath                 string
	status                     int
}

func (f *sessionFixture) session(device string, ticks int64) mediasession.Session {
	row := mediasession.Session{ID: "session-" + device, ServerID: f.server, DeviceID: device, UserID: nativeProfile, UserName: "Pat", NowPlayingItem: &mediasession.Item{ID: f.item, ServerID: f.server, RunTimeTicks: new(int64(2e9))}}
	row.PlayState.PositionTicks = &ticks
	row.LastActivityDate = "2026-12-19T05:43:59.7996368Z"
	row.LastPlaybackCheckIn = "2026-12-19T05:43:59.7996369Z"
	row.PlayState.IsPaused = new(f.kind == "emby")
	return row
}

func (f *sessionFixture) RoundTrip(r *http.Request) (*http.Response, error) {
	f.reads++
	if r.URL.Path == f.deniedPath {
		return &http.Response{StatusCode: f.status, Body: http.NoBody}, nil
	}
	require.Equal(f.t, http.MethodGet, r.Method)
	require.Empty(f.t, r.URL.Query().Get("api_key"))
	viewID := f.folder
	me, views, item := "/Users/Me", "/UserViews", "/Items/"
	if f.kind == "emby" {
		require.NotEmpty(f.t, r.Header.Get("X-Emby-Token"))
		viewID = "3"
		me = "/Users/" + nativeProfile
		views = me + "/Views"
		item = me + item
	} else {
		require.NotEmpty(f.t, r.Header.Get("Authorization"))
	}
	view := map[string]any{"Type": "CollectionFolder", "Guid": f.folder, "Id": viewID, "ServerId": f.server, "Name": "Films"}
	var result any
	switch r.URL.Path {
	case "/Sessions":
		if f.fail {
			return &http.Response{StatusCode: 503, Body: http.NoBody}, nil
		}
		result = f.rows
	case "/System/Info":
		result = map[string]any{"Id": f.server, "Version": "1.0", "ProductName": "Jellyfin Server"}
	case me:
		result = map[string]any{"Id": strings.ToUpper(nativeProfile), "ServerId": f.server, "Policy": map[string]any{"IsAdministrator": f.admin, "EnableAllFolders": f.everyone, "EnableRemoteControlOfOtherUsers": f.remote, "EnabledFolders": []string{f.folder}}}
	case "/Library/MediaFolders":
		result = map[string]any{"Items": []any{view}}
	case "/Items/" + f.excluded + "/Ancestors":
		result = []any{map[string]any{"Type": "CollectionFolder", "Guid": nativeProfile, "Id": "9", "ServerId": f.server, "Name": "Private"}}
	case views:
		result = map[string]any{"Items": []any{view}}
	case "/Items/" + f.item + "/Ancestors":
		require.Equal(f.t, nativeProfile, strings.ToLower(r.URL.Query().Get("UserId")))
		result = []any{view}
	case item + f.item:
		result = map[string]any{"Id": f.item, "ServerId": f.server, "Type": "Movie", "Name": "Daylight", "RunTimeTicks": 2e9, "ProviderIds": map[string]string{"Tmdb": "42"}, "UserData": map[string]any{"Played": true, "PlayCount": 100}}
	default:
		f.t.Fatalf("unexpected path %q", r.URL.Path)
	}
	data, err := json.Marshal(result)
	require.NoError(f.t, err)
	return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(data))}, nil
}

func newSessionFixture(t *testing.T, kind string) (*sessionFixture, string, string) {
	f := &sessionFixture{t: t, kind: kind, server: nativeServer, folder: nativeFolder, item: strings.Repeat("1", 32)}
	lib, credential := nativeFolder, "test"
	if kind == "emby" {
		lib = fmt.Sprintf("3:%x", sha256.Sum256([]byte(nativeServer+":"+nativeFolder)))
		credential = nativeProfile + ":test"
	}
	return f, lib, credential
}

func TestObservedProfiles(t *testing.T) {
	other := strings.Repeat("e", 32)
	for _, tc := range []struct {
		name, kind             string
		created, admin, remote bool
		want                   []string
		denied                 bool
	}{
		{"administrator login", "jellyfin", true, true, false, []string{"Pat", "Soren"}, false},
		{"administrator login", "emby", true, true, false, []string{"Pat", "Soren"}, false},
		{"remote control login", "emby", true, false, true, []string{"Pat", "Soren"}, false},
		{"remote control login", "jellyfin", true, false, true, []string{"Pat"}, false},
		{"ordinary login", "jellyfin", true, false, false, []string{"Pat"}, false},
		{"ordinary login", "emby", true, false, false, []string{"Pat"}, false},
		{"supplied credential", "jellyfin", false, false, false, []string{"Pat"}, false},
		{"supplied credential", "emby", false, false, true, []string{"Pat"}, false},
		{"supplied administrator", "jellyfin", false, true, false, nil, true},
		{"supplied administrator", "emby", false, true, false, nil, true},
	} {
		t.Run(tc.kind+" "+tc.name, func(t *testing.T) {
			ctx := t.Context()
			f, lib, credential := newSessionFixture(t, tc.kind)
			f.admin, f.everyone, f.remote, f.excluded = tc.admin, tc.admin, tc.remote, strings.Repeat("5", 32)
			if tc.created {
				credential = profile.Login{DeviceID: "curatebrr", UserID: nativeProfile, Token: "test"}.Credential()
			}
			db, err := storetest.Open(ctx, filepath.Join(t.TempDir(), "store.db"))
			require.NoError(t, err)
			t.Cleanup(func() { require.NoError(t, db.Close()) })
			c, err := db.CreateConnection(ctx, store.Connection{Uses: &groups.Uses{Playback: true}, Kind: tc.kind, Name: "Lab", URL: "https://lab.invalid", Libraries: []store.Library{{ID: lib, Name: "Films"}}, SelectedLibraries: []string{lib}}, credential)
			require.NoError(t, err)
			s := New(db, zerolog.Nop(), f)

			soren := f.session("tv", 19e8)
			soren.UserID, soren.UserName, soren.ID = other, "Soren", "session-soren"
			private := f.session("bedroom", 19e8)
			private.UserID, private.UserName, private.NowPlayingItem.ID = other, "Soren", f.excluded
			broken := f.session("radio", 1e8)
			broken.NowPlayingItem.ID = "not an item"
			f.rows = []mediasession.Session{f.session("tv", 1e8), soren, private, broken}
			err = s.Poll(ctx, c.ID)
			require.Equal(t, tc.denied, err != nil, err)

			list, err := s.Streams(ctx)
			require.NoError(t, err)
			plays, err := db.FilteredPlays(ctx, store.PlayFilter{ServerKind: tc.kind, ShowShort: true}, 10, nil)
			require.NoError(t, err)
			var live, saved []string
			for _, stream := range list.Items {
				live = append(live, stream.ViewerName)
			}
			for _, play := range plays {
				saved = append(saved, play.ViewerName)
				require.Equal(t, new(play.ViewerName == "Soren"), play.Completed)
				require.Equal(t, &f.item, play.NativeItemID)
			}
			require.ElementsMatch(t, tc.want, live)
			require.ElementsMatch(t, tc.want, saved)
			if tc.denied || tc.kind == "jellyfin" && !tc.created {
				return
			}
			current, err := db.Connection(ctx, c.ID)
			require.NoError(t, err)
			require.NotNil(t, current.Account)
			require.Equal(t, len(tc.want) > 1, current.Account.EveryProfile)

			f.rows = []mediasession.Session{f.session("tv", 1e8), private}
			require.NoError(t, s.Poll(ctx, c.ID))
			f.rows = []mediasession.Session{f.session("tv", 1e8), soren}
			require.NoError(t, s.Poll(ctx, c.ID))
			plays, err = db.FilteredPlays(ctx, store.PlayFilter{ServerKind: tc.kind, ShowShort: true}, 10, nil)
			require.NoError(t, err)
			require.Len(t, plays, len(tc.want), "viewers sharing a device ID keep separate plays across a gap")
		})
	}
}

func TestObservedSessions(t *testing.T) {
	for _, kind := range []string{"jellyfin", "emby"} {
		t.Run(kind, func(t *testing.T) {
			f, lib, credential := newSessionFixture(t, kind)
			ctx := t.Context()
			file := filepath.Join(t.TempDir(), "store.db")
			db, err := storetest.Open(ctx, file)
			require.NoError(t, err)
			defer func() { require.NoError(t, db.Close()) }()
			c, err := db.CreateConnection(ctx, store.Connection{Uses: &groups.Uses{Playback: true}, Kind: kind, Name: kind, URL: "https://lab.invalid", Libraries: []store.Library{{ID: lib, Name: "Films"}}, SelectedLibraries: []string{lib}}, credential)
			require.NoError(t, err)
			now := time.Now().UTC().Add(-72 * time.Hour)
			service := func() *Service {
				return New(db, zerolog.Nop(), f, func(s *Service) { s.now = func() time.Time { return now } })
			}
			s := service()
			live := func(n int) {
				t.Helper()
				reads := f.reads
				list, err := s.Streams(ctx)
				require.NoError(t, err)
				require.Len(t, list.Items, n)
				require.Equal(t, reads, f.reads, "dashboard reads use the live snapshot")
			}
			poll := func(rows ...mediasession.Session) {
				t.Helper()
				f.rows = append([]mediasession.Session{}, rows...)
				now = now.Add(10 * time.Second)
				require.NoError(t, s.Poll(ctx, c.ID))
			}
			saved := func(n int) []store.Play {
				t.Helper()
				rows, err := db.FilteredPlays(ctx, store.PlayFilter{ServerKind: kind, ShowShort: true}, 10, nil)
				require.NoError(t, err)
				require.Len(t, rows, n)
				return rows
			}
			other := f.session("guest", 2e9)
			other.UserID = nativeFolder
			anonymous := f.session("anon", 2e9)
			anonymous.UserID = ""
			poll(other, anonymous)
			saved(0)
			live(0)
			watched, pausedTime := new(120.0), (*float64)(nil)
			if kind == "emby" {
				watched, pausedTime = nil, new(120.0)
			}
			first := f.session("tv", 0)
			poll(first, other)
			id := saved(1)[0].ID
			live(1)
			require.NoError(t, s.Poll(ctx, c.ID))
			require.Nil(t, saved(1)[0].WatchedSeconds)
			for i := 1; i <= 12; i++ {
				poll(f.session("tv", int64(i)*1e8))
			}
			p := saved(1)[0]
			require.Equal(t, id, p.ID)
			require.Equal(t, watched, p.WatchedSeconds)
			require.Equal(t, pausedTime, p.PausedSeconds)
			require.Equal(t, new(false), p.Completed)
			require.Equal(t, new(lib), p.LibraryID)
			summary, err := db.MovieRequestWatch(ctx, 42)
			require.NoError(t, err)
			require.Nil(t, summary)
			poll()
			live(0)
			poll(f.session("tv", 18e8))
			p = saved(1)[0]
			require.Equal(t, new(true), p.Completed)
			require.Equal(t, watched, p.WatchedSeconds)
			require.Equal(t, pausedTime, p.PausedSeconds)
			f.fail = true
			require.Error(t, s.Poll(ctx, c.ID))
			live(0)
			f.fail = false
			poll(f.session("tv", 19e8))
			require.Equal(t, watched, saved(1)[0].WatchedSeconds)
			require.Equal(t, pausedTime, saved(1)[0].PausedSeconds)
			now = now.Add(48 * time.Hour)
			live(0)
			poll(f.session("tv", 2e9))
			require.NoError(t, db.Close())
			db, err = storetest.Open(ctx, file)
			require.NoError(t, err)
			s = service()
			live(0)
			poll(f.session("tv", 1e8))
			p = saved(1)[0]
			require.Equal(t, id, p.ID)
			require.Equal(t, new(true), p.Completed)
			require.Equal(t, watched, p.WatchedSeconds)
			require.Equal(t, pausedTime, p.PausedSeconds)
			stats, err := db.WatchStats(ctx, store.StatsQuery{Period: "all", Show: "hours", Location: time.UTC})
			require.NoError(t, err)
			require.Equal(t, watched, stats.WatchedSeconds)
			days, err := db.PlayDays(ctx, store.PlayFilter{}, time.UTC, now.Add(-72*time.Hour), now)
			require.NoError(t, err)
			require.Len(t, days, 1)
			require.InDelta(t, valueOrZero(watched), days[0].WatchedSeconds, 0.001)
			summary, err = db.MovieRequestWatch(ctx, 42)
			require.NoError(t, err)
			require.NotNil(t, summary)
			require.Equal(t, 1, summary.Watched)
			require.Equal(t, 1, summary.Viewers)
			old := c
			c, err = db.UpdateConnection(ctx, c, new(credential+"2"))
			require.NoError(t, err)
			live(0)
			rt, err := db.Runtime(ctx)
			require.NoError(t, err)
			require.ErrorIs(t, s.pollObservations(ctx, old, credential, rt), store.ErrConnectionChanged)
			poll(f.session("tv", 2e8))
			require.Equal(t, watched, saved(1)[0].WatchedSeconds)
			require.Equal(t, pausedTime, saved(1)[0].PausedSeconds)
			poll(f.session("tv", 1e8), f.session("tablet", 1e8))
			live(2)
			plays := saved(2)
			require.Equal(t, plays[0].ViewerID, plays[1].ViewerID)
			require.NotEqual(t, plays[0].NativeID, plays[1].NativeID)
			before := f.reads
			poll(f.session("tv", 0), f.session("tablet", 0))
			wantReads := 6
			if kind == "jellyfin" {
				wantReads++ // One corroborating session list for both devices.
			}
			require.Equal(t, wantReads, f.reads-before, "one item lookup per distinct title")
			saved(2)
			idle := first
			idle.NowPlayingItem = nil
			idle.PlayState.PositionTicks = nil
			poll(idle)
			live(0)
			poll(first)
			saved(3)
			f.item = strings.Repeat("2", 32)
			poll(f.session("tv", 0))
			saved(4)
			missing := f.session("tv", 2e9)
			missing.NowPlayingItem.RunTimeTicks = nil
			poll(missing)
			require.Nil(t, saved(4)[0].Completed)
			missing.NowPlayingItem.RunTimeTicks = new(int64(1e9))
			poll(missing)
			require.Nil(t, saved(4)[0].Completed)
			missing.NowPlayingItem = nil
			poll(missing)
			live(0)
			beforePause := valueOrZero(saved(4)[0].PausedSeconds)
			paused := f.session("tv", 1e8)
			paused.PlayState.IsPaused = new(true)
			poll(paused)
			poll(f.session("tv", 2e8))
			require.Equal(t, new(beforePause+10), saved(4)[0].PausedSeconds)
			now = now.Add(-time.Hour)
			poll(f.session("tv", 1e8))
			saved(4)
			now = now.Add(time.Hour)
			f.folder = strings.Repeat("d", 32)
			poll(f.session("tv", 2e9))
			live(0)
			require.Equal(t, new(false), saved(4)[0].Completed)
			f.folder = nativeFolder
			poll(f.session("tv", 19e8))
			require.Equal(t, new(true), saved(4)[0].Completed, "the same item outside the selection cannot split the play")
			item := f.item
			f.folder, f.item = strings.Repeat("d", 32), strings.Repeat("3", 32)
			poll(f.session("tv", 19e8))
			live(0)
			saved(4)
			f.folder, f.item = nativeFolder, item
			poll(f.session("tv", 0))
			replay := saved(5)
			require.Equal(t, new(false), replay[0].Completed)
			require.Equal(t, new(true), replay[1].Completed)
			require.Equal(t, new(item), replay[0].NativeItemID)
			require.Equal(t, new(item), replay[1].NativeItemID)
			f.admin = true
			require.Error(t, s.Poll(ctx, c.ID))
			live(0)
			f.admin = false
			tv, tablet := f.session("tv", 0), f.session("tablet", 0)
			poll(tv, idle)
			live(1)
			saved(5)
			poll(idle, tv)
			live(1)
			poll(tv, tv, tablet)
			live(1)
			saved(6)
			poll(tv, tablet)
			live(2)
			saved(6)
		})
	}
}

func TestObservedStreamProgressEvent(t *testing.T) {
	at := time.Now().UTC()
	stream := Stream{RecordedBy: "emby", ID: "one", State: new("playing"), ObservedAt: at.Format(store.WatchTimeFormat), PositionSeconds: new(80.0)}
	next := stream
	next.ObservedAt = at.Add(10 * time.Second).Format(store.WatchTimeFormat)
	before := StreamList{Items: []Stream{stream}}
	require.False(t, streamsChanged(before, StreamList{Items: []Stream{next}}))
	next.PositionSeconds = new(90.0)
	require.True(t, streamsChanged(before, StreamList{Items: []Stream{next}}))
}

type overlappingReads struct {
	first, second      *sessionFixture
	hold               bool
	started, release   chan struct{}
	delaySecond        chan struct{}
	confirmation       []mediasession.Session
	blockConfirmation  bool
	secondConfirmation []mediasession.Session
}

func (r *overlappingReads) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.Hostname() == "second.invalid" {
		if r.secondConfirmation != nil && strings.HasSuffix(req.URL.Path, "/Items/"+r.second.item) {
			r.second.rows = r.secondConfirmation
			r.secondConfirmation = nil
		}
		if r.delaySecond != nil && req.URL.Path == "/Sessions" {
			select {
			case <-r.delaySecond:
			default:
				close(r.delaySecond)
			}
			select {
			case <-r.started:
			case <-req.Context().Done():
				return nil, req.Context().Err()
			}
		}
		return r.second.RoundTrip(req)
	}
	title := strings.HasSuffix(req.URL.Path, "/Items/"+r.first.item)
	if title && r.confirmation != nil {
		// The second session read can show a different title after lookup.
		r.first.rows = r.confirmation
		r.confirmation = nil
	}
	if r.hold && (title && !r.blockConfirmation || r.blockConfirmation && req.URL.Path == "/Sessions" && r.confirmation == nil) {
		close(r.started)
		select {
		case <-r.release:
		case <-req.Context().Done():
			return nil, req.Context().Err()
		}
	}
	return r.first.RoundTrip(req)
}

func newOverlappingReads(t *testing.T, kind string) (*store.Store, *overlappingReads, string, string) {
	t.Helper()
	ctx := t.Context()
	db, err := storetest.Open(ctx, filepath.Join(t.TempDir(), "store.db"))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	first, lib, credential := newSessionFixture(t, kind)
	second, _, _ := newSessionFixture(t, kind)
	connection := func(name string) string {
		t.Helper()
		c, err := db.CreateConnection(ctx, store.Connection{Uses: &groups.Uses{Playback: true}, Kind: kind, Name: name, URL: "https://" + name + ".invalid", Libraries: []store.Library{{ID: lib, Name: "Films"}}, SelectedLibraries: []string{lib}}, credential+name)
		require.NoError(t, err)
		return c.ID
	}
	a, b := connection("first"), connection("second")
	reads := &overlappingReads{first: first, second: second, started: make(chan struct{}), release: make(chan struct{})}
	return db, reads, a, b
}

func (r *overlappingReads) pollSecondBeforeFirstReturns(t *testing.T, s *Service, a, b string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	r.hold = true
	done := make(chan error, 1)
	go func() { defer close(done); done <- s.Poll(ctx, a) }()
	defer func() {
		close(r.release)
		require.NoError(t, <-done)
		r.hold = false
	}()
	select {
	case <-r.started:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	case err := <-done:
		t.Fatalf("first poll returned before title lookup: %v", err)
	}
	require.NoError(t, s.Poll(ctx, b))
}

func TestObservedTimingRequiresMatchingCheckpoint(t *testing.T) {
	at := time.Unix(1700000000, 0).UTC()
	for _, state := range []string{"playing", "paused"} {
		for _, tc := range []struct {
			name   string
			offset time.Duration
		}{
			{"older", -time.Second}, {"matching", 0}, {"newer", time.Second},
		} {
			t.Run(state+"/"+tc.name, func(t *testing.T) {
				old := store.Play{EndedAt: at.Format(store.WatchTimeFormat), EndPositionSeconds: new(10.0)}
				next := store.Play{EndedAt: at.Add(5 * time.Second).Format(store.WatchTimeFormat), EndPositionSeconds: new(15.0)}
				prior := Stream{State: &state, ObservedAt: at.Add(tc.offset).Format(store.WatchTimeFormat), PositionSeconds: new(10.0)}
				continueObservation(&next, old, prior, 5*time.Second)
				var watched, paused *float64
				if tc.offset == 0 {
					if state == "playing" {
						watched = new(5.0)
					} else {
						paused = new(5.0)
					}
				}
				require.Equal(t, watched, next.WatchedSeconds)
				require.Equal(t, paused, next.PausedSeconds)
			})
		}
	}
}

func TestObservedLateSelectedItem(t *testing.T) {
	for _, kind := range []string{"jellyfin", "emby"} {
		for _, tc := range []struct {
			name string
			item string
			want int
		}{
			{"same-item", strings.Repeat("1", 32), 1},
			{"different-item", strings.Repeat("2", 32), 0},
		} {
			t.Run(kind+"/"+tc.name, func(t *testing.T) {
				db, reads, a, b := newOverlappingReads(t, kind)
				reads.second.folder = strings.Repeat("d", 32)
				reads.second.item = tc.item
				for _, f := range []*sessionFixture{reads.first, reads.second} {
					f.rows = []mediasession.Session{f.session("tv", 1e8)}
				}
				s := New(db, zerolog.Nop(), reads)
				reads.pollSecondBeforeFirstReturns(t, s, a, b)
				list, err := s.Streams(t.Context())
				require.NoError(t, err)
				require.Len(t, list.Items, tc.want)
				plays, err := db.Plays(t.Context(), 10, nil)
				require.NoError(t, err)
				require.Len(t, plays, tc.want)
				if tc.want == 1 {
					require.Equal(t, a, list.Items[0].ConnectionID)
					require.Equal(t, &reads.first.item, plays[0].NativeItemID)
				}
			})
		}
	}
}

func TestObservedCancelWaitingForProfile(t *testing.T) {
	for _, kind := range []string{"jellyfin", "emby"} {
		t.Run(kind, func(t *testing.T) {
			db, reads, a, _ := newOverlappingReads(t, kind)
			reads.first.rows = []mediasession.Session{reads.first.session("tv", 1e8)}
			s := New(db, zerolog.Nop(), reads)
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				key := "sessions:" + kind + ":" + nativeServer
				require.NoError(t, s.lock(ctx, key))
				defer s.unlock(key)
				done := make(chan error, 1)
				go func() { defer close(done); done <- s.Poll(ctx, a) }()
				synctest.Wait()
				select {
				case err := <-done:
					t.Fatalf("poll finished while the profile lock was held: %v", err)
				default:
				}
				cancel()
				require.ErrorIs(t, <-done, context.Canceled)
			})
			list, err := s.Streams(t.Context())
			require.NoError(t, err)
			require.Empty(t, list.Items)
			plays, err := db.Plays(t.Context(), 10, nil)
			require.NoError(t, err)
			require.Empty(t, plays)
			require.NoError(t, s.Poll(t.Context(), a))
		})
	}
}

func TestObservedOverlappingConnections(t *testing.T) {
	for _, kind := range []string{"jellyfin", "emby"} {
		t.Run(kind, func(t *testing.T) {
			ctx := t.Context()
			db, reads, a, b := newOverlappingReads(t, kind)
			first, second := reads.first, reads.second
			second.item = strings.Repeat("2", 32)
			now := time.Now().UTC()
			s := New(db, zerolog.Nop(), reads, func(s *Service) { s.now = func() time.Time { return now } })
			first.rows = []mediasession.Session{first.session("tv", 1e8)}
			require.NoError(t, s.Poll(ctx, a))
			first.rows = append(first.rows, first.session("tablet", 0))
			second.rows = []mediasession.Session{second.session("tv", 0)}
			reads.confirmation = []mediasession.Session{first.rows[1], second.rows[0]}
			reads.pollSecondBeforeFirstReturns(t, s, a, b)
			list, err := s.Streams(ctx)
			require.NoError(t, err)
			require.Len(t, list.Items, 2)
			live := map[string]string{}
			for _, stream := range list.Items {
				live[stream.ConnectionID] = stream.nativeItemID
			}
			require.Equal(t, map[string]string{a: first.item, b: second.item}, live, "tablet and the TV's new title")
			require.NoError(t, s.Poll(ctx, b))
			plays, err := db.Plays(ctx, 10, nil)
			require.NoError(t, err)
			require.Len(t, plays, 3, "two titles on TV, one on tablet")
			idle := first.session("tv", 0)
			idle.NowPlayingItem = nil
			idle.PlayState.PositionTicks = nil
			first.rows = []mediasession.Session{idle}
			require.NoError(t, s.Poll(ctx, a))
			list, err = s.Streams(ctx)
			require.NoError(t, err)
			require.Empty(t, list.Items, "idle supersedes the other connection's TV stream")

			first.item = second.item
			poll := func(id string, f *sessionFixture, paused bool, ticks int64) {
				t.Helper()
				now = now.Add(5 * time.Second)
				row := f.session("tv", ticks)
				row.PlayState.IsPaused = &paused
				f.rows = []mediasession.Session{row}
				require.NoError(t, s.Poll(ctx, id))
			}
			poll(a, first, true, 0)
			poll(b, second, false, 0)
			poll(a, first, false, 5e7)
			plays, err = db.Plays(ctx, 10, nil)
			require.NoError(t, err)
			require.Len(t, plays, 4)
			if kind == "emby" {
				require.Nil(t, plays[0].WatchedSeconds, "Emby cannot prove running positions")
			} else {
				require.Equal(t, new(5.0), plays[0].WatchedSeconds)
			}
			require.Equal(t, new(5.0), plays[0].PausedSeconds)
			second.folder = strings.Repeat("d", 32)
			poll(b, second, false, 6e7)
			list, err = s.Streams(ctx)
			require.NoError(t, err)
			require.Len(t, list.Items, 1, "a different selection cannot hide the same item on the first connection")
			second.item = strings.Repeat("3", 32)
			poll(b, second, false, 0)
			list, err = s.Streams(ctx)
			require.NoError(t, err)
			require.Empty(t, list.Items, "a different item ends the previous live view")
			plays, err = db.Plays(ctx, 10, nil)
			require.NoError(t, err)
			require.Len(t, plays, 4)
		})
	}
}

func TestObservedUnavailableTitle(t *testing.T) {
	for _, kind := range []string{"jellyfin", "emby"} {
		t.Run(kind, func(t *testing.T) {
			f, lib, credential := newSessionFixture(t, kind)
			db, err := storetest.Open(t.Context(), filepath.Join(t.TempDir(), "store.db"))
			require.NoError(t, err)
			defer func() { require.NoError(t, db.Close()) }()
			c, err := db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Playback: true}, Kind: kind, Name: kind, URL: "https://lab.invalid", Libraries: []store.Library{{ID: lib, Name: "Films"}}, SelectedLibraries: []string{lib}}, credential)
			require.NoError(t, err)
			s := New(db, zerolog.Nop(), f)
			denied := f.session("tv", 2e9)
			denied.NowPlayingItem.ID = strings.Repeat("4", 32)
			f.rows = []mediasession.Session{denied, f.session("tablet", 0)}
			f.deniedPath = "/Items/" + denied.NowPlayingItem.ID + "/Ancestors"
			for _, status := range []int{403, 404, 401, 503} {
				t.Run(strconv.Itoa(status), func(t *testing.T) {
					f.status = status
					err := s.Poll(t.Context(), c.ID)
					if status == 401 || status == 503 {
						require.Error(t, err)
						return
					}
					require.NoError(t, err)
					list, err := s.Streams(t.Context())
					require.NoError(t, err)
					require.Len(t, list.Items, 1)
					plays, err := db.Plays(t.Context(), 10, nil)
					require.NoError(t, err)
					require.Len(t, plays, 1)
					require.Equal(t, new(f.item), plays[0].NativeItemID)
				})
			}
		})
	}
}

func TestObservedSwitchToUnavailableItem(t *testing.T) {
	for _, kind := range []string{"jellyfin", "emby"} {
		t.Run(kind, func(t *testing.T) {
			db, reads, id, _ := newOverlappingReads(t, kind)
			f := reads.first
			original := f.item
			now := time.Now().UTC()
			s := New(db, zerolog.Nop(), f, func(s *Service) { s.now = func() time.Time { return now } })
			poll := func(t *testing.T, device, item string, ticks int64, deniedPath string, status int) []store.Play {
				t.Helper()
				now = now.Add(10 * time.Second)
				f.item, f.deniedPath, f.status = item, deniedPath, status
				f.rows = []mediasession.Session{f.session(device, ticks)}
				err := s.Poll(t.Context(), id)
				if status == 401 || status == 503 {
					require.Error(t, err)
				} else {
					require.NoError(t, err)
				}
				if deniedPath != "" {
					list, err := s.Streams(t.Context())
					require.NoError(t, err)
					require.Empty(t, list.Items)
				}
				plays, err := db.Plays(t.Context(), 20, nil)
				require.NoError(t, err)
				return plays
			}
			detail := "/Items/"
			if kind == "emby" {
				detail = "/Users/" + nativeProfile + detail
			}
			for _, endpoint := range []struct{ name, prefix, suffix string }{
				{"ancestors", "/Items/", "/Ancestors"}, {"detail", detail, ""},
			} {
				for _, status := range []int{403, 404, 401, 503} {
					device := endpoint.name + "/" + strconv.Itoa(status)
					t.Run(device, func(t *testing.T) {
						unavailable := func(item string) []store.Play {
							t.Helper()
							return poll(t, device, item, 19e8, endpoint.prefix+item+endpoint.suffix, status)
						}
						before := poll(t, device, original, 19e8, "", 0)
						require.NotEmpty(t, before)
						require.Equal(t, new(true), before[0].Completed)
						require.Equal(t, before, unavailable(original))
						same := poll(t, device, original, 0, "", 0)
						require.Equal(t, before[0].ID, same[0].ID)
						require.Equal(t, new(true), same[0].Completed)
						require.Equal(t, same, unavailable(strings.Repeat("4", 32)))
						after := poll(t, device, original, 0, "", 0)
						if status == 401 || status == 503 {
							require.Len(t, after, len(before))
							require.Equal(t, same[0].ID, after[0].ID)
							require.Equal(t, new(true), after[0].Completed)
							return
						}
						require.Len(t, after, len(before)+1)
						require.Equal(t, new(false), after[0].Completed)
						require.Equal(t, same, after[1:])
					})
				}
			}
		})
	}
}

func TestObservedPositionEvidence(t *testing.T) {
	const activity = "2026-12-19T05:43:59.7996368Z"
	const checkIn = "2026-12-19T05:43:59.7996369Z"
	for _, kind := range []string{"jellyfin", "emby"} {
		t.Run(kind, func(t *testing.T) {
			db, reads, id, _ := newOverlappingReads(t, kind)
			f := reads.first
			now := time.Now()
			s := New(db, zerolog.Nop(), f, func(s *Service) { s.now = func() time.Time { return now } })
			poll := func(device string, ticks int64, paused *bool, last, check string) store.Play {
				t.Helper()
				now = now.Add(10 * time.Second)
				row := f.session(device, ticks)
				row.LastActivityDate, row.LastPlaybackCheckIn, row.PlayState.IsPaused = last, check, paused
				f.rows = []mediasession.Session{row}
				require.NoError(t, s.Poll(t.Context(), id))
				plays, err := db.Plays(t.Context(), 20, nil)
				require.NoError(t, err)
				require.NotEmpty(t, plays)
				live, err := s.Streams(t.Context())
				require.NoError(t, err)
				require.Len(t, live.Items, 1)
				require.Equal(t, plays[0].EndPositionSeconds, live.Items[0].PositionSeconds)
				return plays[0]
			}
			const automatic = "2026-12-19T05:44:00.7996368Z"
			for _, tc := range []struct{ device, last, check string }{
				{"first estimate", automatic, checkIn},
				{"missing check-in", activity, ""},
				{"missing activity", "", checkIn},
				{"zero", "0001-01-01T00:00:00Z", "0001-01-01T00:00:00Z"},
				{"invalid", activity, "broken"},
				{"inconsistent clocks", activity, automatic},
			} {
				p := poll(tc.device, 19e8, new(false), tc.last, tc.check)
				require.Nil(t, p.Completed, tc.device)
				require.Nil(t, p.EndPositionSeconds, tc.device)
			}
			unknown := poll("missing state", 19e8, nil, "", "")
			require.Nil(t, unknown.Completed)
			direct := poll("tv", 17e8, new(false), activity, checkIn)
			if kind == "emby" {
				require.Nil(t, direct.EndPositionSeconds)
				require.Nil(t, direct.Completed)
			} else {
				require.Equal(t, new(170.0), direct.EndPositionSeconds)
				require.Equal(t, new(false), direct.Completed)
			}
			estimated := poll("tv", 18e8, new(false), automatic, checkIn)
			require.Equal(t, direct.ID, estimated.ID)
			require.Nil(t, estimated.WatchedSeconds)
			require.Nil(t, estimated.Completed)
			require.Nil(t, estimated.EndPositionSeconds)
			paused := poll("tv", 18e8, new(true), automatic, automatic)
			require.Equal(t, direct.ID, paused.ID)
			require.Equal(t, new(true), paused.Completed)
			require.Nil(t, paused.WatchedSeconds)
			again := poll("tv", 19e8, new(false), automatic, checkIn)
			require.Equal(t, new(true), again.Completed)
			require.Nil(t, again.WatchedSeconds)
		})
	}
}

func TestObservedElapsed(t *testing.T) {
	for _, tc := range []struct {
		elapsed, wall, want time.Duration
	}{
		{25, 10, 0}, {10, 25, 0}, {5, 10, 5}, {10, 5, 5}, {10, -5, 0}, {10, 10, 10},
	} {
		require.Equal(t, tc.want*time.Second, observedElapsed(tc.elapsed*time.Second, tc.wall*time.Second, 10*time.Second))
	}
}

// One request stalls before reading /Sessions. Another samples the old
// title, but is still resolving its metadata when the new title commits.
func TestObservedInterleavedSnapshots(t *testing.T) {
	for _, kind := range []string{"jellyfin", "emby"} {
		t.Run(kind, func(t *testing.T) {
			db, reads, oldID, newID := newOverlappingReads(t, kind)
			reads.second.item = strings.Repeat("2", 32)
			reads.first.rows = []mediasession.Session{reads.first.session("tv", 0)}
			reads.second.rows = []mediasession.Session{reads.second.session("tv", 0)}
			s := New(db, zerolog.Nop(), reads)
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			require.NoError(t, s.Poll(ctx, oldID))
			reads.first.rows = append(reads.first.rows, reads.first.session("tablet", 0))
			reads.confirmation = []mediasession.Session{reads.first.rows[1], reads.second.rows[0]}
			reads.hold = true
			reads.delaySecond = make(chan struct{})
			done := make(chan error, 2)
			go func() { done <- s.Poll(ctx, newID) }()
			select {
			case <-reads.delaySecond:
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			go func() { done <- s.Poll(ctx, oldID) }()
			err := <-done
			close(reads.release)
			require.NoError(t, <-done)
			require.NoError(t, err)
			live, err := s.Streams(ctx)
			require.NoError(t, err)
			require.Len(t, live.Items, 2)
			items := map[string]string{}
			for _, stream := range live.Items {
				items[stream.ConnectionID] = stream.nativeItemID
			}
			require.Equal(t, map[string]string{oldID: reads.first.item, newID: reads.second.item}, items)
			reads.delaySecond = nil
			require.NoError(t, s.Poll(ctx, newID))
			plays, err := db.Plays(ctx, 10, nil)
			require.NoError(t, err)
			require.Len(t, plays, 3, "only one switch on TV, tablet unchanged")
		})
	}
}

func TestObservedSnapshotPrecedesFreshnessCheck(t *testing.T) {
	db, reads, id, _ := newOverlappingReads(t, "jellyfin")
	s := New(db, zerolog.Nop(), reads)
	now := time.Now()
	reads.first.rows = []mediasession.Session{reads.first.session("tv", 0)}
	s.now = func() time.Time { return now.Add(-time.Second) }
	require.NoError(t, s.Poll(t.Context(), id))
	s.now = func() time.Time {
		// Simulate a second result landing just after Streams reads its clock.
		s.now = func() time.Time { return now.Add(time.Nanosecond) }
		require.NoError(t, s.Poll(t.Context(), id))
		return now
	}
	list, err := s.Streams(t.Context())
	require.NoError(t, err)
	require.Len(t, list.Items, 1)
	require.Equal(t, id, list.Items[0].ConnectionID)
}

// Jellyfin copies the check-in clocks but serializes a mutable PlayState.
// A timer can therefore advance the position after the clocks were copied.
type changingSessions struct {
	*sessionFixture
	second       []mediasession.Session
	lists        int
	secondStatus int
}

func (f *changingSessions) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Path == "/Sessions" {
		f.lists++
		if f.lists == 2 {
			if f.secondStatus != 0 {
				return &http.Response{StatusCode: f.secondStatus, Body: http.NoBody}, nil
			}
			f.rows = f.second
		}
	}
	return f.sessionFixture.RoundTrip(r)
}

func TestObservedJellyfinPositionNeedsSameCheckIn(t *testing.T) {
	db, reads, id, _ := newOverlappingReads(t, "jellyfin")
	f := &changingSessions{sessionFixture: reads.first}
	now := time.Now()
	s := New(db, zerolog.Nop(), f, func(s *Service) { s.now = func() time.Time { return now } })
	ctx := t.Context()
	for _, tc := range []struct {
		name   string
		change func(*mediasession.Session)
	}{
		{"timer", func(r *mediasession.Session) { r.LastActivityDate = "2026-12-19T05:44:00.7996368Z" }},
		{"session", func(r *mediasession.Session) { r.ID = "replacement" }},
		{"invalid item", func(r *mediasession.Session) { r.NowPlayingItem.ID = "invalid" }},
		{"foreign item", func(r *mediasession.Session) { r.NowPlayingItem.ServerID = nativeFolder }},
		{"profile", func(r *mediasession.Session) { r.UserID = nativeFolder }},
		{"runtime", func(r *mediasession.Session) { r.NowPlayingItem.RunTimeTicks = new(int64(3e9)) }},
		{"position", func(r *mediasession.Session) { r.PlayState.PositionTicks = new(int64(17e8)) }},
		{"paused", func(r *mediasession.Session) { r.PlayState.IsPaused = new(true) }},
		{"check-in", func(r *mediasession.Session) { r.LastPlaybackCheckIn = "2026-12-19T05:43:59.7996370Z" }},
		{"partial idle", func(r *mediasession.Session) { r.NowPlayingItem = nil }},
		{"ambiguous", func(r *mediasession.Session) { f.second = append(f.second, *r) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now = now.Add(10 * time.Second)
			f.lists, f.reads = 0, 0
			f.rows = []mediasession.Session{f.session("tv", 18e8), f.session("tablet", 18e8)}
			f.second = []mediasession.Session{f.session("tablet", 18e8), f.session("tv", 18e8)}
			f.rows[0].DeviceName = "TV"
			f.rows[1].DeviceName = "Tablet"
			tc.change(&f.second[1])
			require.NoError(t, s.Poll(ctx, id))
			live, err := s.Streams(ctx)
			require.NoError(t, err)
			require.Len(t, live.Items, 2)
			plays, err := db.Plays(ctx, 10, nil)
			require.NoError(t, err)
			require.Len(t, plays, 2)
			for _, stream := range live.Items {
				require.Equal(t, *stream.Player == "Tablet", stream.PositionSeconds != nil)
			}
			for _, p := range plays {
				if *p.Player == "Tablet" {
					require.Equal(t, new(true), p.Completed)
					require.Equal(t, new(180.0), p.EndPositionSeconds)
				} else {
					require.Nil(t, p.Completed)
					require.Nil(t, p.EndPositionSeconds)
				}
				require.Nil(t, p.WatchedSeconds)
			}
			require.Equal(t, 2, f.lists)
			require.Equal(t, 7, f.reads, "one metadata chain shared by both devices")
		})
	}

	t.Run("no usable position", func(t *testing.T) {
		f.lists = 0
		tv, tablet := f.session("tv", 18e8), f.session("tablet", 18e8)
		tv.ID = ""
		tablet.PlayState.IsPaused = nil
		f.rows = []mediasession.Session{tv, tablet}
		require.NoError(t, s.Poll(ctx, id))
		require.Equal(t, 1, f.lists)
		live, err := s.Streams(ctx)
		require.NoError(t, err)
		require.Len(t, live.Items, 2)
		for _, stream := range live.Items {
			require.Nil(t, stream.PositionSeconds)
		}
	})
	t.Run("denied confirmation", func(t *testing.T) {
		before, err := db.Plays(ctx, 10, nil)
		require.NoError(t, err)
		f.lists, f.secondStatus = 0, http.StatusForbidden
		f.rows = []mediasession.Session{f.session("new", 18e8)}
		require.Error(t, s.Poll(ctx, id))
		require.Equal(t, 2, f.lists)
		live, err := s.Streams(ctx)
		require.NoError(t, err)
		require.Empty(t, live.Items)
		after, err := db.Plays(ctx, 10, nil)
		require.NoError(t, err)
		require.Equal(t, before, after)
	})
}

func TestObservedJellyfinConfirmationBoundary(t *testing.T) {
	for _, tc := range []struct {
		name  string
		split bool
	}{
		{"switch", true}, {"idle", true}, {"position missing", true},
		{"absent then idle", true}, {"ambiguous then switch", true},
		{"second read failed after idle", true}, {"second read failed while active", false},
		{"different profile", false}, {"conflicting clients", false}, {"missing device", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, reads, id, alias := newOverlappingReads(t, "jellyfin")
			f := &changingSessions{sessionFixture: reads.first}
			now := time.Now()
			service := func() *Service {
				return New(db, zerolog.Nop(), f, func(s *Service) { s.now = func() time.Time { return now } })
			}
			s := service()
			ctx := t.Context()
			poll := func(connection string, first, second []mediasession.Session, status int) {
				t.Helper()
				now = now.Add(10 * time.Second)
				f.lists, f.rows, f.second, f.secondStatus = 0, first, second, status
				err := s.Poll(ctx, connection)
				if status != 0 {
					require.Error(t, err)
				} else {
					require.NoError(t, err)
				}
				require.Equal(t, 2, f.lists)
			}
			tv := f.session("tv", 19e8)
			tv.DeviceName = "TV"
			tv.PlayState.IsPaused = new(true)
			start := []mediasession.Session{tv}
			poll(id, start, start, 0)
			tablet := f.session("tablet", 18e8)
			tablet.DeviceName = "Tablet"
			idle := tv
			idle.NowPlayingItem = nil
			idle.PlayState.PositionTicks = nil
			other := f.session("tv", 0)
			other.NowPlayingItem.ID = strings.Repeat("2", 32)
			first := []mediasession.Session{tv, tablet}
			second := []mediasession.Session{tablet, other}
			status := 0
			switch tc.name {
			case "idle":
				second[1] = idle
			case "position missing":
				first[0].PlayState.PositionTicks = nil
			case "absent then idle":
				first = first[1:]
				second[1] = idle
			case "ambiguous then switch":
				first = append(first, other)
			case "second read failed after idle":
				first[0] = idle
				status = http.StatusServiceUnavailable
			case "second read failed while active":
				status = http.StatusServiceUnavailable
			case "different profile":
				second[1].UserID = nativeFolder
			case "conflicting clients":
				second = append(second, tv)
			case "missing device":
				second = second[:1]
			}
			poll(alias, first, second, status)
			live, err := s.Streams(ctx)
			require.NoError(t, err)
			if status != 0 {
				require.Empty(t, live.Items)
			} else if tc.split {
				require.Len(t, live.Items, 1)
				require.Equal(t, new("Tablet"), live.Items[0].Player)
			}
			// The boundary must outlive the service and the observing connection.
			s = service()
			replay := f.session("tv", 0)
			replay.DeviceName = "TV"
			zero := []mediasession.Session{replay}
			poll(id, zero, zero, 0)
			plays, err := db.Plays(ctx, 10, nil)
			require.NoError(t, err)
			want := 2
			if tc.split {
				want++
			}
			require.Len(t, plays, want)
			require.Equal(t, new("TV"), plays[0].Player)
			require.Equal(t, new(!tc.split), plays[0].Completed)
			if tc.split {
				require.Equal(t, new(true), plays[2].Completed)
			}
			require.Equal(t, new("Tablet"), plays[1].Player)
			if status != 0 {
				require.Nil(t, plays[1].Completed)
				require.Nil(t, plays[1].EndPositionSeconds)
			} else {
				require.Equal(t, new(true), plays[1].Completed)
			}
			for _, p := range plays {
				require.Equal(t, new(f.item), p.NativeItemID)
				require.Nil(t, p.WatchedSeconds)
				if tc.split || status != 0 {
					require.Nil(t, p.PausedSeconds)
				}
			}
		})
	}
}

// A's initial response is stale after B commits. A's confirmation can
// still end B's play if it started later, including a return to A's title.
func TestObservedConfirmationOrder(t *testing.T) {
	for _, tc := range []struct {
		name                  string
		inFlight, idle, split bool
	}{
		{"later switch", false, false, true}, {"later idle", false, true, true},
		{"overlapping switch", true, false, false}, {"overlapping idle", true, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, reads, a, b := newOverlappingReads(t, "jellyfin")
			reads.second.item = strings.Repeat("7", 32)
			reads.first.rows = []mediasession.Session{reads.first.session("tv", 1e8)}
			reads.second.rows = []mediasession.Session{reads.second.session("tv", 19e8)}
			after := reads.first.session("tv", 1e8)
			if tc.idle {
				after.NowPlayingItem = nil
				after.PlayState.PositionTicks = nil
			}
			reads.confirmation = []mediasession.Session{after}
			reads.blockConfirmation = tc.inFlight
			s := New(db, zerolog.Nop(), reads)
			reads.pollSecondBeforeFirstReturns(t, s, a, b)
			live, err := s.Streams(t.Context())
			require.NoError(t, err)
			if tc.split {
				require.Empty(t, live.Items)
			} else {
				require.Len(t, live.Items, 1)
				require.Equal(t, b, live.Items[0].ConnectionID)
			}
			reads.second.rows = []mediasession.Session{reads.second.session("tv", 0)}
			s = New(db, zerolog.Nop(), reads)
			require.NoError(t, s.Poll(t.Context(), b))
			plays, err := db.Plays(t.Context(), 10, nil)
			require.NoError(t, err)
			if tc.split {
				require.Len(t, plays, 2)
			} else {
				require.Len(t, plays, 1)
			}
			require.Equal(t, new(!tc.split), plays[0].Completed)
			for _, play := range plays {
				require.Equal(t, new(reads.second.item), play.NativeItemID)
			}
		})
	}
}

// A failed tablet lookup is a gap for that item. It must not erase a
// stop or title change independently reported by the TV in the same list.
func TestObservedIndependentStopOnLookupFailure(t *testing.T) {
	for _, kind := range []string{"jellyfin", "emby"} {
		t.Run(kind, func(t *testing.T) {
			db, r, id, _ := newOverlappingReads(t, kind)
			f := r.first
			original := f.item
			now := time.Now()
			s := New(db, zerolog.Nop(), f, func(s *Service) { s.now = func() time.Time { return now } })
			poll := func(rows ...mediasession.Session) error {
				now = now.Add(10 * time.Second)
				f.rows = rows
				return s.Poll(t.Context(), id)
			}
			for _, mode := range []string{"idle first", "idle last", "detail", "switch first", "switch last", "same", "same failed item", "partial", "foreign", "ambiguous", "unauthorized", "views", "bad installation"} {
				t.Run(mode, func(t *testing.T) {
					f.item, f.deniedPath = original, ""
					require.NoError(t, poll(f.session(mode, 19e8)))
					before, err := db.Plays(t.Context(), 100, nil)
					require.NoError(t, err)
					require.Equal(t, new(true), before[0].Completed)
					if strings.HasPrefix(mode, "switch") {
						f.item = strings.Repeat("4", 32)
					}
					tv, tablet := f.session(mode, 0), f.session("tablet", 19e8)
					tablet.NowPlayingItem.ID = strings.Repeat("3", 32)
					f.status = http.StatusServiceUnavailable
					f.deniedPath = "/Items/" + tablet.NowPlayingItem.ID + "/Ancestors"
					if mode != "same" && !strings.HasPrefix(mode, "switch") {
						tv.NowPlayingItem, tv.PlayState.PositionTicks = nil, nil
					}
					switch mode {
					case "detail":
						tablet.NowPlayingItem.ID = f.item
						f.deniedPath = "/Items/" + f.item
						if kind == "emby" {
							f.deniedPath = "/Users/" + nativeProfile + f.deniedPath
						}
					case "same failed item":
						tv = f.session(mode, 0)
						tv.NowPlayingItem.ID = tablet.NowPlayingItem.ID
					case "views":
						f.deniedPath = "/UserViews"
						if kind == "emby" {
							f.deniedPath = "/Users/" + nativeProfile + "/Views"
						}
					case "partial":
						tv.PlayState.PositionTicks = new(int64(0))
					case "foreign":
						tv.UserID = nativeFolder
					case "unauthorized":
						f.status = http.StatusUnauthorized
					}
					rows := []mediasession.Session{tablet, tv}
					if strings.HasSuffix(mode, "first") {
						rows[0], rows[1] = tv, tablet
					}
					if mode == "ambiguous" {
						rows = append(rows, f.session(mode, 0), f.session(mode, 1e8))
					}
					if mode == "bad installation" {
						foreign := f.session("third", 0)
						foreign.NowPlayingItem.ServerID = nativeFolder
						rows = append(rows, foreign)
					}
					require.Error(t, poll(rows...))
					live, err := s.Streams(t.Context())
					require.NoError(t, err)
					require.Empty(t, live.Items)
					during, err := db.Plays(t.Context(), 100, nil)
					require.NoError(t, err)
					require.Equal(t, before, during)
					f.item, f.deniedPath = original, ""
					require.NoError(t, poll(f.session(mode, 0)))
					after, err := db.Plays(t.Context(), 100, nil)
					require.NoError(t, err)
					split := strings.HasPrefix(mode, "idle") || strings.HasPrefix(mode, "switch") || mode == "detail"
					require.Equal(t, !split, after[0].ID == before[0].ID)
					require.Equal(t, new(!split), after[0].Completed)
					require.Nil(t, after[0].WatchedSeconds)
					require.Nil(t, after[0].PausedSeconds)
				})
			}
		})
	}
}
