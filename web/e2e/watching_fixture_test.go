// SPDX-License-Identifier: GPL-2.0-or-later

package e2e_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/store"
)

func seedWatching(t *testing.T, db *store.Store, upstream string, now time.Time) {
	connections, err := db.Connections(t.Context())
	require.NoError(t, err)
	var plex, silo, radarr, sonarr store.Connection
	for _, c := range connections {
		switch c.Kind {
		case "plex":
			c.URL = upstream + "/plex-watch"
			plex, err = db.UpdateConnection(t.Context(), c, nil)
			require.NoError(t, err)
		case "silo":
			silo = c
		case "radarr":
			radarr = c
		case "sonarr":
			sonarr = c
		}
	}
	require.NotEmpty(t, plex.ID)
	require.NotEmpty(t, silo.ID)
	require.NotEmpty(t, radarr.ID)
	require.NotEmpty(t, sonarr.ID)
	arrTitle := func(id int64, name, folder, external, poster string) store.ArrTitle {
		return store.ArrTitle{ID: id, Key: folder, Name: name, Path: folder, ExternalID: external, PosterURL: poster, Files: []store.ArrFile{}}
	}
	require.NoError(t, db.SaveArrPoll(t.Context(), radarr, now, nil, []store.ArrTitle{
		arrTitle(9101, "Arrival", "/server/library/Movies/Arrival (2016)", "tmdb:329865", "https://image.tmdb.org/t/p/w342/verify-arrival.jpg"),
		arrTitle(9102, "Dune: Part Two", "/server/library/Movies/Dune Part Two (2024)", "tmdb:693134", ""),
	}, false))
	require.NoError(t, db.SaveArrPoll(t.Context(), sonarr, now, nil, []store.ArrTitle{
		arrTitle(9201, "Severance", "/server/library/TV/Severance", "tvdb:371980", "https://artworks.thetvdb.com/banners/posters/verify-severance.jpg"),
		arrTitle(9202, "The Bear", "/server/library/TV/The Bear", "tvdb:403245", "https://image.tmdb.org/t/p/w342/verify-the-bear.jpg"),
	}, false))
	type viewer struct {
		silo, plex store.Viewer
	}
	viewers := []viewer{
		{store.Viewer{NativeID: "u-mara/p-mara", Name: "Mara"}, store.Viewer{NativeID: "42", Name: "Mara"}},
		{store.Viewer{NativeID: "u-soren/p-soren", Name: "Soren"}, store.Viewer{NativeID: "1", Name: "Soren"}},
		{store.Viewer{NativeID: "u-guest/p-guest", Name: "Guest"}, store.Viewer{NativeID: "77", Name: "Guest"}},
	}
	type title struct {
		mediaType, name, series string
		tmdb, tvdb              *int64
		season, episode         *int64
		duration                float64
	}
	titles := []title{
		{mediaType: "movie", name: "Dune: Part Two", tmdb: new(int64(693134)), duration: 9960},
		{mediaType: "episode", name: "Chikhai Bardo", series: "Severance", tvdb: new(int64(371980)), season: new(int64(2)), episode: new(int64(7)), duration: 3082},
		{mediaType: "episode", name: "Cold Harbor", series: "Severance", tvdb: new(int64(371980)), season: new(int64(2)), episode: new(int64(10)), duration: 4380},
		{mediaType: "movie", name: "Arrival", tmdb: new(int64(329865)), duration: 6960},
		{mediaType: "track", name: "Reckoner", series: "Radiohead", duration: 290},
		{mediaType: "episode", name: "The Bear", series: "The Bear", tvdb: new(int64(403245)), season: new(int64(3)), episode: new(int64(1)), duration: 2100},
	}
	libraries := map[string]string{"movie": "Movies", "episode": "TV Shows", "track": "Music"}
	methods := []string{"direct_play", "direct_stream", "transcode"}
	players := [][2]string{{"Infuse", "tvOS"}, {"Plexamp", "Android"}, {"Chrome", "Linux"}}
	var siloPlays, plexPlays []store.ViewerPlay
	for i := range 48 {
		item := titles[i%len(titles)]
		who := viewers[i%len(viewers)]
		ended := now.Add(-time.Duration(i)*13*time.Hour - 20*time.Minute)
		watched := item.duration * float64(30+i*7%70) / 100
		if i%9 == 4 && item.mediaType != "track" {
			watched = 45
		}
		p := store.Play{
			MediaType: new(item.mediaType), TMDBID: item.tmdb, TVDBID: item.tvdb, SeasonNumber: item.season,
			EpisodeNumber: item.episode, Title: new(item.name), StartedAt: ended.Add(-time.Duration(watched) * time.Second).Format(store.WatchTimeFormat),
			EndedAt: ended.Format(store.WatchTimeFormat), Measured: new(true), WatchedSeconds: new(watched),
			PausedSeconds: new(float64(i * 11 % 400)), DurationSeconds: new(item.duration), EndPositionSeconds: new(watched),
			Completed: new(watched >= item.duration*0.9), PlayMethod: new(methods[i%len(methods)]),
			Player: new(players[i%len(players)][0]), Platform: new(players[i%len(players)][1]),
			ClientIP: new(fmt.Sprintf("192.168.1.%d", 20+i%5)), StreamLocation: new([]string{"local", "remote"}[i%2]),
		}
		if i != 0 {
			p.LibraryName = new(libraries[item.mediaType])
		}
		if item.series != "" {
			p.SeriesTitle = new(item.series)
		}
		if i%4 == 3 {
			p.ServerKind, p.ServerID, p.NativeID, p.Source = "plex", "verify-watch-machine", fmt.Sprintf("watching-%d", i), "recorder"
			plexPlays = append(plexPlays, store.ViewerPlay{Viewer: who.plex, Play: p})
			continue
		}
		p.ServerKind, p.ServerID, p.NativeID, p.Source = "silo", "verify-silo-installation", fmt.Sprintf("watching-%d", i), "silo"
		siloPlays = append(siloPlays, store.ViewerPlay{Viewer: who.silo, Play: p})
	}
	require.NoError(t, db.BeginWatchSync(t.Context(), silo, "verify-silo-installation"))
	require.NoError(t, db.SaveWatchPage(t.Context(), silo, "verify-silo-installation", siloPlays, nil, true))
	require.NoError(t, db.BeginWatchSync(t.Context(), plex, "verify-watch-machine"))
	require.NoError(t, db.SaveWatchPage(t.Context(), plex, "verify-watch-machine", plexPlays, nil, true))
}

func seedPeople(t *testing.T, db *store.Store, now time.Time) {
	connections, err := db.Connections(t.Context())
	require.NoError(t, err)
	for _, c := range connections {
		if c.Kind != "silo" {
			continue
		}
		ended := now.Add(-3 * time.Hour)
		play := store.Play{
			ServerKind: "silo", ServerID: "verify-silo-installation", NativeID: "people-office", Source: "silo",
			MediaType: new("movie"), TMDBID: new(int64(329865)), Title: new("Arrival"),
			StartedAt: ended.Add(-time.Hour).Format(store.WatchTimeFormat), EndedAt: ended.Format(store.WatchTimeFormat),
			WatchedSeconds: new(3600.0), DurationSeconds: new(6960.0),
		}
		require.NoError(t, db.SaveWatchPage(t.Context(), c, "verify-silo-installation", []store.ViewerPlay{
			{Viewer: store.Viewer{NativeID: "u-soren/p-office", Name: " SOREN "}, Play: play},
		}, nil, false))
		return
	}
	t.Fatal("the seed has no Silo connection; run fixture watching first")
}

func seedPlayLibraries(t *testing.T, db *store.Store, upstream string, now time.Time) {
	ctx := t.Context()
	connections, err := db.Connections(ctx)
	require.NoError(t, err)
	for _, c := range connections {
		var plays []store.ViewerPlay
		add := func(server, source, native, kind, title string, item *string) {
			p := store.Play{ServerKind: c.Kind, ServerID: server, Source: source, NativeID: native, NativeItemID: item, MediaType: &kind, Title: &title,
				StartedAt: now.Add(-10 * time.Minute).Format(store.WatchTimeFormat), EndedAt: now.Format(store.WatchTimeFormat), WatchedSeconds: new(600.0)}
			plays = append(plays, store.ViewerPlay{Viewer: store.Viewer{NativeID: "42", Name: "Mara"}, Play: p})
		}
		switch c.Kind {
		case "plex":
			c.URL = upstream + "/plex-watch"
			c, err = db.UpdateConnection(ctx, c, nil)
			require.NoError(t, err)
			add("verify-watch-machine", "recorder", "session:10:1700000000", "track", "Reckoner", nil)
			add("verify-watch-machine", "tautulli", "tautulli:2", "track", "Reckoner", new("10"))
			add("verify-watch-machine", "tautulli", "tautulli:3", "track", "Removed track", new("99"))
		case "silo":
			add("verify-silo-installation", "silo", "film", "movie", "Existing movie", new("movie-tmdb-70001"))
		default:
			continue
		}
		server := plays[0].Play.ServerID
		require.NoError(t, db.BeginWatchSync(ctx, c, server))
		require.NoError(t, db.SaveWatchPage(ctx, c, server, plays, nil, true))
	}
}
