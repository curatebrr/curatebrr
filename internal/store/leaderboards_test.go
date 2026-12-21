// SPDX-License-Identifier: GPL-2.0-or-later

package store

import (
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestWatchStatsLeaderboards(t *testing.T) {
	s := statsStore(t)
	ctx := t.Context()
	person, err := s.JoinViewers(ctx, "One person", []int64{1, 2})
	require.NoError(t, err)
	_, err = s.db.ExecContext(ctx, `DELETE FROM watch_plays`)
	require.NoError(t, err)
	for _, kind := range []string{"movie", "episode", "track"} {
		for i, row := range []struct {
			name     string
			viewers  []int
			duration *float64
		}{
			{"Repeat", []int{1, 2, 1, 2}, new(180.0)},
			{"Shared", []int{1, 2, 3}, new(200.0)},
			{"Long", []int{3, 3}, new(3600.0)},
			{"Fourth", []int{4}, new(300.0)},
			{"Fifth", []int{4}, new(240.0)},
			{"Untimed", []int{4}, nil},
		} {
			for j, v := range row.viewers {
				server := "silo"
				source := "silo"
				if v == 2 {
					server, source = "plex", "recorder"
				}
				title := row.name
				if kind != "movie" {
					title = fmt.Sprintf("Part %d", j)
				}
				_, err = s.db.ExecContext(ctx, `INSERT INTO watch_plays(server_kind,server_id,native_id,source,viewer_id,media_type,title,series_title,library_name,started_at,ended_at,watched_seconds)
     VALUES(?,?,?,?,?,?,?,?,?,'2026-12-10T10:00:00.000000000Z','2026-12-10T11:00:00.000000000Z',?)`,
					server, server+"-1", fmt.Sprintf("%s-%d-%d", kind, i, j), source, v, kind, title, row.name, row.name, row.duration)
				require.NoError(t, err)
			}
		}
	}
	require.NoError(t, s.syncPlayTimes(ctx))
	read := func(q StatsQuery) StatsLeaderboards {
		q.Location = time.UTC
		stats, err := s.WatchStats(ctx, q)
		require.NoError(t, err)
		return stats.Leaderboards
	}
	for _, tc := range []struct {
		show   string
		played []string
	}{
		{"plays", []string{"Repeat", "Shared", "Long", "Fourth", "Fifth"}},
		{"hours", []string{"Long", "Repeat", "Shared", "Fourth", "Fifth"}},
	} {
		t.Run(tc.show, func(t *testing.T) {
			boards := read(StatsQuery{Period: "7d", Show: tc.show})
			for _, kind := range []string{"movie", "episode", "track"} {
				var names []string
				for _, row := range boards.Played[kind] {
					names = append(names, *row.Name)
				}
				assert.Equal(t, tc.played, names, kind)
				popular := boards.Popular[kind]
				require.Len(t, popular, 5)
				assert.Equal(t, "Shared", *popular[0].Name, kind)
				assert.Equal(t, 2, popular[0].People, kind)
				assert.Equal(t, 1, popular[1].People, kind)
				assert.Equal(t, 4, popular[1].Plays, kind)
			}
			require.Len(t, boards.Libraries, 5)
			assert.Equal(t, "Long", *boards.Libraries[0].Name)
			assert.Equal(t, 6, boards.Libraries[0].Plays)
			var servers []string
			for _, l := range boards.Libraries {
				if *l.Name == "Repeat" {
					servers = append(servers, l.ServerKind)
				}
			}
			assert.ElementsMatch(t, []string{"silo", "plex"}, servers)
		})
	}
	for _, tc := range []struct {
		query StatsQuery
		plays int
	}{
		{StatsQuery{Period: "7d", MediaType: "track", PersonID: person.ID}, 4},
		{StatsQuery{Period: "7d", MediaType: "track", ViewerID: 1}, 2},
	} {
		boards := read(tc.query)
		require.Len(t, boards.Played, 1)
		require.Len(t, boards.Popular, 1)
		require.Len(t, boards.Played["track"], 2)
		assert.Equal(t, tc.plays, boards.Played["track"][0].Plays)
		assert.Equal(t, 1, boards.Popular["track"][0].People)
	}
}

func TestWatchStatsLibraryAndPeriod(t *testing.T) {
	s := statsStore(t)
	_, err := s.db.ExecContext(t.Context(), `UPDATE watch_plays SET library_name = CASE WHEN native_id LIKE 'dune%' THEN 'Films' WHEN native_id LIKE 'sev%' OR native_id='short' THEN 'TV' END`)
	require.NoError(t, err)
	for _, tc := range []struct {
		show  string
		first string
		plays int
	}{
		{"plays", "TV", 2},
		{"hours", "Films", 1},
	} {
		stats, err := s.WatchStats(t.Context(), StatsQuery{Period: "7d", Show: tc.show, Location: time.UTC})
		require.NoError(t, err)
		libraries := stats.Leaderboards.Libraries
		require.Len(t, libraries, 5)
		assert.Equal(t, tc.first, *libraries[0].Name)
		assert.Equal(t, tc.plays, libraries[0].Plays)
		assert.Nil(t, libraries[4].Name)
		assert.Equal(t, 1, libraries[4].Plays)
		require.Len(t, stats.Leaderboards.Played["movie"], 1)
		assert.Equal(t, new(int64(693134)), stats.Leaderboards.Played["movie"][0].TMDBID)
		assert.Equal(t, new(int64(371980)), stats.Leaderboards.Popular["episode"][0].TVDBID)
	}
}

func TestWatchStatsIndependentPeaks(t *testing.T) {
	s := statsStore(t)
	_, err := s.db.ExecContext(t.Context(), `UPDATE watch_plays SET play_method=CASE
 WHEN native_id IN ('dune','dune-2') THEN 'direct_play'
 WHEN native_id IN ('arrival','arrival-2','heat') THEN 'transcode'
 ELSE play_method END,
 started_unix=CASE WHEN native_id IN ('arrival','arrival-2','heat') THEN 100 ELSE started_unix END,
 ended_unix=CASE WHEN native_id IN ('arrival','arrival-2','heat') THEN 200 ELSE ended_unix END`)
	require.NoError(t, err)
	for _, tc := range []struct {
		period, kind      string
		peak              int
		direct, transcode *int
	}{
		{"all", "", 3, new(2), new(3)},
		{"7d", "", 3, new(2), new(0)},
		{"7d", "episode", 1, new(0), new(0)},
		{"all", "other", 1, nil, nil},
	} {
		stats, err := s.WatchStats(t.Context(), StatsQuery{Period: tc.period, MediaType: tc.kind, Location: time.UTC})
		require.NoError(t, err)
		require.NotNil(t, stats.Peak)
		assert.Equal(t, tc.peak, stats.Peak.Streams)
		assert.Equal(t, tc.direct, stats.Peak.DirectPlay)
		assert.Equal(t, tc.transcode, stats.Peak.Transcode)
	}
}

func TestWatchStatsMissingSeries(t *testing.T) {
	s := statsStore(t)
	_, err := s.db.ExecContext(t.Context(), `UPDATE watch_plays SET series_title=NULL,tvdb_id=NULL WHERE media_type='episode'`)
	require.NoError(t, err)
	stats, err := s.WatchStats(t.Context(), StatsQuery{Period: "7d", MediaType: "episode", Location: time.UTC})
	require.NoError(t, err)
	require.Len(t, stats.TopTitles, 2)
	assert.Equal(t, "Attila", *stats.TopTitles[0].Name)
	shows := stats.Leaderboards.Popular["episode"]
	require.Len(t, shows, 1)
	assert.Nil(t, shows[0].Name)
	assert.Equal(t, 2, shows[0].Plays)
	assert.Equal(t, 1, shows[0].People)
}

func TestWatchStatsLibraryIdentity(t *testing.T) {
	s := statsStore(t)
	for _, tc := range []struct {
		name, id, label string
		plays           []int
	}{
		{"renamed", "42", "Shows", []int{2}},
		{"same name", "43", "TV", []int{1, 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := s.db.ExecContext(t.Context(), `UPDATE watch_plays SET
 library_id = CASE WHEN native_id='sev' THEN '42' ELSE ? END,
 library_name = CASE WHEN native_id='sev' THEN 'TV' ELSE ? END,
 platform = NULL, play_method = NULL WHERE native_id IN ('sev','sev-2')`, tc.id, tc.label)
			require.NoError(t, err)
			stats, err := s.WatchStats(t.Context(), StatsQuery{Period: "7d", MediaType: "episode", Location: time.UTC})
			require.NoError(t, err)
			rows := stats.Leaderboards.Libraries
			require.Len(t, rows, len(tc.plays))
			assert.Equal(t, new("42"), rows[0].LibraryID)
			assert.Equal(t, &tc.id, rows[len(rows)-1].LibraryID)
			for i, plays := range tc.plays {
				assert.Equal(t, &tc.label, rows[i].Name)
				assert.Equal(t, plays, rows[i].Plays)
			}
		})
	}
}

func TestWatchStatsLatestReportedName(t *testing.T) {
	s := statsStore(t)
	_, err := s.db.ExecContext(t.Context(), `UPDATE watch_plays SET series_title=NULL WHERE native_id='sev-2';
 UPDATE watch_plays SET title=NULL WHERE native_id='dune';
 UPDATE watch_plays SET media_type='track', series_title='RADIOHEAD' WHERE native_id='mystery'`)
	require.NoError(t, err)
	stats, err := s.WatchStats(t.Context(), StatsQuery{Period: "7d", Location: time.UTC})
	require.NoError(t, err)
	for _, board := range []map[string][]StatsTitle{stats.Leaderboards.Played, stats.Leaderboards.Popular} {
		for kind, name := range map[string]string{"episode": "Severance", "movie": "Dune: Part Two", "track": "Radiohead"} {
			require.Len(t, board[kind], 1)
			assert.Equal(t, &name, board[kind][0].Name, kind)
			assert.Equal(t, 2, board[kind][0].Plays)
		}
	}
}
