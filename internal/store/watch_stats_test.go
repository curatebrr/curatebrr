// SPDX-License-Identifier: GPL-2.0-or-later

package store

import (
	"encoding/json/v2"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/groups"
)

type seedPlay struct {
	native, kind     string
	mediaType        any
	viewer           int64
	tmdb, tvdb       any
	title, series    any
	started, ended   string
	watched          any
	platform, method any
}

// statsStore holds plays checked by hand. The clock reads Friday 11 December 2026, 06:00 in Chicago.
func statsStore(t *testing.T, mediaServers ...string) *Store {
	t.Helper()
	s, err := openTestStore(t.Context(), filepath.Join(t.TempDir(), "stats.db"), WithClock(func() time.Time { return time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC) }))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, s.Close()) })
	if len(mediaServers) == 0 {
		mediaServers = []string{"silo", "plex"}
	}
	for _, kind := range mediaServers {
		recordServer(t, s, kind, kind+"-1")
	}
	_, err = s.db.ExecContext(t.Context(), `INSERT INTO watch_viewers(id,server_kind,server_id,native_id,name,first_seen_at,last_seen_at) VALUES
 (1,'silo','silo-1','mara','Mara','2026-01-01','2026-12-11'),(2,'plex','plex-1','soren','Soren','2026-01-01','2026-12-11'),
 (3,'silo','silo-1','lu','Lu','2026-01-01','2026-12-11'),(4,'silo','silo-1','theo','Theo','2026-01-01','2026-12-11'),
 (5,'silo','silo-1','guest','Guest','2026-01-01','2026-12-11'),(6,'silo','silo-1','nana','Nana','2026-01-01','2026-12-11')`)
	require.NoError(t, err)
	for _, p := range []seedPlay{
		// Three streams overlap at 03:10, and again at 03:20 when one ends as another starts.
		{"dune", "silo", "movie", 1, 693134, nil, "Dune: Part Two", nil, "2026-12-10T02:00:00.000000000Z", "2026-12-10T04:00:00.000000000Z", 7200.0, "tvOS", "direct_play"},
		{"dune-2", "plex", "movie", 2, 693134, nil, "Dune: Part Two", nil, "2026-12-10T03:00:00.000000000Z", "2026-12-10T03:30:00.000000000Z", 1800.0, "iOS", "transcode"},
		{"sev", "silo", "episode", 3, nil, 371980, "Attila", "Severance", "2026-12-10T03:10:00.000000000Z", "2026-12-10T03:20:00.000000000Z", 600.0, nil, nil},
		{"sev-2", "silo", "episode", 3, nil, 371980, "Cold Harbor", "Severance", "2026-12-10T03:20:00.000000000Z", "2026-12-10T03:25:00.000000000Z", 300.0, "tvOS", "direct_stream"},
		{"track", "plex", "track", 2, nil, nil, "Reckoner", "Radiohead", "2026-12-11T10:00:00.000000000Z", "2026-12-11T10:05:00.000000000Z", 50.0, "Web", "direct_play"},
		{"short", "silo", "episode", 1, nil, 371980, "Hello, Ms. Cobel", "Severance", "2026-12-11T09:00:00.000000000Z", "2026-12-11T09:01:00.000000000Z", 60.0, "tvOS", "direct_play"},
		{"mystery", "silo", nil, 3, nil, nil, "Mystery", nil, "2026-12-08T11:43:20.000000000Z", "2026-12-08T12:00:00.000000000Z", 1000.0, nil, nil},
		{"home-video", "plex", "other", 2, nil, nil, "Home video", nil, "2026-11-20T18:00:00.000000000Z", "2026-11-20T19:00:00.000000000Z", nil, nil, nil},
		{"heat", "silo", "movie", 1, 949, nil, "Heat", nil, "2026-09-01T11:00:00.000000000Z", "2026-09-01T12:00:00.000000000Z", 3600.0, "tvOS", "direct_play"},
		{"arrival", "silo", "movie", 4, 329865, nil, "Arrival", nil, "2026-10-05T10:00:00.000000000Z", "2026-10-05T12:00:00.000000000Z", 7200.0, "tvOS", "direct_play"},
		{"arrival-2", "silo", "movie", 4, 329865, nil, "Arrival", nil, "2026-10-06T10:00:00.000000000Z", "2026-10-06T12:00:00.000000000Z", 7200.0, "tvOS", "direct_play"},
		{"bluey", "silo", "episode", 5, nil, nil, "Keepy Uppy", "Bluey", "2026-10-07T11:53:00.000000000Z", "2026-10-07T12:00:00.000000000Z", 420.0, "iOS", "direct_play"},
		{"song", "silo", "track", 6, nil, nil, "Song", nil, "2026-10-08T11:56:40.000000000Z", "2026-10-08T12:00:00.000000000Z", 200.0, "iOS", "direct_play"},
	} {
		server := map[string]string{"silo": "silo-1", "plex": "plex-1"}[p.kind]
		_, err := s.db.ExecContext(t.Context(), `INSERT INTO watch_plays(server_kind,server_id,native_id,source,viewer_id,media_type,tmdb_id,tvdb_id,title,series_title,started_at,ended_at,watched_seconds,platform,play_method) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			p.kind, server, p.native, map[string]string{"silo": "silo", "plex": "recorder"}[p.kind], p.viewer, p.mediaType, p.tmdb, p.tvdb, p.title, p.series, p.started, p.ended, p.watched, p.platform, p.method)
		require.NoError(t, err)
	}
	require.NoError(t, s.syncPlayTimes(t.Context()))
	return s
}

// cells reads chart values with -1 for Unknown.
func cells(values []*float64) []float64 {
	result := make([]float64, len(values))
	for i, v := range values {
		result[i] = -1
		if v != nil {
			result[i] = *v
		}
	}
	return result
}

func chicago(t *testing.T) *time.Location {
	t.Helper()
	location, err := time.LoadLocation("America/Chicago")
	require.NoError(t, err)
	return location
}

func TestWatchStatsLastSevenDays(t *testing.T) {
	s := statsStore(t, "silo", "plex")
	stats, err := s.WatchStats(t.Context(), StatsQuery{Period: "7d", Show: "plays", SplitBy: "type", Location: chicago(t)})
	require.NoError(t, err)

	assert.Equal(t, "2026-12-05T06:00:00.000000000Z", *stats.From, "seven local days, today included")
	assert.Equal(t, 6, stats.Plays, "the short episode stays out; the short track counts")
	require.NotNil(t, stats.WatchedSeconds)
	assert.InDelta(t, 10950, *stats.WatchedSeconds, 0.001)
	assert.Equal(t, 3, stats.Viewers)
	assert.Equal(t, &StatsPeak{Streams: 3, DirectPlay: new(1), Transcode: new(1), At: "2026-12-10T03:20:00.000000000Z"}, stats.Peak, "the latest start that reached three; an end at a start does not overlap it")
	assert.Nil(t, stats.LastPlayAt)

	assert.Equal(t, "day", stats.GroupBy)
	assert.Equal(t, []StatsSeries{{Key: "episode", Total: new(2.0)}, {Key: "movie", Total: new(2.0)}, {Key: "track", Total: new(1.0)}, {Key: "unknown", Total: new(1.0)}}, stats.Chart.Series)
	starts := make([]string, 0, len(stats.Chart.Buckets))
	values := make([][]float64, 0, len(stats.Chart.Buckets))
	for _, b := range stats.Chart.Buckets {
		starts, values = append(starts, b.Start), append(values, cells(b.Values))
	}
	assert.Equal(t, []string{"2026-12-05", "2026-12-06", "2026-12-07", "2026-12-08", "2026-12-09", "2026-12-10", "2026-12-11"}, starts)
	assert.Equal(t, [][]float64{{0, 0, 0, 0}, {0, 0, 0, 0}, {0, 0, 0, 0}, {0, 0, 0, 1}, {2, 2, 0, 0}, {0, 0, 0, 0}, {0, 0, 1, 0}}, values, "plays sit on the local day they ended")

	hours := map[int]int{}
	for hour, c := range stats.Hours {
		if c.Plays > 0 {
			hours[hour] = c.Plays
		}
	}
	assert.Equal(t, map[int]int{20: 1, 21: 3, 4: 1, 5: 1}, hours, "local start hours")
	assert.Equal(t, 1, stats.Weekdays[1].Plays, "Tuesday")
	assert.Equal(t, 4, stats.Weekdays[2].Plays, "Wednesday")
	assert.InDelta(t, 9900, *stats.Weekdays[2].WatchedSeconds, 0.001)
	assert.Equal(t, 1, stats.Weekdays[4].Plays, "Friday")

	assert.Equal(t, []StatsShare{{new("tvOS"), 2}, {new("iOS"), 1}, {new("Web"), 1}, {nil, 2}}, stats.Platforms, "Unknown is its own bucket, last")
	assert.Equal(t, []StatsShare{{new("direct_play"), 2}, {new("direct_stream"), 1}, {new("transcode"), 1}, {nil, 2}}, stats.PlayMethods)

	viewers := make([]string, 0, len(stats.TopViewers))
	for _, v := range stats.TopViewers {
		viewers = append(viewers, v.Name)
	}
	assert.Equal(t, []string{"Mara", "Lu", "Soren"}, viewers, "by hours")
	assert.Equal(t, 3, stats.TopViewers[1].Plays)

	type title struct {
		name  string
		plays int
		tmdb  *int64
		tvdb  *int64
	}
	titles := make([]title, 0, len(stats.TopTitles))
	for _, tt := range stats.TopTitles {
		titles = append(titles, title{*tt.Name, tt.Plays, tt.TMDBID, tt.TVDBID})
	}
	assert.Equal(t, []title{{"Dune: Part Two", 2, new(int64(693134)), nil}, {"Severance", 2, nil, new(int64(371980))}, {"Mystery", 1, nil, nil}, {"Radiohead", 1, nil, nil}}, titles, "by plays, then hours")
	assert.Equal(t, 2, stats.TopTitles[0].People)
}

func TestWatchStatsAllTimeByViewer(t *testing.T) {
	s := statsStore(t, "silo", "plex")
	stats, err := s.WatchStats(t.Context(), StatsQuery{Period: "all", Show: "plays", SplitBy: "viewer", Location: chicago(t)})
	require.NoError(t, err)

	assert.Nil(t, stats.From)
	assert.Equal(t, 12, stats.Plays)
	assert.Equal(t, 1, stats.UnknownWatched)
	assert.InDelta(t, 10950+3600+14400+420+200, *stats.WatchedSeconds, 0.001, "known watched time only")
	assert.Equal(t, "month", stats.GroupBy)
	names := []string{}
	for _, series := range stats.Chart.Series {
		if series.Name == nil {
			names = append(names, series.Key)
		} else {
			names = append(names, *series.Name)
		}
	}
	assert.Equal(t, []string{"Soren", "Lu", "Mara", "Theo", "others"}, names, "top four viewers, then everyone else")
	buckets := map[string][]float64{}
	for _, b := range stats.Chart.Buckets {
		buckets[b.Start] = cells(b.Values)
	}
	assert.Equal(t, map[string][]float64{
		"2026-09-01": {0, 0, 1, 0, 0},
		"2026-10-01": {0, 0, 0, 2, 2},
		"2026-11-01": {1, 0, 0, 0, 0},
		"2026-12-01": {2, 3, 1, 0, 0},
	}, buckets, "months from the first play")
	assert.Equal(t, StatsBucket{Start: "2026-11-01", Values: stats.Chart.Buckets[2].Values, Plays: 1, UnknownWatched: 1}, stats.Chart.Buckets[2])

	titles := make([]string, 0, len(stats.TopTitles))
	for _, tt := range stats.TopTitles {
		titles = append(titles, *tt.Name)
	}
	assert.Equal(t, []string{"Arrival", "Dune: Part Two", "Severance", "Heat", "Mystery", "Bluey"}, titles)
	assert.Nil(t, stats.TopTitles[5].TVDBID, "an unmatched series has nothing to link")
}

func TestWatchStatsUnknownWatchedTime(t *testing.T) {
	s := statsStore(t)
	stats, err := s.WatchStats(t.Context(), StatsQuery{Period: "30d", MediaType: "other", Show: "hours", SplitBy: "none", Location: chicago(t)})
	require.NoError(t, err)
	assert.Equal(t, 1, stats.Plays)
	assert.Nil(t, stats.WatchedSeconds, "no play reported a time, so hours are Unknown, not zero")
	assert.Equal(t, 1, stats.UnknownWatched)
	assert.Nil(t, stats.TopViewers[0].WatchedSeconds, "Unknown, not zero")
	assert.Equal(t, 1, stats.TopViewers[0].UnknownWatched)
	assert.Nil(t, stats.TopTitles[0].WatchedSeconds)
	assert.Equal(t, StatsCount{Plays: 1, UnknownWatched: 1}, stats.Weekdays[4], "Friday, the home video's day")
	assert.Equal(t, StatsCount{Plays: 0, WatchedSeconds: new(0.0)}, stats.Weekdays[0], "a day with no plays is zero")
	assert.Equal(t, []StatsShare{{nil, 1}}, stats.Platforms)
}

func TestWatchStatsFollowPlayTimesAnOlderBinaryChanged(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rollback.db")
	clock := WithClock(func() time.Time { return time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC) })
	s, err := openTestStore(t.Context(), path, clock)
	require.NoError(t, err)
	c, err := s.CreateConnection(t.Context(), Connection{Uses: &groups.Uses{Playback: true}, Kind: "silo", Name: "Silo", URL: "http://silo.invalid"}, "key")
	require.NoError(t, err)
	require.NoError(t, s.BeginWatchSync(t.Context(), c, "silo-1"))
	play := Play{ServerKind: "silo", ServerID: "silo-1", NativeID: "heat", Source: "silo", MediaType: new("movie"), Title: new("Heat"),
		StartedAt: "2026-09-01T10:00:00.000000000Z", EndedAt: "2026-09-01T12:00:00.000000000Z", WatchedSeconds: new(7200.0)}
	require.NoError(t, s.SaveWatchPage(t.Context(), c, "silo-1", []ViewerPlay{{Viewer: Viewer{NativeID: "mara", Name: "Mara"}, Play: play}}, nil, true))
	// A binary from before the integer play times upserts the play with new times and leaves the integers.
	_, err = s.db.ExecContext(t.Context(), `UPDATE watch_plays SET started_at = '2026-12-10T10:00:00.000000000Z', ended_at = '2026-12-10T12:00:00.000000000Z' WHERE native_id = 'heat'`)
	require.NoError(t, err)
	require.NoError(t, s.Close())

	s, err = openTestStore(t.Context(), path, clock)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, s.Close()) })
	var started, ended int64
	require.NoError(t, s.db.QueryRowContext(t.Context(), `SELECT started_unix, ended_unix FROM watch_plays WHERE native_id = 'heat'`).Scan(&started, &ended))
	assert.Equal(t, time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC).Unix(), started)
	assert.Equal(t, time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC).Unix(), ended)
	stats, err := s.WatchStats(t.Context(), StatsQuery{Period: "7d", Show: "plays", SplitBy: "none", Location: time.UTC})
	require.NoError(t, err)
	assert.Equal(t, 1, stats.Plays, "the play moved into the last seven days")
}

func TestWatchStatsReadEveryPlayFromTheGroupsIndexInOrder(t *testing.T) {
	s := statsStore(t)
	for _, q := range []StatsQuery{{}, {MediaType: "movie"}, {ViewerID: 1}, {MediaType: "movie", ViewerID: 1}, {PersonID: 1, viewers: []int64{1, 2}}} {
		for _, since := range []*int64{nil, new(int64(1_765_000_000))} {
			where, args := q.where(since)
			rows, err := s.db.QueryContext(t.Context(), `EXPLAIN QUERY PLAN `+playsQuery(where), args...)
			require.NoError(t, err)
			var plan []string
			for rows.Next() {
				var id, parent, unused int
				var detail string
				require.NoError(t, rows.Scan(&id, &parent, &unused, &detail))
				plan = append(plan, detail)
			}
			require.NoError(t, rows.Err())
			require.NoError(t, rows.Close())
			require.NotContains(t, strings.Join(plan, "\n"), "TEMP B-TREE", "no temporary sort: %v", plan)
			assert.Contains(t, plan[0], "USING COVERING INDEX watch_plays_stats_groups", "%+v since %v", q, since)
		}
	}
}

func TestWatchStatsFiveViewersFoldTheFifth(t *testing.T) {
	s := statsStore(t, "silo", "plex")
	_, err := s.db.ExecContext(t.Context(), `DELETE FROM watch_plays WHERE viewer_id = 6`)
	require.NoError(t, err)
	stats, err := s.WatchStats(t.Context(), StatsQuery{Period: "all", Show: "plays", SplitBy: "viewer", Location: chicago(t)})
	require.NoError(t, err)
	keys := make([]string, 0, len(stats.Chart.Series))
	for _, series := range stats.Chart.Series {
		keys = append(keys, series.Key)
	}
	assert.Equal(t, []string{"viewer:2", "viewer:3", "viewer:1", "viewer:4", "others"}, keys, "top four viewers, then everyone else")
	assert.Equal(t, new(1.0), stats.Chart.Series[4].Total, "Guest alone is everyone else")
}

func TestWatchStatsHoursNoPlayReportedAreUnknown(t *testing.T) {
	s := statsStore(t)
	stats, err := s.WatchStats(t.Context(), StatsQuery{Period: "30d", Show: "hours", SplitBy: "type", Location: chicago(t)})
	require.NoError(t, err)
	series := map[string]*float64{}
	for _, s := range stats.Chart.Series {
		series[s.Key] = s.Total
	}
	assert.Nil(t, series["other"], "the home video reported no watched time")
	assert.InDelta(t, 9000, *series["movie"], 0.001)
	other := slices.IndexFunc(stats.Chart.Series, func(s StatsSeries) bool { return s.Key == "other" })
	day := slices.IndexFunc(stats.Chart.Buckets, func(b StatsBucket) bool { return b.Start == "2026-11-20" })
	bucket := stats.Chart.Buckets[day]
	assert.Nil(t, bucket.Values[other], "Unknown, not zero")
	assert.Equal(t, 1, bucket.Plays)
	assert.Equal(t, 1, bucket.UnknownWatched)
	for s, v := range bucket.Values {
		if s != other {
			assert.Equal(t, new(0.0), v, "a series with no plays that day is zero")
		}
	}

	plays, err := s.WatchStats(t.Context(), StatsQuery{Period: "30d", Show: "plays", SplitBy: "type", Location: chicago(t)})
	require.NoError(t, err)
	for _, s := range plays.Chart.Series {
		assert.NotNil(t, s.Total, "plays are never Unknown")
	}
}

func TestWatchStatsPeakCountsAZeroLengthPlay(t *testing.T) {
	at := func(unix int64) string { return time.Unix(unix, 0).UTC().Format(WatchTimeFormat) }
	for _, tc := range []struct {
		name         string
		starts, ends []int64
		streams      int
		at           int64
	}{
		{"instant", []int64{100}, []int64{100}, 1, 100},
		{"latest start", []int64{100, 200}, []int64{150, 200}, 1, 200},
		{"back to back", []int64{0, 10}, []int64{10, 20}, 1, 10},
		{"overlap", []int64{100, 150}, []int64{200, 300}, 2, 150},
		{"instant inside another", []int64{100, 150}, []int64{200, 150}, 2, 150},
	} {
		var events []streamEvent
		for i, start := range tc.starts {
			events = appendStream(events, start, tc.ends[i], nil)
		}
		assert.Equal(t, &StatsPeak{Streams: tc.streams, At: at(tc.at)}, peak(events), tc.name)
	}
}

func TestWatchStatsCountsUnknownOnlyWhenNoPlayReported(t *testing.T) {
	assert.Equal(t, StatsCount{Plays: 7, UnknownWatched: 7}, tally{Plays: 7, UnknownWatched: 7}.count(), "every play lacks a time")
	assert.Equal(t, StatsCount{Plays: 7, WatchedSeconds: new(3600.0), UnknownWatched: 6}, tally{Plays: 7, WatchedSeconds: 3600, UnknownWatched: 6}.count(), "one play reported")
	assert.Equal(t, StatsCount{WatchedSeconds: new(0.0)}, tally{}.count(), "no plays")

	s := statsStore(t)
	_, err := s.db.ExecContext(t.Context(), `UPDATE watch_plays SET watched_seconds = NULL WHERE native_id IN ('dune', 'dune-2', 'sev', 'sev-2')`)
	require.NoError(t, err)
	stats, err := s.WatchStats(t.Context(), StatsQuery{Period: "7d", Show: "hours", SplitBy: "none", Location: chicago(t)})
	require.NoError(t, err)
	assert.Equal(t, StatsCount{Plays: 4, UnknownWatched: 4}, stats.Weekdays[2], "Wednesday's plays all lack a time")
	data, err := json.Marshal(stats.Weekdays[2])
	require.NoError(t, err)
	assert.JSONEq(t, `{"plays":4,"watchedSeconds":null,"unknownWatched":4}`, string(data))
	require.NotNil(t, stats.Weekdays[1].WatchedSeconds, "Tuesday's play reported")
}

func TestWatchStatsFractionalWatchedTime(t *testing.T) {
	s := statsStore(t)
	_, err := s.db.ExecContext(t.Context(), `UPDATE watch_plays SET watched_seconds = 7200.75 WHERE native_id = 'dune'`)
	require.NoError(t, err)
	stats, err := s.WatchStats(t.Context(), StatsQuery{Period: "7d", Show: "hours", SplitBy: "none", Location: chicago(t)})
	require.NoError(t, err)
	var chart, hours, weekdays float64
	for _, bucket := range stats.Chart.Buckets {
		chart += *bucket.Values[0]
	}
	for _, hour := range stats.Hours {
		hours += *hour.WatchedSeconds
	}
	for _, day := range stats.Weekdays {
		weekdays += *day.WatchedSeconds
	}
	assert.InDelta(t, 10950.75, *stats.WatchedSeconds, 1e-9)
	assert.InDelta(t, *stats.WatchedSeconds, chart, 1e-9, "the chart keeps fractions of a second")
	assert.InDelta(t, *stats.WatchedSeconds, hours, 1e-9)
	assert.InDelta(t, *stats.WatchedSeconds, weekdays, 1e-9)
}

func TestWatchStatsEmptyRange(t *testing.T) {
	s := statsStore(t)
	stats, err := s.WatchStats(t.Context(), StatsQuery{Period: "7d", MediaType: "other", Show: "plays", SplitBy: "none", Location: chicago(t)})
	require.NoError(t, err)
	assert.Equal(t, 0, stats.Plays)
	assert.Nil(t, stats.Peak)
	assert.Equal(t, "2026-11-20T19:00:00.000000000Z", *stats.LastPlayAt, "the page suggests a period that reaches it")
	assert.Empty(t, stats.Chart.Buckets)
	assert.Empty(t, stats.TopTitles)
	none := StatsCount{WatchedSeconds: new(0.0)}
	for hour, count := range stats.Hours {
		assert.Equal(t, none, count, "hour %d", hour)
	}
	for day, count := range stats.Weekdays {
		assert.Equal(t, none, count, "weekday %d", day)
	}
}

func TestWatchStatsOptions(t *testing.T) {
	off := func(options []StatsOption) map[string]string {
		result := map[string]string{}
		for _, o := range options {
			result[o.Value] = o.Off
		}
		return result
	}
	for _, tc := range []struct {
		name         string
		servers      []string
		query        StatsQuery
		groups       map[string]string
		splits       map[string]string
		group, split string
	}{
		{"7 days: day only", []string{"silo", "plex"}, StatsQuery{Period: "7d", GroupBy: "week", SplitBy: "server"},
			map[string]string{"day": "", "week": "period", "month": "period"}, map[string]string{"none": "", "type": "", "server": "", "viewer": ""}, "day", "server"},
		{"30 days: day or week", []string{"silo", "plex"}, StatsQuery{Period: "30d", GroupBy: "week"},
			map[string]string{"day": "", "week": "", "month": "period"}, nil, "week", "none"},
		{"90 days: every bucket", []string{"silo", "plex"}, StatsQuery{Period: "90d"},
			map[string]string{"day": "", "week": "", "month": ""}, nil, "week", "none"},
		{"1 year: week or month", []string{"silo", "plex"}, StatsQuery{Period: "1y", GroupBy: "day"},
			map[string]string{"day": "period", "week": "", "month": ""}, nil, "month", "none"},
		{"all time: month only", []string{"silo", "plex"}, StatsQuery{Period: "all", GroupBy: "week"},
			map[string]string{"day": "period", "week": "period", "month": ""}, nil, "month", "none"},
		{"a media type filter turns off its split", []string{"silo", "plex"}, StatsQuery{Period: "30d", MediaType: "episode", SplitBy: "type"},
			nil, map[string]string{"none": "", "type": "filtered", "server": "", "viewer": ""}, "day", "none"},
		{"a viewer filter turns off its split", []string{"silo", "plex"}, StatsQuery{Period: "30d", ViewerID: 1, SplitBy: "viewer"},
			nil, map[string]string{"none": "", "type": "", "server": "", "viewer": "filtered"}, "day", "none"},
		{"one media server turns off the server split", []string{"silo"}, StatsQuery{Period: "30d", SplitBy: "server"},
			nil, map[string]string{"none": "", "type": "", "server": "one-server", "viewer": ""}, "day", "none"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := statsStore(t, tc.servers...)
			tc.query.Show, tc.query.Location = "plays", chicago(t)
			if tc.query.SplitBy == "" {
				tc.query.SplitBy = "none"
			}
			stats, err := s.WatchStats(t.Context(), tc.query)
			require.NoError(t, err)
			if tc.groups != nil {
				assert.Equal(t, tc.groups, off(stats.GroupOptions))
			}
			if tc.splits != nil {
				assert.Equal(t, tc.splits, off(stats.SplitOptions))
			}
			assert.Equal(t, tc.group, stats.GroupBy, "an unavailable bucket falls back to the period's default")
			assert.Equal(t, tc.split, stats.SplitBy, "an unavailable split falls back to none")
		})
	}
}

func TestWatchStatsCountPlaysAnOlderBinaryWrote(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rollback.db")
	clock := WithClock(func() time.Time { return time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC) })
	s, err := openTestStore(t.Context(), path, clock)
	require.NoError(t, err)
	recordServer(t, s, "silo", "silo-1")
	_, err = s.db.ExecContext(t.Context(), `INSERT INTO watch_viewers(id,server_kind,server_id,native_id,name,first_seen_at,last_seen_at) VALUES(1,'silo','silo-1','mara','Mara','2026-12-01','2026-12-05')`)
	require.NoError(t, err)
	// A binary from before the integer play times writes the play row without them.
	insertFilterPlay(t, s, filterPlay{"heat", "silo", "movie", 1, 949, nil, "Heat", nil, "2026-12-05T18:41:00.000000000Z", 3700.0})
	require.NoError(t, s.Close())

	s, err = openTestStore(t.Context(), path, clock)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, s.Close()) })
	for _, period := range []string{"7d", "all"} {
		stats, err := s.WatchStats(t.Context(), StatsQuery{Period: period, Show: "plays", SplitBy: "none", Location: time.UTC})
		require.NoError(t, err)
		assert.Equal(t, 1, stats.Plays, period)
		require.Len(t, stats.Chart.Series, 1, period)
		assert.InDelta(t, 1, *stats.Chart.Series[0].Total, 0, period)
		require.NotNil(t, stats.Peak, period)
		assert.Equal(t, "2026-12-05T18:41:00.000000000Z", stats.Peak.At, period)
	}
}

func recordServer(t testing.TB, s *Store, kind, id string) {
	t.Helper()
	c, err := s.CreateConnection(t.Context(), Connection{Uses: &groups.Uses{Playback: true}, Kind: kind, Name: kind, URL: "http://" + kind + ".test"}, "token")
	require.NoError(t, err)
	require.NoError(t, s.BeginWatchSync(t.Context(), c, id))
}
