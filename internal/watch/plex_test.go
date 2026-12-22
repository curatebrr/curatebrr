// SPDX-License-Identifier: GPL-2.0-or-later

package watch

import (
	"cmp"
	"encoding/json/v2"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/plex"
	"github.com/curatebrr/curatebrr/internal/store"
	"github.com/curatebrr/curatebrr/internal/store/storetest"
)

func TestPlexAccounting(t *testing.T) {
	type step struct {
		key, state string // an empty key means Plex reports no session
		offset     float64
		gap        time.Duration // clock advance before this poll, beyond the 10s cadence
		outage     bool          // Plex answers 503 and the retry follows at once
		items      string        // raw sessions, for a session that reports neither offset nor state
	}
	type open struct {
		start, watched, paused *float64
		missed                 int
	}
	type play struct {
		start, watched, paused, end *float64
		ended                       time.Duration // after the first poll's clock
	}
	type row struct {
		name     string
		duration float64 // seconds Plex reports for the item; zero leaves it unreported
		steps    []step
		open     *open
		play     *play
		delta    float64 // tolerance on watched and paused seconds
		endDelta float64 // tolerance on the end position
	}
	playing := func(offset float64) step { return step{key: "1", state: "playing", offset: offset} }
	next := step{key: "2", state: "playing"}
	absent, outage := step{}, step{outage: true}
	played20 := []step{playing(0), playing(10), playing(20)}
	// phased plays 150s, pauses 60s and plays 150s more, with polls landing phase seconds into each interval.
	phased := func(phase float64) row {
		var steps []step
		for elapsed := phase; elapsed < 380; elapsed += 10 {
			switch {
			case elapsed >= 360:
				steps = append(steps, absent)
			case elapsed >= 210:
				steps = append(steps, playing(elapsed-60))
			case elapsed >= 150:
				steps = append(steps, step{key: "1", state: "paused", offset: 150})
			default:
				steps = append(steps, playing(elapsed))
			}
		}
		steps[0].gap = time.Duration(phase * float64(time.Second))
		last := phase + 350
		return row{
			name:  fmt.Sprintf("polled %.1fs into a played, paused and resumed item", phase),
			steps: steps,
			play:  &play{start: new(0.0), watched: new(300.0), paused: new(60.0), end: new(last - 60), ended: time.Duration(last * float64(time.Second))},
			delta: 10,
		}
	}
	// reported15 plays a track that began lead seconds before the first poll. The client reports
	// its position every 15s, as Plexamp does, against the 10s polls. The recorder must end the play at
	// the last poll that saw it, within one poll of the track's end, and count within 5% of the track.
	// Plexamp may move on before the item's listed length, so listed can exceed the played length.
	reported15 := func(length, lead float64, after string) row {
		var steps []step
		last := 0.0
		for elapsed := 0.0; elapsed+lead < length; elapsed += 10 {
			steps = append(steps, playing(15*math.Floor((elapsed+lead)/15)))
			last = elapsed
		}
		r := row{
			name:     fmt.Sprintf("15s reports from %.1fs into a %.0fs track, then %s", lead, length, after),
			duration: length,
			play:     &play{start: new(0.0), watched: new(length), paused: new(0.0), end: new(length), ended: time.Duration(last * float64(time.Second))},
			delta:    length * 0.05,
			endDelta: 10,
		}
		if after == "the next track" {
			steps = append(steps, next)
			r.open = &open{start: new(0.0), watched: new(0.0), paused: new(0.0)}
		} else {
			steps = append(steps, absent, absent)
		}
		r.steps = steps
		return r
	}
	movedOn := func(listed float64, r row) row {
		r.name += fmt.Sprintf(" listed at %.0fs", listed)
		r.duration = listed
		return r
	}
	tests := []row{
		{name: "seek forward counts one interval", steps: []step{playing(0), playing(200)}, open: &open{start: new(0.0), watched: new(10.0), paused: new(0.0)}},
		{name: "seek backward counts nothing", steps: []step{playing(200), playing(10)}, open: &open{start: new(200.0), watched: new(0.0), paused: new(0.0)}},
		{name: "buffering is not paused", steps: []step{{key: "1", state: "buffering"}, playing(4)}, open: &open{start: new(0.0), watched: new(4.0), paused: new(0.0)}},
		{name: "explicit stop", steps: []step{playing(0), playing(10), {key: "1", state: "stopped", offset: 20}}, play: &play{start: new(0.0), watched: new(10.0), paused: new(0.0), end: new(10.0), ended: 10 * time.Second}},
		{name: "absent then present", steps: []step{playing(0), absent, playing(20)}, open: &open{start: new(0.0), watched: new(20.0), paused: new(0.0)}},
		{name: "absent once", steps: []step{playing(0), playing(10), absent}, open: &open{start: new(0.0), watched: new(10.0), paused: new(0.0), missed: 1}},
		{name: "first offset 10 counts from the start", steps: []step{playing(10)}, open: &open{start: new(0.0), watched: new(10.0), paused: new(0.0)}},
		{name: "first offset 11 counts from the start", steps: []step{playing(11)}, open: &open{start: new(0.0), watched: new(11.0), paused: new(0.0)}},
		{name: "first offset 12 is a resume", steps: []step{playing(12)}, open: &open{start: new(12.0), watched: new(0.0), paused: new(0.0)}},
		{
			name:  "next item after a long pause starts fresh",
			steps: []step{playing(0), {key: "1", state: "paused", offset: 100, gap: 90 * time.Second}, {key: "2", state: "playing", offset: 3}},
			play:  &play{start: new(0.0), watched: new(100.0), paused: new(0.0), end: new(100.0), ended: 100 * time.Second},
			open:  &open{start: new(0.0), watched: new(3.0), paused: new(0.0)},
		},
		{
			name:  "next item without offset or state stays unknown",
			steps: []step{playing(42), {items: `[{"sessionKey":"one","ratingKey":"2","User":{"id":42,"title":"Shared"},"Session":{"id":"session"}}]`}},
			play:  &play{start: new(42.0), watched: new(0.0), paused: new(0.0), end: new(42.0)},
			open:  &open{},
		},
		{name: "absence after the item ran out adds its final slice", duration: 25, steps: append(played20, absent, absent), play: &play{start: new(0.0), watched: new(25.0), paused: new(0.0), end: new(25.0), ended: 20 * time.Second}},
		{name: "absence with more left than one interval adds nothing", duration: 35, steps: append(played20, absent, absent), play: &play{start: new(0.0), watched: new(20.0), paused: new(0.0), end: new(20.0), ended: 20 * time.Second}},
		{name: "next item after the item ran out adds its final slice", duration: 25, steps: append(played20, next), play: &play{start: new(0.0), watched: new(25.0), paused: new(0.0), end: new(25.0), ended: 20 * time.Second}, open: &open{start: new(0.0), watched: new(0.0), paused: new(0.0)}},
		{name: "absence after an outage adds nothing", duration: 25, steps: append(played20, outage, absent, absent), play: &play{start: new(0.0), watched: new(20.0), paused: new(0.0), end: new(20.0), ended: 20 * time.Second}},
		{name: "next item after an outage adds nothing", duration: 25, steps: append(played20, outage, next), play: &play{start: new(0.0), watched: new(20.0), paused: new(0.0), end: new(20.0), ended: 20 * time.Second}, open: &open{start: new(0.0), watched: new(0.0), paused: new(0.0)}},
		{name: "absence after a long gap adds nothing", duration: 25, steps: append(played20, step{gap: 20 * time.Second}, absent), play: &play{start: new(0.0), watched: new(20.0), paused: new(0.0), end: new(20.0), ended: 20 * time.Second}},
		{name: "next item after a long gap adds nothing", duration: 25, steps: append(played20, step{key: "2", state: "playing", gap: 20 * time.Second}), play: &play{start: new(0.0), watched: new(20.0), paused: new(0.0), end: new(20.0), ended: 20 * time.Second}, open: &open{start: new(0.0), watched: new(0.0), paused: new(0.0)}},
		phased(0), phased(2.5), phased(5), phased(9.5),
		{name: "seek forward after a quiet poll counts the wall time since the play could have begun", steps: []step{playing(0), playing(0), playing(200)}, open: &open{start: new(0.0), watched: new(25.0), paused: new(0.0)}},
		{name: "seek forward after a quiet poll from a mid-item start counts the wall time since the first poll", steps: []step{playing(200), playing(200), playing(400)}, open: &open{start: new(200.0), watched: new(20.0), paused: new(0.0)}},
		reported15(311, 0, "the next track"), reported15(311, 2.5, "the next track"), reported15(311, 5, "the next track"), reported15(311, 9.5, "the next track"),
		reported15(311, 0, "nothing"), reported15(311, 7.5, "nothing"), reported15(308, 9.5, "the next track"), reported15(308, 9, "nothing"),
		reported15(60, 9.5, "the next track"), reported15(179, 9.5, "nothing"), reported15(49, 9.5, "the next track"), reported15(43, 3, "nothing"), movedOn(311, reported15(297, 0, "the next track")), movedOn(311, reported15(297, 9.5, "the next track")),
		{name: "a seek before the first stall counts no more than one interval before the first poll", steps: []step{playing(0), playing(200), playing(200)}, open: &open{start: new(0.0), watched: new(20.0), paused: new(0.0)}},
		{name: "a slower reporter that moves on mid-item counts only the time that could have passed", duration: 300, steps: []step{playing(0), playing(0), playing(15), next}, play: &play{start: new(0.0), watched: new(35.0), paused: new(0.0), end: new(35.0), ended: 20 * time.Second}, open: &open{start: new(0.0), watched: new(0.0), paused: new(0.0)}},
		{name: "a slower reporter paused at an item change counts no end", duration: 20, steps: []step{playing(0), playing(0), {key: "1", state: "paused"}, next}, play: &play{start: new(0.0), watched: new(0.0), paused: new(10.0), end: new(0.0), ended: 20 * time.Second}, open: &open{start: new(0.0), watched: new(0.0), paused: new(0.0)}},
		{name: "a seek after slow progress holds at most one interval before the first poll", steps: []step{playing(0), playing(5), playing(10), playing(15), playing(100), playing(100)}, open: &open{start: new(0.0), watched: new(35.0), paused: new(0.0)}},
		{name: "a slower reporter shares its last gap with the next item", duration: 25, steps: []step{playing(0), playing(0), {key: "2", state: "playing", offset: 10}}, play: &play{start: new(0.0), watched: new(15.0), paused: new(0.0), end: new(15.0), ended: 10 * time.Second}, open: &open{start: new(0.0), watched: new(10.0), paused: new(0.0)}},
		{name: "a first stall after an outage earns only its own interval", steps: []step{playing(0), playing(10), outage, playing(10), playing(10), playing(40)}, open: &open{start: new(0.0), watched: new(30.0), paused: new(0.0)}},
		{name: "a pause seen after an outage ends the lag", steps: []step{playing(0), playing(0), outage, {key: "1", state: "paused"}, playing(30)}, open: &open{start: new(0.0), watched: new(10.0), paused: new(0.0)}},
		{name: "a mid-item start counts nothing before the first poll", steps: []step{playing(200), playing(300), playing(300), playing(400)}, open: &open{start: new(200.0), watched: new(30.0), paused: new(0.0)}},
		{name: "a seek after steady progress counts one interval", steps: []step{playing(0), playing(10), playing(20), playing(40)}, open: &open{start: new(0.0), watched: new(30.0), paused: new(0.0)}},
		{name: "a seek on resume counts one interval", steps: []step{playing(0), {key: "1", state: "paused"}, playing(20)}, open: &open{start: new(0.0), watched: new(10.0), paused: new(10.0)}},
		{name: "a position slower than the clock keeps the one-interval end", duration: 25, steps: []step{playing(0), playing(5), playing(10), next}, play: &play{start: new(0.0), watched: new(10.0), paused: new(0.0), end: new(10.0), ended: 20 * time.Second}, open: &open{start: new(0.0), watched: new(0.0), paused: new(0.0)}},
		{name: "a pause after the position stood still counts no more than its interval", steps: []step{playing(0), playing(0), {key: "1", state: "paused"}}, open: &open{start: new(0.0), watched: new(0.0), paused: new(10.0)}},
		{name: "a position standing through an outage earns no end credit", duration: 35, steps: []step{playing(0), playing(10), outage, playing(10), next}, play: &play{start: new(0.0), watched: new(10.0), paused: new(0.0), end: new(10.0), ended: 20 * time.Second}, open: &open{start: new(0.0), watched: new(0.0), paused: new(0.0)}},
		{name: "a position standing through a missed poll earns no end credit", duration: 35, steps: []step{playing(0), playing(10), absent, playing(10), next}, play: &play{start: new(0.0), watched: new(10.0), paused: new(0.0), end: new(10.0), ended: 30 * time.Second}, open: &open{start: new(0.0), watched: new(0.0), paused: new(0.0)}},
		{name: "a slower reporter's trailing time is not counted as pause", steps: []step{playing(0), playing(0), playing(15), playing(30), playing(30), {key: "1", state: "paused", offset: 45}, {key: "1", state: "paused", offset: 45}}, open: &open{start: new(0.0), watched: new(45.0), paused: new(10.0)}},
		{name: "a slower reporter that pauses and resumes counts the play its later reports prove", duration: 120, steps: []step{playing(0), playing(0), playing(15), playing(30), {key: "1", state: "paused", offset: 30}, {key: "1", state: "paused", offset: 30}, {key: "1", state: "paused", offset: 30}, {key: "1", state: "paused", offset: 30}, {key: "1", state: "paused", offset: 30}, {key: "1", state: "paused", offset: 30}, playing(30), playing(45), playing(60), playing(60), playing(75), playing(90), playing(90), playing(105), absent, absent}, play: &play{start: new(0.0), watched: new(120.0), paused: new(60.0), end: new(120.0), ended: 170 * time.Second}},
		{name: "a seek after a slower reporter resumes counts no more than the time since the first poll", steps: []step{playing(0), playing(0), playing(15), {key: "1", state: "paused", offset: 15}, {key: "1", state: "paused", offset: 15}, playing(15), playing(200)}, open: &open{start: new(0.0), watched: new(45.0), paused: new(10.0)}},
		{name: "a seek back after a slower reporter resumes keeps its watched time", steps: []step{playing(0), playing(0), playing(15), {key: "1", state: "paused", offset: 15}, playing(15), playing(0)}, open: &open{start: new(0.0), watched: new(15.0), paused: new(20.0)}},
		{name: "a position slower than the clock keeps the pause", steps: []step{playing(0), playing(5), {key: "1", state: "paused", offset: 10}}, open: &open{start: new(0.0), watched: new(10.0), paused: new(5.0)}},
	}
	seconds := func(t *testing.T, field string, want, got *float64, delta float64) {
		t.Helper()
		if want == nil {
			require.Nil(t, got, field)
			return
		}
		require.NotNil(t, got, field)
		require.InDelta(t, *want, *got, delta, field)
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newRepairPlex(t)
			f.metadata = map[string]string{"2": `{"ratingKey":"2","type":"track"}`}
			first := f.at
			for _, s := range tc.steps {
				f.at = f.at.Add(s.gap)
				if s.outage {
					f.status = 503
					require.Error(t, f.svc.Poll(t.Context(), f.c.ID))
					f.status = 200
					continue
				}
				f.items = cmp.Or(s.items, `[]`)
				if s.key != "" {
					item := map[string]any{"sessionKey": "one", "ratingKey": s.key, "type": "episode", "viewOffset": s.offset * 1000, "User": map[string]any{"id": 42, "title": "Shared"}, "Session": map[string]any{"id": "session"}, "Player": map[string]any{"state": s.state}}
					if tc.duration > 0 {
						item["duration"] = tc.duration * 1000
					}
					data, err := json.Marshal([]any{item})
					require.NoError(t, err)
					f.items = string(data)
				}
				f.poll(t)
			}
			streams, err := f.db.PlexStreams(t.Context(), f.c.ID)
			require.NoError(t, err)
			plays, err := f.db.Plays(t.Context(), 10, nil)
			require.NoError(t, err)
			if tc.open == nil {
				require.Empty(t, streams)
			} else {
				require.Len(t, streams, 1)
				got := streams[0]
				seconds(t, "start", tc.open.start, got.Play.StartPositionSeconds, 0)
				seconds(t, "watched", tc.open.watched, got.Play.WatchedSeconds, tc.delta)
				seconds(t, "paused", tc.open.paused, got.Play.PausedSeconds, tc.delta)
				require.Equal(t, tc.open.missed, got.MissedPolls)
			}
			if tc.play == nil {
				require.Empty(t, plays)
			} else {
				require.Len(t, plays, 1)
				got := plays[0]
				seconds(t, "start", tc.play.start, got.StartPositionSeconds, 0)
				seconds(t, "watched", tc.play.watched, got.WatchedSeconds, tc.delta)
				seconds(t, "paused", tc.play.paused, got.PausedSeconds, tc.delta)
				seconds(t, "end", tc.play.end, got.EndPositionSeconds, tc.endDelta)
				require.Equal(t, first.Add(tc.play.ended).Format(store.WatchTimeFormat), got.EndedAt)
			}
		})
	}
}

// TestPlexBackToBackReports plays a short item right after a 120s one, both reporting every 15s against 10s polls,
// as Plexamp does through an album. The short item may end before its position ever stands still.
func TestPlexBackToBackReports(t *testing.T) {
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct{ length, lead, player float64 }{
		{20, 0, 0}, {20, 9.5, 0}, {29, 9.5, 0}, {29, 4, 0}, {49, 9.5, 0}, {60, 2.5, 0}, {29, 9.5, 1},
	} {
		t.Run(fmt.Sprintf("%.0fs from %.1fs on player %.0f", tc.length, tc.lead, tc.player), func(t *testing.T) {
			sample := func(key string, start, length, poll float64, player string) *store.PlexStream {
				return &store.PlexStream{SessionKey: "39", RatingKey: key, PlayerID: player, Viewer: store.Viewer{NativeID: "1"}, LastState: "playing",
					LastPosition: new(15 * math.Floor((poll-start)/15)), Play: store.Play{DurationSeconds: new(length)}}
			}
			player := "phone"
			if tc.player > 0 {
				player = "laptop"
			}
			var stream *store.PlexStream
			var plays []*store.ViewerPlay
			end := tc.length - tc.lead
			for poll := 10 - 10*math.Ceil((120+tc.lead)/10); poll < end+10; poll += 10 {
				var s *store.PlexStream
				switch {
				case poll < -tc.lead:
					s = sample("1", -120-tc.lead, 120, poll, "phone")
				case poll < end:
					s = sample("2", -tc.lead, tc.length, poll, player)
				default:
					s = sample("3", end, 300, poll, player)
				}
				next, finished := advanceStream(stream, s, base.Add(time.Duration(poll*float64(time.Second))), 10*time.Second, false)
				stream = next
				if finished != nil {
					plays = append(plays, finished)
				}
			}
			require.Len(t, plays, 2)
			got := plays[1].Play
			if tc.player > 0 {
				// Another player earns no standing from the first one.
				require.Less(t, *got.WatchedSeconds, tc.length*0.95)
				return
			}
			require.InDelta(t, tc.length, *got.WatchedSeconds, tc.length*0.05)
			require.InDelta(t, tc.length, *got.EndPositionSeconds, 10)
		})
	}
}

// TestPlexOffGridPolls drives advanceStream at the times a connection save or restart can add between regular polls.
func TestPlexOffGridPolls(t *testing.T) {
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	type poll struct {
		at        float64
		sample    *store.PlexStream
		afterFail bool
	}
	track := func(key, viewer, player string, offset float64) *store.PlexStream {
		return &store.PlexStream{SessionKey: "39", RatingKey: key, PlayerID: player, Viewer: store.Viewer{NativeID: viewer}, LastState: "playing",
			LastPosition: new(offset), Play: store.Play{DurationSeconds: new(25.0)}}
	}
	unknown := func() *store.PlexStream {
		s := track("1", "1", "phone", 0)
		s.LastPosition = nil
		return s
	}
	for _, tc := range []struct {
		name     string
		polls    []poll
		finished []float64 // watched seconds of each finished play, in order
		open     float64   // watched seconds of the open stream
	}{
		{
			name:  "a first stall after a failed off-grid poll earns only its own interval",
			polls: []poll{{0, track("1", "1", "phone", 0), false}, {10, track("1", "1", "phone", 0), true}, {20, track("1", "1", "phone", 0), false}, {30, track("1", "1", "phone", 25), false}},
			open:  20,
		},
		{
			name:  "a first stall after a missed off-grid poll earns only its own interval",
			polls: []poll{{0, track("1", "1", "phone", 0), false}, {5, nil, false}, {10, track("1", "1", "phone", 0), false}, {20, track("1", "1", "phone", 0), false}, {30, track("1", "1", "phone", 25), false}},
			open:  20,
		},
		{
			name:  "a first stall after a failed poll and a recovery without a position earns only its own interval",
			polls: []poll{{0, track("1", "1", "phone", 0), false}, {10, unknown(), true}, {15, track("1", "1", "phone", 0), false}, {20, track("1", "1", "phone", 0), false}, {30, track("1", "1", "phone", 25), false}},
			open:  15,
		},
		{
			name:  "a first stall after a missed poll and a recovery without a position earns only its own interval",
			polls: []poll{{0, track("1", "1", "phone", 0), false}, {5, nil, false}, {10, unknown(), false}, {15, track("1", "1", "phone", 0), false}, {20, track("1", "1", "phone", 0), false}, {30, track("1", "1", "phone", 25), false}},
			open:  15,
		},
		{
			name:     "another viewer on the session claims nothing from the previous play",
			polls:    []poll{{0, track("1", "1", "phone", 0), false}, {10, track("1", "1", "phone", 0), false}, {20, track("2", "2", "phone", 10), false}},
			finished: []float64{25},
			open:     10,
		},
		{
			name:     "another player on the session claims nothing from the previous play",
			polls:    []poll{{0, track("1", "1", "phone", 0), false}, {10, track("1", "1", "phone", 0), false}, {20, track("2", "1", "laptop", 10), false}},
			finished: []float64{25},
			open:     10,
		},
		{
			name:     "the same listener shares the gap with the next item",
			polls:    []poll{{0, track("1", "1", "phone", 0), false}, {10, track("1", "1", "phone", 0), false}, {20, track("2", "1", "phone", 10), false}},
			finished: []float64{15},
			open:     10,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var stream *store.PlexStream
			var finished []float64
			for _, p := range tc.polls {
				next, done := advanceStream(stream, p.sample, base.Add(time.Duration(p.at*float64(time.Second))), 10*time.Second, p.afterFail)
				stream = next
				if done != nil {
					finished = append(finished, *done.Play.WatchedSeconds)
				}
			}
			require.Equal(t, tc.finished, finished)
			require.NotNil(t, stream)
			require.InDelta(t, tc.open, *stream.Play.WatchedSeconds, 0.001)
		})
	}
}

func TestPlexTitleIdentity(t *testing.T) {
	for _, tc := range []struct {
		name, item, series string
		want               store.Play
	}{
		{
			name: "movie guid list", item: `{"type":"movie","ratingKey":"1","guid":"plex://movie/a","Guid":[{"id":"tmdb://12"}]}`,
			want: store.Play{MediaType: new("movie"), PlexGUID: new("plex://movie/a"), TMDBID: new(int64(12))},
		},
		{
			name: "episode takes the series tvdb", item: `{"type":"episode","ratingKey":"2","guid":"plex://episode/a","parentIndex":0,"index":2,"Guid":[{"id":"tvdb://999"}]}`, series: `{"Guid":[{"id":"tvdb://44"}]}`,
			want: store.Play{MediaType: new("episode"), PlexGUID: new("plex://episode/a"), TVDBID: new(int64(44)), SeasonNumber: new(int64(0)), EpisodeNumber: new(int64(2))},
		},
		{
			name: "no guid keeps the rating key", item: `{"type":"movie","ratingKey":"4"}`,
			want: store.Play{MediaType: new("movie"), NativeItemID: new("4")},
		},
		{
			name: "legacy movie agent", item: `{"type":"movie","ratingKey":"5","guid":"com.plexapp.agents.themoviedb://12?lang=en"}`,
			want: store.Play{MediaType: new("movie"), PlexGUID: new("com.plexapp.agents.themoviedb://12?lang=en"), TMDBID: new(int64(12))},
		},
		{
			name: "legacy episode agent", item: `{"type":"episode","ratingKey":"5","guid":"com.plexapp.agents.thetvdb://44/0/2?lang=en"}`,
			want: store.Play{MediaType: new("episode"), PlexGUID: new("com.plexapp.agents.thetvdb://44/0/2?lang=en"), TVDBID: new(int64(44)), SeasonNumber: new(int64(0)), EpisodeNumber: new(int64(2))},
		},
		{
			name: "mbid", item: `{"type":"track","ratingKey":"5","guid":"mbid://recording?lang=en"}`,
			want: store.Play{MediaType: new("track"), PlexGUID: new("mbid://recording?lang=en"), MusicBrainzID: new("recording")},
		},
		{
			name: "legacy music agent uuid", item: `{"type":"track","ratingKey":"5","guid":"com.plexapp.agents.plexmusic://12345678-1234-1234-1234-123456789abc?lang=en"}`,
			want: store.Play{MediaType: new("track"), PlexGUID: new("com.plexapp.agents.plexmusic://12345678-1234-1234-1234-123456789abc?lang=en"), MusicBrainzID: new("12345678-1234-1234-1234-123456789abc")},
		},
		{
			name: "legacy music agent mbid path", item: `{"type":"track","ratingKey":"5","guid":"com.plexapp.agents.plexmusic://mbid/recording?lang=en"}`,
			want: store.Play{MediaType: new("track"), PlexGUID: new("com.plexapp.agents.plexmusic://mbid/recording?lang=en"), MusicBrainzID: new("recording")},
		},
		{
			name: "legacy music agent gracenote", item: `{"type":"track","ratingKey":"5","guid":"com.plexapp.agents.plexmusic://gracenote/track/7572499?lang=en"}`,
			want: store.Play{MediaType: new("track"), PlexGUID: new("com.plexapp.agents.plexmusic://gracenote/track/7572499?lang=en")},
		},
		{
			name: "imdb", item: `{"type":"movie","ratingKey":"5","guid":"imdb://tt123"}`,
			want: store.Play{MediaType: new("movie"), PlexGUID: new("imdb://tt123")},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var item, series plex.WatchItem
			require.NoError(t, json.Unmarshal([]byte(tc.item), &item))
			if tc.series != "" {
				require.NoError(t, json.Unmarshal([]byte(tc.series), &series))
			}
			require.Equal(t, tc.want, plexIdentity(item, series))
		})
	}
}

func TestPlexPollOutageRestartAndFence(t *testing.T) {
	for _, restart := range []bool{false, true} {
		t.Run(map[bool]string{false: "outage", true: "restart"}[restart], func(t *testing.T) {
			status := 200
			items := `[{"ratingKey":"1","sessionKey":"1","type":"track","librarySectionID":4,"librarySectionTitle":"Music","viewOffset":42000,"User":{"id":42,"title":"Shared viewer"},"Session":{"id":"s","location":"wan"},"Player":{"state":"playing","product":"Plexamp"}}]`
			var fence func()
			remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, "fake", r.Header.Get("X-Plex-Token"))
				assert.Equal(t, "application/json", r.Header.Get("Accept"))
				switch r.URL.Path {
				case "/identity":
					_, _ = w.Write([]byte(`{"MediaContainer":{"machineIdentifier":"server"}}`))
				case "/status/sessions":
					if fence != nil {
						fence()
					}
					w.WriteHeader(status)
					_, _ = w.Write([]byte(`{"MediaContainer":{"Metadata":` + items + `}}`))
				case "/status/sessions/history/all":
					_, _ = w.Write([]byte(`{"MediaContainer":{"size":0,"Metadata":[]}}`))
				case "/library/metadata/1":
					_, _ = w.Write([]byte(`{"MediaContainer":{"Metadata":[{"ratingKey":"1","type":"track","guid":"plex://track/1"}]}}`))
				default:
					t.Errorf("unexpected %s", r.URL)
					w.WriteHeader(404)
				}
			}))
			defer remote.Close()
			file := filepath.Join(t.TempDir(), "watch.db")
			db, err := storetest.Open(t.Context(), file)
			require.NoError(t, err)
			defer func() { require.NoError(t, db.Close()) }()
			c, err := db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Playback: true}, Kind: "plex", Name: "Plex", URL: remote.URL}, "fake")
			require.NoError(t, err)
			svc := New(db, zerolog.Nop(), nil)
			at := time.Now().UTC()
			svc.now = func() time.Time { return at }
			require.NoError(t, svc.Poll(t.Context(), c.ID))
			initial, err := db.PlexStreams(t.Context(), c.ID)
			require.NoError(t, err)
			require.Len(t, initial, 1)
			require.Equal(t, "42", initial[0].Viewer.NativeID)
			status = 503
			at = at.Add(10 * time.Second)
			require.Error(t, svc.Poll(t.Context(), c.ID))
			unchanged, err := db.PlexStreams(t.Context(), c.ID)
			require.NoError(t, err)
			require.Equal(t, initial, unchanged)
			if restart {
				require.NoError(t, db.Close())
				db, err = storetest.Open(t.Context(), file)
				require.NoError(t, err)
				svc = New(db, zerolog.Nop(), nil)
				svc.now = func() time.Time { return at }
			}
			status = 200
			items = `[]`
			at = at.Add(10 * time.Second)
			require.NoError(t, svc.Poll(t.Context(), c.ID))
			plays, err := db.Plays(t.Context(), 10, nil)
			require.NoError(t, err)
			require.Empty(t, plays)
			require.NoError(t, svc.Poll(t.Context(), c.ID))
			require.NoError(t, svc.Poll(t.Context(), c.ID))
			plays, err = db.Plays(t.Context(), 10, nil)
			require.NoError(t, err)
			require.Len(t, plays, 1)
			require.Equal(t, "Shared viewer", plays[0].ViewerName)
			require.Equal(t, new("4"), plays[0].LibraryID)
			require.Equal(t, new("Music"), plays[0].LibraryName)
			require.Equal(t, initial[0].LastSeenAt, plays[0].EndedAt)
			require.Equal(t, new(true), plays[0].Measured)
			require.InDelta(t, 42.0, *plays[0].StartPositionSeconds, 0.000001)
			fence = func() { _, err := db.UpdateConnection(t.Context(), c, new("rotated")); require.NoError(t, err) }
			require.ErrorIs(t, svc.Poll(t.Context(), c.ID), store.ErrConnectionChanged)
		})
	}
}

func TestPlexSessionFields(t *testing.T) {
	tests := []struct {
		name, fields               string
		method, location, clientIP *string
	}{
		{name: "music direct", fields: `"TranscodeSession":null,"Session":{"location":"lan"},"Player":{"product":"Plexamp"}`, method: new("direct_play"), location: new("local")},
		{name: "copy", fields: `"TranscodeSession":{"videoDecision":"copy","audioDecision":"copy"},"Session":{"location":"lan"},"Player":{"product":"Plexamp"}`, method: new("direct_stream"), location: new("local")},
		{name: "audio transcode", fields: `"TranscodeSession":{"videoDecision":"copy","audioDecision":"transcode"},"Session":{"location":"lan"},"Player":{"product":"Plexamp"}`, method: new("transcode"), location: new("local")},
		{name: "video transcode", fields: `"TranscodeSession":{"videoDecision":"transcode"},"Session":{"location":"lan"},"Player":{"product":"Plexamp"}`, method: new("transcode"), location: new("local")},
		{name: "no decisions", fields: `"TranscodeSession":{},"Session":{"location":"lan"},"Player":{"product":"Plexamp"}`, method: new("direct_play"), location: new("local")},
		{name: "local player", fields: `"Player":{"product":"Plexamp","local":true}`, method: new("direct_play"), location: new("local")},
		{name: "remote player", fields: `"Player":{"product":"Plexamp","local":false}`, method: new("direct_play"), location: new("remote")},
		{name: "unknown location", fields: `"Player":{"product":"Plexamp"}`, method: new("direct_play")},
		{name: "address alone", fields: `"Player":{"product":"Plexamp","address":"192.168.1.2"}`, method: new("direct_play"), clientIP: new("192.168.1.2")},
		{name: "session location wins", fields: `"Session":{"id":"s","location":"wan"},"Player":{"product":"Plexamp","local":true}`, method: new("direct_play"), location: new("remote")},
	}
	f := newRepairPlex(t)
	items := make([]string, len(tests))
	for i, tc := range tests {
		items[i] = fmt.Sprintf(`{"sessionKey":%q,"ratingKey":"1","type":"track","User":{"id":42,"title":"Shared"},%s}`, tc.name, tc.fields)
	}
	f.items = "[" + strings.Join(items, ",") + "]"
	f.poll(t)
	rows, err := f.db.PlexStreams(t.Context(), f.c.ID)
	require.NoError(t, err)
	require.Len(t, rows, len(tests))
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			i := slices.IndexFunc(rows, func(r store.PlexStream) bool { return r.SessionKey == tc.name })
			require.NotEqual(t, -1, i)
			got := rows[i]
			require.Equal(t, tc.method, got.Play.PlayMethod)
			require.Equal(t, tc.location, got.Play.StreamLocation)
			require.Equal(t, tc.clientIP, got.Play.ClientIP)
			require.Equal(t, new("Plexamp"), got.Play.Player)
			require.Equal(t, "42", got.Viewer.NativeID)
			require.Nil(t, got.Play.Platform)
			require.Nil(t, got.Play.DurationSeconds)
			require.Nil(t, got.LastPosition)
			require.Nil(t, got.Play.StartPositionSeconds)
			require.Nil(t, got.Play.WatchedSeconds)
			require.Nil(t, got.Play.PausedSeconds)
		})
	}
}
