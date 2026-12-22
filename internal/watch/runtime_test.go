// SPDX-License-Identifier: GPL-2.0-or-later

package watch

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/mediasession"
	"github.com/curatebrr/curatebrr/internal/store"
	"github.com/curatebrr/curatebrr/internal/store/storetest"
)

func chooseUses(t *testing.T, db *store.Store, change func(groups.Settings)) {
	t.Helper()
	snap, err := db.GroupSettings(t.Context(), groups.Providers{})
	require.NoError(t, err)
	change(snap.Settings)
	require.NoError(t, db.SaveGroupSettings(t.Context(), snap, snap.Settings))
}

func TestRecordingPauseDuringPlexStream(t *testing.T) {
	ctx := t.Context()
	f, silo, c := streamRig(t)
	f.at = time.Now().UTC()
	f.stream(30, "playing")
	f.poll(t)
	open, err := f.db.PlexStreams(ctx, f.c.ID)
	require.NoError(t, err)
	require.Len(t, open, 1)
	chooseUses(t, f.db, func(s groups.Settings) {
		s.Groups[groups.Playback].Options[groups.Recording] = false
		s.Connections[c.ID] = groups.Uses{}
	})
	f.stream(40, "playing")
	f.poll(t)
	live, err := f.svc.Streams(ctx)
	require.NoError(t, err)
	require.Len(t, live.Servers, 1)
	require.Len(t, live.Items, 1)
	require.Equal(t, new(40.0), live.Items[0].PositionSeconds)
	require.Zero(t, silo.count())
	open, err = f.db.PlexStreams(ctx, f.c.ID)
	require.NoError(t, err)
	require.Empty(t, open)
	chooseUses(t, f.db, func(s groups.Settings) { s.Groups[groups.Playback].Options[groups.Recording] = true })
	f.stream(50, "playing")
	f.poll(t)
	f.stream(60, "playing")
	f.poll(t)
	f.stream(60, "stopped")
	f.poll(t)
	plays, err := f.db.FilteredPlays(ctx, store.PlayFilter{ShowShort: true}, 10, nil)
	require.NoError(t, err)
	require.Len(t, plays, 1)
	require.Equal(t, new(50.0), plays[0].StartPositionSeconds)
	require.Equal(t, new(10.0), plays[0].WatchedSeconds)
}

func TestObservedLiveOnlyAndResume(t *testing.T) {
	for _, kind := range []string{"jellyfin", "emby"} {
		t.Run(kind, func(t *testing.T) {
			ctx := t.Context()
			f, lib, key := newSessionFixture(t, kind)
			at := time.Now().UTC()
			db, err := storetest.Open(ctx, filepath.Join(t.TempDir(), "watch.db"), store.WithClock(func() time.Time { return at }))
			require.NoError(t, err)
			t.Cleanup(func() { require.NoError(t, db.Close()) })
			c, err := db.CreateConnection(ctx, store.Connection{Uses: &groups.Uses{Playback: true}, Kind: kind, Name: kind, URL: "https://lab.invalid", Libraries: []store.Library{{ID: lib, Name: "Films"}}, SelectedLibraries: []string{lib}}, key)
			require.NoError(t, err)
			svc := New(db, zerolog.Nop(), f)
			svc.now = func() time.Time { return at }
			for i, record := range []bool{true, false, true} {
				chooseUses(t, db, func(s groups.Settings) { s.Groups[groups.Playback].Options[groups.Recording] = record })
				at = at.Add(5 * time.Second)
				f.rows = []mediasession.Session{f.session("tv", int64(i)*5e7)}
				require.NoError(t, svc.Poll(ctx, c.ID))
				live, err := svc.Streams(ctx)
				require.NoError(t, err)
				require.Len(t, live.Items, 1)
				require.Equal(t, new(float64(i*5)), live.Items[0].PositionSeconds)
			}
			plays, err := db.FilteredPlays(ctx, store.PlayFilter{ShowShort: true}, 10, nil)
			require.NoError(t, err)
			require.Len(t, plays, 2)
			require.Nil(t, plays[0].WatchedSeconds)
			require.Nil(t, plays[0].PausedSeconds)
		})
	}
}

func TestSiloOverlapAfterRestart(t *testing.T) {
	ctx := t.Context()
	at := time.Date(2026, 12, 5, 12, 2, 0, 0, time.UTC)
	path := filepath.Join(t.TempDir(), "watch.db")
	open := func() *store.Store {
		db, err := storetest.Open(ctx, path, store.WithClock(func() time.Time { return at }))
		require.NoError(t, err)
		return db
	}
	db := open()
	var reads atomic.Int32
	var resumed atomic.Bool
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reads.Add(1)
		entries := []any{historyEntry("before", 1)}
		if resumed.Load() {
			entries = append(entries, historyEntry("late", 0), historyEntry("gap", 3), historyEntry("after", 6))
			crossing := historyEntry("crossing", 6)
			crossing.StartedAt = historyEntry("", 1).StartedAt
			entries = append(entries, crossing)
		}
		siloHistory(t, entries...)(w, r)
	}))
	defer remote.Close()
	c, err := db.CreateConnection(ctx, store.Connection{Uses: &groups.Uses{Playback: true}, Kind: "silo", Name: "Silo", URL: remote.URL}, "key")
	require.NoError(t, err)
	poll := func() {
		t.Helper()
		require.NoError(t, New(db, zerolog.Nop(), nil, WithSiloReadInterval(0)).Poll(ctx, c.ID))
	}
	poll()
	require.EqualValues(t, 3, reads.Load())
	chooseUses(t, db, func(s groups.Settings) { s.Connections[c.ID] = groups.Uses{Playback: true, Paused: true} })
	poll()
	require.EqualValues(t, 3, reads.Load())
	require.NoError(t, db.Close())
	db = open()
	defer func() { require.NoError(t, db.Close()) }()
	poll()
	require.EqualValues(t, 3, reads.Load())
	at = at.Add(2 * time.Minute)
	chooseUses(t, db, func(s groups.Settings) { s.Connections[c.ID] = groups.Uses{Playback: true} })
	resumed.Store(true)
	poll()
	plays, err := db.Plays(ctx, 10, nil)
	require.NoError(t, err)
	ids := make([]string, 0, len(plays))
	for _, p := range plays {
		ids = append(ids, p.NativeID)
	}
	require.Equal(t, []string{"after", "before", "late"}, ids)
}

func TestRecentlyAddedIndependentSelection(t *testing.T) {
	var calls atomic.Int32
	svc, plexID := recentService(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path != "/api/v2/catalog" {
			t.Errorf("unexpected request %s", r.URL)
			w.WriteHeader(500)
			return
		}
		_, _ = fmt.Fprint(w, `{"items":[{"content_id":"movie-tmdb-42","type":"movie"}],"total":1,"total_exact":true}`)
	}, "movie")
	id := siloConnection(t, svc).ID
	ctx := t.Context()
	chooseUses(t, svc.db, func(s groups.Settings) {
		s.Connections[id] = groups.Uses{RecentlyAdded: true}
		s.Connections[plexID] = groups.Uses{Playback: true}
		s.Groups[groups.Playback].Options[groups.Recording] = false
		s.Groups[groups.Playback].Options[groups.RecentlyAdded] = true
	})
	require.NoError(t, svc.Poll(ctx, id))
	items, failed, err := svc.RecentlyAdded(ctx, "movie")
	require.NoError(t, err)
	require.Empty(t, failed)
	require.Len(t, items, 1)
	require.Equal(t, []string{"silo"}, items[0].Servers)
	_, err = svc.LibraryCounts(ctx, id)
	require.NoError(t, err)
	require.EqualValues(t, 2, calls.Load())
	chooseUses(t, svc.db, func(s groups.Settings) { s.Connections[id] = groups.Uses{RecentlyAdded: true, Paused: true} })
	_, err = svc.LibraryCounts(ctx, id)
	require.ErrorIs(t, err, store.ErrConnectionNotFound)
	items, failed, err = svc.RecentlyAdded(ctx, "movie")
	require.NoError(t, err)
	require.Empty(t, items)
	require.Empty(t, failed)
	require.EqualValues(t, 2, calls.Load())
}

func TestTautulliPauseInFlightAndResume(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "watch.db")
	at := time.Unix(1700000200, 0)
	db, err := storetest.Open(ctx, path, store.WithClock(func() time.Time { return at }))
	require.NoError(t, err)
	var pause atomic.Bool
	var reads atomic.Int32
	var source store.Connection
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reads.Add(1)
		switch r.URL.Path {
		case "/other/identity":
			_, _ = fmt.Fprint(w, `{"MediaContainer":{"machineIdentifier":"unrelated"}}`)
		case "/plex/identity":
			_, _ = fmt.Fprint(w, `{"MediaContainer":{"machineIdentifier":"server"}}`)
		case "/plex/status/sessions/history/all":
			_, _ = fmt.Fprint(w, `{"MediaContainer":{"size":0,"totalSize":0,"Metadata":[]}}`)
		case "/tautulli/api/v2":
			data := "[]"
			switch r.URL.Query().Get("cmd") {
			case "get_server_info":
				data = `{"pms_identifier":"server"}`
			case "get_history":
				if pause.CompareAndSwap(true, false) {
					snap, e := db.GroupSettings(ctx, groups.Providers{})
					if e == nil {
						snap.Settings.Connections[source.ID] = groups.Uses{Playback: true, Paused: true}
						e = db.SaveGroupSettings(ctx, snap, snap.Settings)
					}
					if e != nil {
						t.Error(e)
					}
				}
				data = `{"recordsFiltered":4,"data":[
 {"row_id":1,"user_id":1,"started":1700000000,"stopped":1700000100},
 {"row_id":2,"user_id":1,"started":1700000199,"stopped":1700000401},
 {"row_id":3,"user_id":1,"started":1700000500,"stopped":1700000550},
 {"row_id":4,"user_id":1,"started":1700000800,"stopped":1700000900}]}`
			}
			_, _ = fmt.Fprintf(w, `{"response":{"result":"success","data":%s}}`, data)
		default:
			t.Errorf("unexpected request %s", r.URL)
			w.WriteHeader(404)
		}
	}))
	defer remote.Close()
	create := func(kind, base string) store.Connection {
		c, err := db.CreateConnection(ctx, store.Connection{Uses: &groups.Uses{Playback: true}, Kind: kind, URL: remote.URL + base}, "key")
		require.NoError(t, err)
		return c
	}
	plex := create("plex", "/plex")
	source = create("tautulli", "/tautulli")
	other := create("silo", "/disabled")
	chooseUses(t, db, func(s groups.Settings) {
		s.Connections[other.ID] = groups.Uses{}
		s.Connections[plex.ID] = groups.Uses{Playback: true, Paused: true}
	})
	require.ErrorIs(t, db.StartTautulli(ctx, source), store.ErrPaused)
	at = time.Unix(1700000400, 0)
	chooseUses(t, db, func(s groups.Settings) { s.Connections[plex.ID] = groups.Uses{Playback: true} })
	at = time.Unix(1700000500, 0)
	chooseUses(t, db, func(s groups.Settings) { s.Groups[groups.Playback].Options[groups.Tautulli] = false })
	at = time.Unix(1700000700, 0)
	chooseUses(t, db, func(s groups.Settings) { s.Groups[groups.Playback].Options[groups.Tautulli] = true })
	at = time.Unix(1700001000, 0)
	require.NoError(t, db.StartTautulli(ctx, source))
	poll := func() error {
		return New(db, zerolog.Nop(), nil, WithTautulliRequestInterval(testTautulliInterval)).Poll(ctx, source.ID)
	}
	pause.Store(true)
	require.ErrorIs(t, poll(), store.ErrPaused)
	require.NoError(t, poll())
	require.EqualValues(t, 4, reads.Load())
	state, err := db.TautulliImport(ctx, source.ID)
	require.NoError(t, err)
	require.Equal(t, "running", state.Status)
	require.Zero(t, state.Imported)
	require.NoError(t, db.Close())
	db, err = storetest.Open(ctx, path)
	require.NoError(t, err)
	defer func() { require.NoError(t, db.Close()) }()
	create("plex", "/other")
	chooseUses(t, db, func(s groups.Settings) {
		s.Connections[source.ID] = groups.Uses{Playback: true}
		s.Connections[plex.ID] = groups.Uses{Playback: true, Paused: true}
	})
	require.ErrorIs(t, db.StartTautulli(ctx, source), store.ErrPaused)
	require.NoError(t, poll())
	require.EqualValues(t, 4, reads.Load())
	state, err = db.TautulliImport(ctx, source.ID)
	require.NoError(t, err)
	require.Equal(t, "running", state.Status)
	chooseUses(t, db, func(s groups.Settings) { s.Connections[plex.ID] = groups.Uses{Playback: true} })
	require.NoError(t, poll())
	state, err = db.TautulliImport(ctx, source.ID)
	require.NoError(t, err)
	require.Equal(t, "done", state.Status)
	require.Equal(t, 2, state.Imported)
	plays, err := db.FilteredPlays(ctx, store.PlayFilter{ShowShort: true}, 10, nil)
	require.NoError(t, err)
	require.Len(t, plays, 2)
	require.Equal(t, "tautulli:4", plays[0].NativeID)
	require.Equal(t, "tautulli:1", plays[1].NativeID)
}

func TestSiloStreamCacheAcrossPause(t *testing.T) {
	f, silo, c := streamRig(t)
	ctx := t.Context()
	silo.set(200, siloSession("s", "Before", f.at, false, 60))
	list, err := f.svc.Streams(ctx)
	require.NoError(t, err)
	require.Len(t, list.Items, 1)
	for _, paused := range []bool{true, false} {
		chooseUses(t, f.db, func(s groups.Settings) { s.Connections[c.ID] = groups.Uses{Playback: true, Paused: paused} })
		list, err = f.svc.Streams(ctx)
		require.NoError(t, err)
		require.Empty(t, list.Items)
		require.Equal(t, 1, silo.count())
	}
	silo.set(200, siloSession("s", "Now", f.at, false, 65))
	f.at = f.at.Add(SiloSessionTTL)
	list, err = f.svc.Streams(ctx)
	require.NoError(t, err)
	require.Len(t, list.Items, 1)
	require.Equal(t, new("Now"), list.Items[0].Title)
}

func TestPlexDuplicateOwnerFollowsPlaybackUses(t *testing.T) {
	f := newRepairPlex(t)
	ctx := t.Context()
	f.at = time.Now().UTC()
	other, err := f.db.CreateConnection(ctx, store.Connection{Uses: &groups.Uses{Playback: true}, Kind: "plex", Name: "Also Plex", URL: f.c.URL}, "fake")
	require.NoError(t, err)
	first, second := min(f.c.ID, other.ID), max(f.c.ID, other.ID)
	f.stream(11, "playing")
	for _, record := range []bool{false, true} {
		for _, paused := range []bool{false, true} {
			chooseUses(t, f.db, func(s groups.Settings) {
				s.Groups[groups.Playback].Options[groups.Recording] = record
				s.Connections[first] = groups.Uses{Playback: true, Paused: paused}
			})
			f.at = f.at.Add(10 * time.Second)
			require.NoError(t, f.svc.Poll(ctx, second))
			require.NoError(t, f.svc.Poll(ctx, first))
			live, err := f.svc.Streams(ctx)
			require.NoError(t, err)
			require.Len(t, live.Items, 1)
			if paused {
				require.Equal(t, second, live.Items[0].ConnectionID)
			} else {
				require.Equal(t, first, live.Items[0].ConnectionID)
			}
		}
	}
}
