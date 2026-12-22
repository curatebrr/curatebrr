// SPDX-License-Identifier: GPL-2.0-or-later

package store

import (
	"fmt"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/groups"
)

type filterPlay struct {
	native, kind, mediaType string
	viewer                  int64
	tmdb, tvdb              any
	title, series           any
	ended                   string
	watched                 any
}

func filterStore(t *testing.T, plays ...filterPlay) *Store {
	t.Helper()
	s, err := openTestStore(t.Context(), filepath.Join(t.TempDir(), "plays.db"))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, s.Close()) })
	recordServer(t, s, "silo", "silo-1")
	recordServer(t, s, "plex", "plex-1")
	_, err = s.db.ExecContext(t.Context(), `INSERT INTO watch_viewers(id,server_kind,server_id,native_id,name,first_seen_at,last_seen_at) VALUES
 (1,'silo','silo-1','mara','Mara','2026-12-01','2026-12-05'),(2,'plex','plex-1','soren','Soren','2026-12-01','2026-12-05')`)
	require.NoError(t, err)
	for _, p := range plays {
		insertFilterPlay(t, s, p)
	}
	return s
}

func insertFilterPlay(t *testing.T, s *Store, p filterPlay) {
	t.Helper()
	server := map[string]string{"silo": "silo-1", "plex": "plex-1"}[p.kind]
	_, err := s.db.ExecContext(t.Context(), `INSERT INTO watch_plays(server_kind,server_id,native_id,source,viewer_id,media_type,tmdb_id,tvdb_id,title,series_title,started_at,ended_at,watched_seconds) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		p.kind, server, p.native, map[string]string{"silo": "silo", "plex": "recorder"}[p.kind], p.viewer, p.mediaType, p.tmdb, p.tvdb, p.title, p.series, p.ended, p.ended, p.watched)
	require.NoError(t, err)
}

func natives(plays []Play) []string {
	result := make([]string, 0, len(plays))
	for _, p := range plays {
		result = append(result, p.NativeID)
	}
	return result
}

func TestPlayFilters(t *testing.T) {
	s := filterStore(t,
		filterPlay{"dune", "silo", "movie", 1, 693134, nil, "Dune: Part Two", nil, "2026-12-05T18:41:00.000000000Z", 3700.0},
		filterPlay{"dune-again", "silo", "movie", 2, 693134, nil, "Dune: Part Two", nil, "2026-12-03T22:12:00.000000000Z", 9960.0},
		filterPlay{"severance", "silo", "episode", 1, nil, 371980, "Attila", "Severance", "2026-12-05T20:57:00.000000000Z", 3060.0},
		filterPlay{"reckoner", "plex", "track", 2, nil, nil, "Reckoner", "Radiohead", "2026-12-05T20:56:00.000000000Z", 290.0},
		filterPlay{"skip", "silo", "episode", 1, nil, 371980, "Hello, Ms. Cobel", "Severance", "2026-12-04T10:00:00.000000000Z", 40.0},
		filterPlay{"skip-track", "plex", "track", 2, nil, nil, "Intro", "Radiohead", "2026-12-04T09:00:00.000000000Z", 30.0},
		filterPlay{"unknown-time", "plex", "movie", 2, nil, nil, "Home video, Christmas 2009", nil, "2026-12-03T09:32:00.000000000Z", nil},
	)
	for _, tc := range []struct {
		name   string
		filter PlayFilter
		want   []string
		total  int
		short  int
	}{
		{"default hides short video plays only", PlayFilter{}, []string{"severance", "reckoner", "dune", "skip-track", "dune-again", "unknown-time"}, 6, 1},
		{"show short plays", PlayFilter{ShowShort: true}, []string{"severance", "reckoner", "dune", "skip", "skip-track", "dune-again", "unknown-time"}, 7, 1},
		{"viewer", PlayFilter{ViewerID: 1}, []string{"severance", "dune"}, 2, 1},
		{"media server", PlayFilter{ServerKind: "plex"}, []string{"reckoner", "skip-track", "unknown-time"}, 3, 0},
		{"media type", PlayFilter{MediaType: "episode", ShowShort: true}, []string{"severance", "skip"}, 2, 1},
		{"date range, end exclusive", PlayFilter{EndedFrom: "2026-12-04T00:00:00.000000000Z", EndedTo: "2026-12-05T20:56:00.000000000Z"}, []string{"dune", "skip-track"}, 2, 1},
		{"movie title", PlayFilter{Title: &PlayTitle{Kind: "movie", ID: 693134}}, []string{"dune", "dune-again"}, 2, 0},
		{"series title", PlayFilter{Title: &PlayTitle{Kind: "series", ID: 371980}}, []string{"severance"}, 1, 1},
		{"search matches title or series, any case", PlayFilter{Search: "SEVER"}, []string{"severance"}, 1, 1},
		{"search treats wildcards literally", PlayFilter{Search: "%"}, []string{}, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			plays, err := s.FilteredPlays(t.Context(), tc.filter, 50, nil)
			require.NoError(t, err)
			assert.Equal(t, tc.want, natives(plays))
			total, short, err := s.PlayCount(t.Context(), tc.filter)
			require.NoError(t, err)
			assert.Equal(t, tc.total, total)
			assert.Equal(t, tc.short, short)
		})
	}
}

func TestPlayPagingStableWhileNewPlaysArrive(t *testing.T) {
	s := filterStore(t)
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	for i := range 10 {
		insertFilterPlay(t, s, filterPlay{fmt.Sprintf("old-%d", i), "silo", "movie", 1, int64(i + 1), nil, "Movie", nil, at.Add(time.Duration(i) * time.Hour).Format(WatchTimeFormat), 600.0})
	}
	first, err := s.FilteredPlays(t.Context(), PlayFilter{}, 4, nil)
	require.NoError(t, err)
	assert.Equal(t, []string{"old-9", "old-8", "old-7", "old-6"}, natives(first))
	for i := range 3 {
		insertFilterPlay(t, s, filterPlay{fmt.Sprintf("new-%d", i), "silo", "movie", 1, int64(100 + i), nil, "Movie", nil, at.Add(time.Duration(20+i) * time.Hour).Format(WatchTimeFormat), 600.0})
	}
	last := first[len(first)-1]
	second, err := s.FilteredPlays(t.Context(), PlayFilter{}, 4, &PlayBefore{EndedAt: last.EndedAt, ID: last.ID})
	require.NoError(t, err)
	assert.Equal(t, []string{"old-5", "old-4", "old-3", "old-2"}, natives(second), "new plays neither shift nor repeat older pages")
}

func TestPlayDaysUseTheViewersZone(t *testing.T) {
	s := filterStore(t,
		filterPlay{"late", "silo", "movie", 1, 1, nil, "A", nil, "2026-12-05T03:30:00.000000000Z", 600.0},
		filterPlay{"evening", "silo", "movie", 1, 2, nil, "B", nil, "2026-12-04T23:00:00.000000000Z", nil},
		filterPlay{"morning", "silo", "movie", 1, 3, nil, "C", nil, "2026-12-04T15:00:00.000000000Z", 1200.0},
	)
	chicago, err := time.LoadLocation("America/Chicago")
	require.NoError(t, err)
	days, err := s.PlayDays(t.Context(), PlayFilter{}, chicago, time.Date(2026, 12, 4, 15, 0, 0, 0, time.UTC), time.Date(2026, 12, 5, 3, 30, 0, 0, time.UTC))
	require.NoError(t, err)
	assert.Equal(t, []PlayDay{{Date: "2026-12-04", Plays: 3, WatchedSeconds: 1800, UnknownWatched: 1}}, days, "21:30 Chicago is still the 4th")
}

func TestPlaySearchFindsPlaysAnOlderBinaryWrote(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rollback.db")
	s, err := openTestStore(t.Context(), path)
	require.NoError(t, err)
	recordServer(t, s, "silo", "silo-1")
	_, err = s.db.ExecContext(t.Context(), `INSERT INTO watch_viewers(id,server_kind,server_id,native_id,name,first_seen_at,last_seen_at) VALUES(1,'silo','silo-1','mara','Mara','2026-12-01','2026-12-05')`)
	require.NoError(t, err)
	// A binary from before watch_titles writes the play row alone.
	insertFilterPlay(t, s, filterPlay{"heat", "silo", "movie", 1, 949, nil, "Heat", nil, "2026-12-05T18:41:00.000000000Z", 3700.0})
	require.NoError(t, s.Close())

	s, err = openTestStore(t.Context(), path)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, s.Close()) })
	filter := PlayFilter{Search: "hea"}
	require.NoError(t, s.ResolveSearch(t.Context(), &filter))
	plays, err := s.FilteredPlays(t.Context(), filter, 10, nil)
	require.NoError(t, err)
	assert.Equal(t, []string{"heat"}, natives(plays))
}

func TestPlaySearchThroughTitleNamesMatchesTestingEveryPlay(t *testing.T) {
	s, err := openTestStore(t.Context(), filepath.Join(t.TempDir(), "search.db"))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, s.Close()) })
	c, err := s.CreateConnection(t.Context(), Connection{Uses: &groups.Uses{Playback: true}, Kind: "silo", Name: "Silo", URL: "http://silo.invalid"}, "key")
	require.NoError(t, err)
	require.NoError(t, s.BeginWatchSync(t.Context(), c, "silo-1"))
	titles := []struct{ mediaType, title, series string }{
		{"movie", "Dune: Part Two", ""}, {"episode", "Attila", "Severance"}, {"episode", "Severance Day", "Severance"},
		{"track", "Reckoner", "Radiohead"}, {"other", "Home video, Christmas 2009", ""}, {"movie", "DUNE", ""},
	}
	plays := make([]ViewerPlay, 0, 40)
	at := time.Date(2026, 12, 1, 22, 0, 0, 0, time.UTC)
	for i := range 40 {
		entry := titles[i%len(titles)]
		ended := at.Add(time.Duration(i) * 5 * time.Hour).Format(WatchTimeFormat)
		p := Play{ServerKind: "silo", ServerID: "silo-1", NativeID: strconv.Itoa(i), Source: "silo", MediaType: new(entry.mediaType), Title: new(entry.title), StartedAt: ended, EndedAt: ended}
		if entry.series != "" {
			p.SeriesTitle = new(entry.series)
		}
		if i%7 != 3 {
			p.WatchedSeconds = new(float64(30 + i*97%4000))
		}
		plays = append(plays, ViewerPlay{Viewer: Viewer{NativeID: strconv.Itoa(i % 2), Name: "Viewer " + strconv.Itoa(i%2)}, Play: p})
	}
	require.NoError(t, s.SaveWatchPage(t.Context(), c, "silo-1", plays, nil, true))
	viewers, err := s.WatchViewers(t.Context())
	require.NoError(t, err)
	chicago, err := time.LoadLocation("America/Chicago")
	require.NoError(t, err)
	for _, filter := range []PlayFilter{
		{Search: "dune"}, {Search: "SEVER"}, {Search: "e"}, {Search: "e", ShowShort: true}, {Search: "e", ViewerID: viewers[0].ID},
		{Search: "e", MediaType: "episode", EndedFrom: plays[10].Play.EndedAt}, {Search: "zz"}, {Search: "%"},
	} {
		resolved := filter
		require.NoError(t, s.ResolveSearch(t.Context(), &resolved))
		require.NotNil(t, resolved.matches, "%+v reads its few plays by title name", filter)
		var want, got []Play
		var before, after *PlayBefore
		for {
			page, err := s.FilteredPlays(t.Context(), filter, 3, before)
			require.NoError(t, err)
			again, err := s.FilteredPlays(t.Context(), resolved, 3, after)
			require.NoError(t, err)
			want, got = append(want, page...), append(got, again...)
			if len(page) < 3 || len(again) < 3 {
				break
			}
			before, after = &PlayBefore{EndedAt: page[2].EndedAt, ID: page[2].ID}, &PlayBefore{EndedAt: again[2].EndedAt, ID: again[2].ID}
		}
		assert.Equal(t, natives(want), natives(got), "%+v pages", filter)
		total, short, err := s.PlayCount(t.Context(), filter)
		require.NoError(t, err)
		resolvedTotal, resolvedShort, err := s.PlayCount(t.Context(), resolved)
		require.NoError(t, err)
		assert.Equal(t, []int{total, short}, []int{resolvedTotal, resolvedShort}, "%+v counts", filter)
		first, last := at, at.Add(200*time.Hour)
		days, err := s.PlayDays(t.Context(), filter, chicago, first, last)
		require.NoError(t, err)
		resolvedDays, err := s.PlayDays(t.Context(), resolved, chicago, first, last)
		require.NoError(t, err)
		assert.Equal(t, days, resolvedDays, "%+v days", filter)
	}
}
