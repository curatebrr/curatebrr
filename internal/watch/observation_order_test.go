// SPDX-License-Identifier: GPL-2.0-or-later

package watch

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/mediasession"
	"github.com/curatebrr/curatebrr/internal/store"
)

// Metadata for a tablet stalls after the earlier response has already
// shown the TV idle. A second connection sees the original title again.
func TestObservedEarlierBoundary(t *testing.T) {
	for _, kind := range []string{"jellyfin", "emby"} {
		for _, mode := range []string{"idle", "switch", "excluded return", "confirmation only", "canceled", "rotated"} {
			if kind == "emby" && mode == "confirmation only" {
				continue
			}
			t.Run(kind+"/"+mode, func(t *testing.T) {
				db, r, a, b := newOverlappingReads(t, kind)
				f, g := r.first, r.second
				service := func() *Service { return New(db, zerolog.Nop(), r) }
				s := service()
				g.rows = []mediasession.Session{g.session("tv", 19e8)}
				g.rows[0].DeviceName = "TV"
				require.NoError(t, s.Poll(t.Context(), b))
				if mode == "switch" {
					f.item = strings.Repeat("3", 32)
				}
				tv := f.session("tv", 0)
				if mode != "switch" {
					tv.NowPlayingItem = nil
					tv.PlayState.PositionTicks = nil
				}
				tablet := f.session("tablet", 0)
				f.rows = []mediasession.Session{tablet, tv}
				ret := g.session("tv", 0)
				ret.DeviceName = "TV"
				r.confirmation = []mediasession.Session{tablet, ret}
				g.rows = []mediasession.Session{ret}
				if mode == "excluded return" {
					g.folder = strings.Repeat("e", 32)
				}
				if mode == "confirmation only" {
					// The TV is absent in the primary. The tablet's check-in
					// triggers the second read, which includes the TV.
					g.rows = []mediasession.Session{g.session("peer", 1e8)}
					r.secondConfirmation = []mediasession.Session{g.rows[0], ret}
				}
				synctest.Test(t, func(t *testing.T) {
					ctx, cancel := context.WithCancel(t.Context())
					defer cancel()
					r.hold = true
					r.started, r.release = make(chan struct{}), make(chan struct{})
					first, second := make(chan error, 1), make(chan error, 1)
					go func() { first <- s.Poll(t.Context(), a) }()
					<-r.started
					go func() { second <- s.Poll(ctx, b) }()
					synctest.Wait()
					select {
					case err := <-second:
						close(r.release)
						require.NoError(t, <-first)
						t.Fatalf("later response passed the pending boundary: %v", err)
					default:
					}
					if mode == "canceled" {
						cancel()
						require.ErrorIs(t, <-second, context.Canceled)
					}
					if mode == "rotated" {
						c, credential, err := db.ConnectionWithCredential(t.Context(), b)
						require.NoError(t, err)
						_, err = db.UpdateConnection(t.Context(), c, new(credential+"2"))
						require.NoError(t, err)
					}
					close(r.release)
					require.NoError(t, <-first)
					if mode == "rotated" {
						require.ErrorIs(t, <-second, store.ErrConnectionChanged)
					} else if mode != "canceled" {
						require.NoError(t, <-second)
					}
					require.Empty(t, s.observations.pending)
				})
				g.folder = nativeFolder
				g.rows = []mediasession.Session{ret}
				require.NoError(t, service().Poll(t.Context(), b))
				all, err := db.Plays(t.Context(), 10, nil)
				require.NoError(t, err)
				var plays []store.Play
				for _, play := range all {
					if play.Player != nil && *play.Player == "TV" {
						plays = append(plays, play)
					}
				}
				require.Len(t, plays, 2)
				require.Equal(t, new(false), plays[0].Completed)
				require.Nil(t, plays[0].WatchedSeconds)
				require.Nil(t, plays[0].PausedSeconds)
				require.Equal(t, new(true), plays[1].Completed)
			})
		}
	}
}

func TestObservedStaleConfirmation(t *testing.T) {
	db, r, a, b := newOverlappingReads(t, "jellyfin")
	tv, tablet := r.first.session("tv", 19e8), r.first.session("tablet", 18e8)
	tv.DeviceName, tablet.DeviceName = "TV", "Tablet"
	r.first.rows = []mediasession.Session{tv, tablet}
	r.confirmation = []mediasession.Session{tablet, tv}
	r.blockConfirmation = true
	r.second.folder = strings.Repeat("d", 32)
	r.second.rows = []mediasession.Session{r.second.session("tv", 0)}
	s := New(db, zerolog.Nop(), r)
	r.pollSecondBeforeFirstReturns(t, s, a, b)
	plays, err := db.Plays(t.Context(), 10, nil)
	require.NoError(t, err)
	require.Len(t, plays, 2)
	for _, p := range plays {
		if *p.Player == "TV" {
			require.Nil(t, p.Completed)
			require.Nil(t, p.EndPositionSeconds)
		} else {
			require.Equal(t, new(true), p.Completed)
		}
	}
}

func TestObservedJellyfinPauseGap(t *testing.T) {
	db, r, id, _ := newOverlappingReads(t, "jellyfin")
	f := &changingSessions{sessionFixture: r.first}
	now := time.Now()
	s := New(db, zerolog.Nop(), f, func(s *Service) { s.now = func() time.Time { return now } })
	tv := f.session("tv", 1e8)
	tv.PlayState.IsPaused = new(true)
	for i, want := range []*float64{nil, nil, nil, new(10.0), new(10.0), new(10.0), new(20.0)} {
		now = now.Add(10 * time.Second)
		f.lists, f.secondStatus = 0, 0
		f.rows = []mediasession.Session{tv}
		f.second = f.rows
		if i == 1 {
			f.second = []mediasession.Session{}
		}
		if i == 4 {
			f.secondStatus = http.StatusServiceUnavailable
			require.Error(t, s.Poll(t.Context(), id))
		} else {
			require.NoError(t, s.Poll(t.Context(), id))
		}
		plays, err := db.Plays(t.Context(), 10, nil)
		require.NoError(t, err)
		require.Len(t, plays, 1)
		require.Equal(t, want, plays[0].PausedSeconds)
	}
}

func TestObservedExcludedThenIdle(t *testing.T) {
	db, r, a, b := newOverlappingReads(t, "jellyfin")
	s := New(db, zerolog.Nop(), r)
	tv := r.second.session("tv", 19e8)
	r.second.rows = []mediasession.Session{tv}
	require.NoError(t, s.Poll(t.Context(), b))

	// Only the tablet can be scoped by A. Its confirmation shows the TV stopped.
	r.first.item = strings.Repeat("4", 32)
	r.first.deniedPath, r.first.status = "/Items/"+r.second.item+"/Ancestors", http.StatusForbidden
	tablet := r.first.session("tablet", 0)
	r.first.rows = []mediasession.Session{tv, tablet}
	idle := tv
	idle.NowPlayingItem, idle.PlayState.PositionTicks = nil, nil
	r.confirmation = []mediasession.Session{idle, tablet}
	require.NoError(t, s.Poll(t.Context(), a))

	r.second.rows = []mediasession.Session{r.second.session("tv", 0)}
	require.NoError(t, New(db, zerolog.Nop(), r).Poll(t.Context(), b))
	plays, err := db.Plays(t.Context(), 10, nil)
	require.NoError(t, err)
	require.Len(t, plays, 3)
	require.Equal(t, new(r.second.item), plays[0].NativeItemID)
	require.Equal(t, new(false), plays[0].Completed)
	require.Equal(t, new(r.first.item), plays[1].NativeItemID)
	require.Equal(t, new(true), plays[2].Completed)
}

func TestObservedJellyfinReportedRuntime(t *testing.T) {
	// Item detail reports 200 seconds, which cannot resolve two different
	// player reports or establish a percentage for a different version.
	for _, tc := range []struct {
		name     string
		first    int64
		second   *int64
		position *float64
	}{
		{"matching version", 3e9, new(int64(3e9)), new(180.0)},
		{"missing confirmation runtime", 3e9, nil, nil},
		{"changed version", 3e9, new(int64(2e9)), nil},
		{"past reported end", 1e9, new(int64(1e9)), nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, r, id, _ := newOverlappingReads(t, "jellyfin")
			f := &changingSessions{sessionFixture: r.first}
			f.rows = []mediasession.Session{f.session("tv", 18e8)}
			f.rows[0].NowPlayingItem.RunTimeTicks = &tc.first
			f.second = []mediasession.Session{f.session("tv", 18e8)}
			f.second[0].NowPlayingItem.RunTimeTicks = tc.second
			s := New(db, zerolog.Nop(), f)
			require.NoError(t, s.Poll(t.Context(), id))
			plays, err := db.Plays(t.Context(), 10, nil)
			require.NoError(t, err)
			require.Len(t, plays, 1)
			require.Nil(t, plays[0].DurationSeconds)
			require.Nil(t, plays[0].Completed)
			require.Equal(t, tc.position, plays[0].EndPositionSeconds)
			live, err := s.Streams(t.Context())
			require.NoError(t, err)
			require.Len(t, live.Items, 1)
			require.Nil(t, live.Items[0].DurationSeconds)
			require.Equal(t, tc.position, live.Items[0].PositionSeconds)
		})
	}
}

// Both primary responses see a stop. Each confirmation sees the other
// device back on its old title. Waiting for both confirmations would hang.
func TestObservedCrossedConfirmations(t *testing.T) {
	db, r, a, b := newOverlappingReads(t, "jellyfin")
	service := func() *Service { return New(db, zerolog.Nop(), r) }
	s := service()
	screen := func(device string, position int64) mediasession.Session {
		row := r.first.session(device, position)
		row.DeviceName = device
		return row
	}
	r.first.rows = []mediasession.Session{screen("one", 19e8), screen("two", 19e8)}
	require.NoError(t, s.Poll(t.Context(), a))
	prepare := func(f *sessionFixture, stopped, returned string) []mediasession.Session {
		idle := screen(stopped, 0)
		idle.NowPlayingItem, idle.PlayState.PositionTicks = nil, nil
		tablet := screen("tablet-"+stopped, 0)
		f.rows = []mediasession.Session{tablet, idle}
		return []mediasession.Session{tablet, screen(returned, 0)}
	}
	r.confirmation = prepare(r.first, "one", "two")
	r.secondConfirmation = prepare(r.second, "two", "one")
	synctest.Test(t, func(t *testing.T) {
		r.hold = true
		r.started, r.release = make(chan struct{}), make(chan struct{})
		first, second := make(chan error, 1), make(chan error, 1)
		go func() { first <- s.Poll(t.Context(), a) }()
		<-r.started
		go func() { second <- s.Poll(t.Context(), b) }()
		synctest.Wait()
		close(r.release)
		require.NoError(t, <-first)
		require.NoError(t, <-second)
		require.Empty(t, s.observations.pending)
	})
	r.hold = false
	r.first.rows = []mediasession.Session{screen("one", 0), screen("two", 0)}
	require.NoError(t, service().Poll(t.Context(), a))
	all, err := db.Plays(t.Context(), 10, nil)
	require.NoError(t, err)
	for _, name := range []string{"one", "two"} {
		var completions []*bool
		for _, p := range all {
			if p.Player != nil && *p.Player == name {
				completions = append(completions, p.Completed)
			}
		}
		require.Equal(t, []*bool{new(false), new(true)}, completions, name)
	}
}

// The first connection starts a poll without the TV. The other's
// confirmation sees the TV stop before the first connection confirms
// its return. An unrelated pending tablet lookup reverses commit order.
func TestObservedSuccessiveConfirmations(t *testing.T) {
	for _, mode := range []string{"idle", "switch", "same", "missing", "partial", "later play"} {
		t.Run(mode, func(t *testing.T) {
			db, r, a, b := newOverlappingReads(t, "jellyfin")
			s := New(db, zerolog.Nop(), r)
			tv := r.second.session("tv", 19e8)
			tv.DeviceName = "TV"
			tablet := r.second.session("tablet", 0)
			r.second.rows = []mediasession.Session{tv, tablet}
			require.NoError(t, s.Poll(t.Context(), b))

			replay := r.first.session("tv", 0)
			replay.DeviceName = "TV"
			witness := r.first.session("witness", 0)
			r.first.rows = []mediasession.Session{witness}
			r.confirmation = []mediasession.Session{witness, replay}
			r.second.rows = []mediasession.Session{tablet}
			r.secondConfirmation = []mediasession.Session{tablet}
			signal := r.second.session("tv", 0)
			switch mode {
			case "idle":
				signal.NowPlayingItem, signal.PlayState.PositionTicks = nil, nil
			case "switch", "later play":
				signal.NowPlayingItem.ID = strings.Repeat("7", 32)
			case "partial":
				signal.NowPlayingItem = nil
			}
			if mode != "missing" {
				r.secondConfirmation = append(r.secondConfirmation, signal)
			}

			synctest.Test(t, func(t *testing.T) {
				// Hold B just before its commit, after it received both lists.
				pending := s.observations.begin()
				s.observations.sampled(pending, "jellyfin", []mediasession.Session{{
					ServerID: nativeServer, UserID: nativeProfile, DeviceID: "tablet",
				}})
				r.hold = true
				r.started, r.release = make(chan struct{}), make(chan struct{})
				first, second := make(chan error, 1), make(chan error, 1)
				go func() { first <- s.Poll(t.Context(), a) }()
				<-r.started
				go func() { second <- s.Poll(t.Context(), b) }()
				synctest.Wait()
				require.Nil(t, r.secondConfirmation)
				close(r.release)
				require.NoError(t, <-first)
				if mode == "later play" {
					// B's old switch must not unlink a newer saved play.
					r.hold = false
					r.first.item = strings.Repeat("8", 32)
					later := r.first.session("tv", 19e8)
					later.DeviceName = "TV"
					r.first.rows = []mediasession.Session{later}
					require.NoError(t, s.Poll(t.Context(), a))
				}
				s.observations.publish(pending, "pending", observationPoll{}, nil)
				require.NoError(t, <-second)
				require.Empty(t, s.observations.pending)
			})

			r.second.item = r.first.item
			replay.NowPlayingItem.ID = r.second.item
			r.second.rows = []mediasession.Session{replay}
			require.NoError(t, New(db, zerolog.Nop(), r).Poll(t.Context(), b))
			plays, err := db.Plays(t.Context(), 10, nil)
			require.NoError(t, err)
			var completed []*bool
			for _, p := range plays {
				if p.Player != nil && *p.Player == "TV" {
					completed = append(completed, p.Completed)
				}
			}
			want := []*bool{new(true)}
			switch mode {
			case "idle", "switch":
				want = []*bool{new(false), new(true)}
			case "later play":
				want = []*bool{new(true), new(true)}
			}
			require.Equal(t, want, completed)
		})
	}
}

type delayedSessionList struct {
	*sessionFixture
	now                      time.Time
	delay, confirmationDelay time.Duration
}

func (f *delayedSessionList) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.Path == "/Sessions" {
		f.now = f.now.Add(f.delay)
		f.delay, f.confirmationDelay = f.confirmationDelay, 0
	}
	return f.sessionFixture.RoundTrip(req)
}

func TestObservedDelayedSessionList(t *testing.T) {
	for _, kind := range []string{"jellyfin", "emby"} {
		t.Run(kind, func(t *testing.T) {
			db, r, id, _ := newOverlappingReads(t, kind)
			f := &delayedSessionList{sessionFixture: r.first}
			start := time.Now()
			s := New(db, zerolog.Nop(), f, func(s *Service) { s.now = func() time.Time { return f.now } })
			for i, step := range []struct {
				start, delay, confirmationDelay time.Duration
				total                           *float64
			}{
				{0, 0, 0, nil},
				{10, 5, 0, nil}, // Responses 15s apart despite regular starts.
				{20, 0, 0, new(5.0)},
				{30, 0, 0, new(15.0)},
				{40, 9, 0, new(15.0)},
				{52, 0, 0, new(15.0)}, // Starts 12s apart despite adjacent responses.
				{62, 0, 0, new(25.0)},
				{72, 0, 6, new(35.0)}, // Only the primary list timestamps the observation.
				{82, 0, 0, new(45.0)},
			} {
				f.now = start.Add(step.start * time.Second)
				f.delay = step.delay * time.Second
				f.confirmationDelay = step.confirmationDelay * time.Second
				f.rows = []mediasession.Session{f.session("tv", int64(i)*1e8)}
				require.NoError(t, s.Poll(t.Context(), id))
				plays, err := db.Plays(t.Context(), 10, nil)
				require.NoError(t, err)
				require.Len(t, plays, 1)
				if kind == "emby" {
					require.Equal(t, step.total, plays[0].PausedSeconds, "step %d", i)
				} else {
					require.Equal(t, step.total, plays[0].WatchedSeconds, "step %d", i)
				}
			}
		})
	}
}

// Only the follow-up sees the stop. Its publication must wake the
// returning device even though the primary still showed the same item.
func TestObservedReturnWaitsForConfirmedStop(t *testing.T) {
	db, r, a, b := newOverlappingReads(t, "jellyfin")
	s := New(db, zerolog.Nop(), r)
	tv := r.first.session("tv", 19e8)
	r.first.rows = []mediasession.Session{tv}
	require.NoError(t, s.Poll(t.Context(), a))
	idle := tv
	idle.NowPlayingItem, idle.PlayState.PositionTicks = nil, nil
	r.confirmation = []mediasession.Session{idle}
	r.second.rows = []mediasession.Session{r.second.session("tv", 0)}
	synctest.Test(t, func(t *testing.T) {
		key := "sessions:jellyfin:" + nativeServer + ":" + nativeProfile
		require.NoError(t, s.lock(t.Context(), key))
		done := make(chan error, 2)
		go func() { done <- s.Poll(t.Context(), a) }()
		synctest.Wait()
		go func() { done <- s.Poll(t.Context(), b) }()
		synctest.Wait()
		s.unlock(key)
		require.NoError(t, <-done)
		require.NoError(t, <-done)
		require.Empty(t, s.observations.pending)
	})
	plays, err := db.Plays(t.Context(), 10, nil)
	require.NoError(t, err)
	require.Len(t, plays, 2)
	require.ElementsMatch(t, []*bool{new(true), new(false)}, []*bool{plays[0].Completed, plays[1].Completed})
}

// A first sighting is about to commit, a later TV stop is still resolving
// the tablet, and a third connection sees a replay. The device has no
// saved link until the first poll releases the profile lock.
func TestObservedLinkCreatedWhileWaitingForProfile(t *testing.T) {
	for _, kind := range []string{"jellyfin", "emby"} {
		t.Run(kind, func(t *testing.T) {
			db, r, stop, first := newOverlappingReads(t, kind)
			_, lib, credential := newSessionFixture(t, kind)
			replay, err := db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Playback: true}, Kind: kind, Name: "replay", URL: "https://second.invalid:8443", Libraries: []store.Library{{ID: lib, Name: "Films"}}, SelectedLibraries: []string{lib}}, credential+"replay")
			require.NoError(t, err)
			s := New(db, zerolog.Nop(), r)
			tv := r.second.session("tv", 19e8)
			tv.DeviceName = "TV"
			idle := tv
			idle.NowPlayingItem, idle.PlayState.PositionTicks = nil, nil
			r.first.rows = []mediasession.Session{idle, r.first.session("tablet", 0)}
			r.second.rows = []mediasession.Session{tv}
			synctest.Test(t, func(t *testing.T) {
				start := func(id string) <-chan error {
					done := make(chan error, 1)
					go func() { done <- s.Poll(t.Context(), id) }()
					synctest.Wait()
					return done
				}
				key := "sessions:" + kind + ":" + nativeServer + ":" + nativeProfile
				require.NoError(t, s.lock(t.Context(), key))
				firstDone := start(first)
				r.started, r.release = make(chan struct{}), make(chan struct{})
				r.hold = true
				r.first.rows[1].PlayState.PositionTicks = nil // No later Jellyfin confirmation of the stop.
				stopDone := start(stop)
				<-r.started
				// Give each waiter a separate wake-up so the first commit wins
				// deterministically, without scheduling assumptions or sleeps.
				firstGate := s.polling[key]
				replayGate := make(chan struct{})
				s.polling[key] = replayGate
				r.second.rows[0].PlayState.PositionTicks = new(int64(0))
				replayDone := start(replay.ID)
				delete(s.polling, key)
				close(firstGate)
				require.NoError(t, <-firstDone)
				close(replayGate)
				synctest.Wait()
				close(r.release)
				require.NoError(t, <-stopDone)
				require.NoError(t, <-replayDone)
				require.Empty(t, s.observations.pending)
			})
			plays, err := db.Plays(t.Context(), 10, nil)
			require.NoError(t, err)
			var completed []*bool
			for _, p := range plays {
				if p.Player != nil && *p.Player == "TV" {
					completed = append(completed, p.Completed)
					require.Nil(t, p.PausedSeconds)
					require.Nil(t, p.WatchedSeconds)
				}
			}
			require.ElementsMatch(t, []*bool{new(false), new(true)}, completed)
		})
	}
}
