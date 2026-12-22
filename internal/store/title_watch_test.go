// SPDX-License-Identifier: GPL-2.0-or-later

package store

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type seededPlay struct {
	viewer           int
	server           string
	media            string
	tmdb, tvdb       any
	season, episode  any
	artist, track    any
	item, name       any
	ended            string
	completed        any
	position, length any
	watched          any
	source           string
}

func seedTitlePlays(t testing.TB, s *Store, plays []seededPlay) {
	t.Helper()
	ctx := context.Background()
	tx, err := s.db.BeginTx(ctx, nil)
	require.NoError(t, err)
	_, err = tx.ExecContext(ctx, `INSERT INTO watch_viewers(id,server_kind,server_id,native_id,name,first_seen_at,last_seen_at) VALUES
 (1,'silo','silo-install','mara','Mara','2026-01-01','2026-12-01'),(2,'plex','plex-machine','theo','Theo','2026-01-01','2026-12-01'),(3,'plex','plex-machine','lu','Lu','2026-01-01','2026-12-01')`)
	require.NoError(t, err)
	insert, err := tx.PrepareContext(ctx, `INSERT INTO watch_plays(server_kind,server_id,native_id,source,viewer_id,media_type,tmdb_id,tvdb_id,season_number,episode_number,musicbrainz_id,native_item_id,series_title,title,started_at,ended_at,completed,end_position_seconds,duration_seconds,watched_seconds)
 VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`)
	require.NoError(t, err)
	for i, p := range plays {
		source := p.source
		if source == "" {
			source = map[string]string{"silo": "silo", "plex": "recorder"}[p.server]
		}
		name := p.name
		if name == nil {
			name = p.track
		}
		_, err := insert.ExecContext(ctx, p.server, map[string]string{"silo": "silo-install", "plex": "plex-machine"}[p.server], fmt.Sprint("play-", i), source, p.viewer, p.media, p.tmdb, p.tvdb, p.season, p.episode, p.track, p.item, p.artist, name, p.ended, p.ended, p.completed, p.position, p.length, p.watched)
		require.NoError(t, err)
	}
	require.NoError(t, insert.Close())
	require.NoError(t, tx.Commit())
}

func TestTitleWatchCountsPlaysPerViewerAndUnit(t *testing.T) {
	s, err := openTestStore(t.Context(), filepath.Join(t.TempDir(), "watch.db"))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, s.Close()) })
	recordServer(t, s, "silo", "silo-install")
	recordServer(t, s, "plex", "plex-machine")
	seedTitlePlays(t, s, []seededPlay{
		{viewer: 1, server: "silo", media: "movie", tmdb: 693134, ended: "2026-12-03T22:12:00Z", completed: true},
		{viewer: 2, server: "plex", media: "movie", tmdb: 693134, ended: "2026-12-10T17:30:00Z", completed: false, position: 3760.0, length: 9960.0},
		{viewer: 3, server: "plex", media: "movie", tmdb: 693134, ended: "2024-03-14T23:52:00Z", source: "tautulli"},
		{viewer: 1, server: "silo", media: "movie", tmdb: 1, ended: "2026-12-04T00:00:00Z", completed: true},
		{viewer: 1, server: "silo", media: "episode", tvdb: 371980, season: 1, episode: 1, ended: "2026-11-01T20:00:00Z", completed: true},
		{viewer: 1, server: "silo", media: "episode", tvdb: 371980, season: 1, episode: 1, ended: "2026-11-02T20:00:00Z", completed: true},
		{viewer: 1, server: "silo", media: "episode", tvdb: 371980, season: 1, episode: 2, ended: "2026-11-03T20:00:00Z", completed: true},
		{viewer: 1, server: "silo", media: "episode", tvdb: 371980, season: 2, episode: 7, ended: "2026-12-10T21:00:00Z", completed: false, position: 1800.0, length: 3000.0},
		{viewer: 2, server: "plex", media: "episode", tvdb: 371980, season: 1, episode: 4, ended: "2026-10-12T20:00:00Z"},
		{viewer: 1, server: "silo", media: "episode", tvdb: 371980, season: 0, episode: 1, ended: "2026-10-01T20:00:00Z", completed: true},
		{viewer: 1, server: "silo", media: "episode", tvdb: 81189, season: 1, episode: 1, ended: "2026-11-05T20:00:00Z", completed: true},
		{viewer: 1, server: "silo", media: "episode", tvdb: 81189, season: 1, episode: 2, ended: "2026-11-06T20:00:00Z"},
		{viewer: 2, server: "plex", media: "episode", tvdb: 81189, season: 1, episode: 1, ended: "2026-11-05T20:00:00Z", completed: true},
		{viewer: 2, server: "plex", media: "episode", tvdb: 81189, season: 1, episode: 1, ended: "2026-11-06T20:00:00Z"},
		{viewer: 2, server: "plex", media: "track", artist: "Radiohead", track: "reckoner", ended: "2026-12-10T20:51:00Z"},
		{viewer: 2, server: "plex", media: "track", artist: "radiohead", track: "reckoner", ended: "2026-12-09T20:51:00Z"},
		{viewer: 2, server: "plex", media: "track", artist: "Radiohead", track: "weird-fishes", ended: "2026-12-08T20:51:00Z"},
		{viewer: 3, server: "plex", media: "track", artist: "Radiohead", track: "daydreaming", ended: "2026-11-19T20:51:00Z"},
		{viewer: 3, server: "plex", media: "track", artist: "Radiohead Tribute", track: "creep", ended: "2026-11-20T20:51:00Z"},
		{viewer: 2, server: "plex", media: "track", artist: "Portishead", item: "42", name: "Roads", ended: "2026-11-21T20:00:00Z"},
		{viewer: 1, server: "silo", media: "track", artist: "Portishead", item: "42", name: "Glory Box", ended: "2026-11-22T20:00:00Z"},
		{viewer: 3, server: "plex", media: "track", artist: "Burial", ended: "2026-11-23T20:00:00Z"},
		{viewer: 3, server: "plex", media: "track", artist: "Burial", track: "archangel", ended: "2026-11-24T20:00:00Z"},
		{viewer: 2, server: "plex", media: "track", artist: "Burial", ended: "2026-11-25T20:00:00Z"},
	})
	type viewer struct {
		name      string
		plays     int
		completed *bool
		units     *int
	}
	for _, test := range []struct {
		name    string
		title   WatchTitle
		plays   int
		last    string
		viewers []viewer
		units   int
	}{
		{"movie progress per viewer with unknown completion kept nil", WatchTitle{Kind: WatchMovie, ID: 693134}, 3, "2026-12-10T17:30:00Z",
			[]viewer{{"Theo", 1, new(false), nil}, {"Mara", 1, new(true), nil}, {"Lu", 1, nil, nil}}, 3},
		{"series counts distinct completed regular episodes, not specials, and unknown completion", WatchTitle{Kind: WatchSeries, ID: 371980}, 6, "2026-12-10T21:00:00Z",
			[]viewer{{"Mara", 5, new(true), new(2)}, {"Theo", 1, nil, nil}}, 5},
		{"an uncounted episode with no Watched flag leaves the count unknown", WatchTitle{Kind: WatchSeries, ID: 81189}, 4, "2026-11-06T20:00:00Z",
			[]viewer{{"Theo", 2, new(true), new(1)}, {"Mara", 2, new(true), nil}}, 3},
		{"artist counts distinct tracks by artist name", WatchTitle{Kind: WatchArtist, Artist: "RADIOHEAD"}, 4, "2026-12-10T20:51:00Z",
			[]viewer{{"Theo", 3, nil, new(2)}, {"Lu", 1, nil, new(1)}}, 3},
		{"a native item id stays per server", WatchTitle{Kind: WatchArtist, Artist: "Portishead"}, 2, "2026-11-22T20:00:00Z",
			[]viewer{{"Mara", 1, nil, new(1)}, {"Theo", 1, nil, new(1)}}, 2},
		{"a track play without identity leaves the track count unknown, never 0", WatchTitle{Kind: WatchArtist, Artist: "Burial"}, 3, "2026-11-25T20:00:00Z",
			[]viewer{{"Theo", 1, nil, nil}, {"Lu", 2, nil, nil}}, 2},
		{"no plays yet", WatchTitle{Kind: WatchMovie, ID: 404}, 0, "", []viewer{}, 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			got, err := s.TitleWatch(t.Context(), test.title)
			require.NoError(t, err)
			require.Equal(t, test.plays, got.Plays)
			if test.last == "" {
				require.Nil(t, got.LastPlayedAt)
			} else {
				require.Equal(t, test.last, *got.LastPlayedAt)
			}
			viewers := make([]viewer, 0, len(got.Viewers))
			for _, v := range got.Viewers {
				viewers = append(viewers, viewer{v.Name, v.Plays, v.Completed, v.Units})
			}
			require.Equal(t, test.viewers, viewers)
			require.Len(t, got.Units, test.units)
		})
	}

	series, err := s.TitleWatch(t.Context(), WatchTitle{Kind: WatchSeries, ID: 371980})
	require.NoError(t, err)
	latest := series.Viewers[0].Latest
	require.Equal(t, []any{int64(2), int64(7), 1800.0, 3000.0}, []any{*latest.SeasonNumber, *latest.EpisodeNumber, *latest.PositionSeconds, *latest.DurationSeconds})
	repeat := series.Units[slices.IndexFunc(series.Units, func(p TitlePlay) bool { return *p.EpisodeNumber == 1 })]
	require.Equal(t, 2, repeat.Plays, "a rewatched episode is one row with two plays")

	movie, err := s.TitleWatch(t.Context(), WatchTitle{Kind: WatchMovie, ID: 693134})
	require.NoError(t, err)
	require.Equal(t, "tautulli", movie.Units[2].Source)
}

func TestTitleWatchCountsAPersonOnceAndLeavesOutShortPlays(t *testing.T) {
	s, err := openTestStore(t.Context(), filepath.Join(t.TempDir(), "watch.db"))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, s.Close()) })
	recordServer(t, s, "silo", "silo-install")
	recordServer(t, s, "plex", "plex-machine")
	seedTitlePlays(t, s, []seededPlay{
		{viewer: 1, server: "silo", media: "movie", tmdb: 603, ended: "2026-12-03T22:00:00Z", completed: true, watched: 8160.0},
		{viewer: 2, server: "plex", media: "movie", tmdb: 603, ended: "2026-12-10T21:00:00Z", completed: false, position: 3600.0, length: 8160.0, watched: 3600.0},
		{viewer: 3, server: "plex", media: "movie", tmdb: 603, ended: "2026-12-01T20:00:00Z", completed: true, watched: 8160.0},
		{viewer: 3, server: "plex", media: "movie", tmdb: 603, ended: "2026-12-11T20:00:00Z", completed: false, watched: 60.0},
		{viewer: 1, server: "silo", media: "episode", tvdb: 81189, season: 1, episode: 1, ended: "2026-11-05T20:00:00Z", completed: true, watched: 2800.0},
		{viewer: 2, server: "plex", media: "episode", tvdb: 81189, season: 1, episode: 1, ended: "2026-11-06T20:00:00Z", completed: true, watched: 2800.0},
		{viewer: 2, server: "plex", media: "episode", tvdb: 81189, season: 1, episode: 2, ended: "2026-11-07T20:00:00Z", completed: true, watched: 2800.0},
		{viewer: 1, server: "silo", media: "episode", tvdb: 81189, season: 1, episode: 3, ended: "2026-11-08T20:00:00Z", completed: true, watched: 60.0},
		{viewer: 3, server: "plex", media: "episode", tvdb: 81189, season: 1, episode: 1, ended: "2026-11-09T20:00:00Z", completed: false, watched: 60.0},
	})
	_, err = s.db.ExecContext(t.Context(), `INSERT INTO watch_people(id,name,created_at) VALUES(1,'Mara Okafor','2026-12-01')`)
	require.NoError(t, err)
	_, err = s.db.ExecContext(t.Context(), `UPDATE watch_viewers SET person_id=1 WHERE id IN (1,2)`)
	require.NoError(t, err)
	type viewer struct {
		name      string
		plays     int
		completed *bool
		units     *int
	}
	for _, test := range []struct {
		name    string
		title   WatchTitle
		plays   int
		short   int
		last    string
		viewers []viewer
		rows    []string
	}{
		{"a movie lists the person once with both plays, and the short play stays out", WatchTitle{Kind: WatchMovie, ID: 603}, 3, 1, "2026-12-10T21:00:00Z",
			[]viewer{{"Mara Okafor", 2, new(true), nil}, {"Lu", 1, new(true), nil}}, []string{"Theo", "Mara", "Lu"}},
		{"a series combines the person's episodes across servers, and short plays neither count nor complete", WatchTitle{Kind: WatchSeries, ID: 81189}, 3, 2, "2026-11-07T20:00:00Z",
			[]viewer{{"Mara Okafor", 3, new(true), new(2)}}, []string{"Theo", "Theo"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			got, err := s.TitleWatch(t.Context(), test.title)
			require.NoError(t, err)
			assert.Equal(t, test.plays, got.Plays)
			assert.Equal(t, test.short, got.ShortPlays)
			assert.Equal(t, test.last, *got.LastPlayedAt)
			viewers := make([]viewer, 0, len(got.Viewers))
			for _, v := range got.Viewers {
				viewers = append(viewers, viewer{v.Name, v.Plays, v.Completed, v.Units})
			}
			assert.Equal(t, test.viewers, viewers)
			rows := make([]string, 0, len(got.Units))
			for _, play := range got.Units {
				rows = append(rows, play.ViewerName)
			}
			assert.Equal(t, test.rows, rows)
			assert.Equal(t, test.rows[0], got.Viewers[0].Latest.ViewerName)
		})
	}

	movie, err := s.TitleWatch(t.Context(), WatchTitle{Kind: WatchMovie, ID: 603})
	require.NoError(t, err)
	require.Equal(t, []string{"person:1", "viewer:3"}, []string{movie.Viewers[0].Key, movie.Viewers[1].Key})
	require.Equal(t, []TitleServer{{Kind: "plex", Name: new("plex")}, {Kind: "silo", Name: new("silo")}}, movie.Viewers[0].Servers, "a person lists each media server, newest play first")
	require.Equal(t, []TitleServer{{Kind: "plex", Name: new("plex")}}, movie.Viewers[1].Servers)
}

// CURATEBRR_TITLE_WATCH_PERF=1 runs the plan's perf box: per-title read p95
// over 100,000 stored plays must stay at or under 100 ms.
func TestTitleWatchPerf(t *testing.T) {
	if os.Getenv("CURATEBRR_TITLE_WATCH_PERF") == "" {
		t.Skip("set CURATEBRR_TITLE_WATCH_PERF=1 to run the perf box")
	}
	s, err := openTestStore(t.Context(), filepath.Join(t.TempDir(), "watch.db"))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, s.Close()) })
	plays := make([]seededPlay, 0, 100_000)
	start := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	for i := range 100_000 {
		ended := start.Add(time.Duration(i) * time.Minute).Format(WatchTimeFormat)
		switch i % 4 {
		case 0:
			plays = append(plays, seededPlay{viewer: 1 + i%3, server: "silo", media: "movie", tmdb: 1 + i%2000, ended: ended, completed: i%3 == 0})
		case 1:
			plays = append(plays, seededPlay{viewer: 1 + i%3, server: "silo", media: "episode", tvdb: 1 + i%200, season: 1 + i%5, episode: 1 + i%20, ended: ended, completed: true})
		default:
			plays = append(plays, seededPlay{viewer: 1 + i%3, server: "plex", media: "track", artist: fmt.Sprint("Artist ", i%500), track: fmt.Sprint("track-", i%5000), ended: ended})
		}
	}
	recordServer(t, s, "silo", "silo-install")
	recordServer(t, s, "plex", "plex-machine")
	seedTitlePlays(t, s, plays)
	for _, title := range []WatchTitle{{Kind: WatchMovie, ID: 1}, {Kind: WatchSeries, ID: 2}, {Kind: WatchArtist, Artist: "Artist 2"}} {
		durations := make([]time.Duration, 0, 200)
		for range 200 {
			began := time.Now()
			got, err := s.TitleWatch(t.Context(), title)
			durations = append(durations, time.Since(began))
			require.NoError(t, err)
			require.NotZero(t, got.Plays)
		}
		slices.Sort(durations)
		p95 := durations[len(durations)*95/100]
		t.Logf("%s p95 %s (p50 %s, max %s)", title.Kind, p95, durations[len(durations)/2], durations[len(durations)-1])
		require.LessOrEqual(t, p95, 100*time.Millisecond, "%s p95", title.Kind)
	}
}
