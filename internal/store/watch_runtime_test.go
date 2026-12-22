// SPDX-License-Identifier: GPL-2.0-or-later

package store

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/groups"
)

func TestPlaybackQueriesFollowEachServer(t *testing.T) {
	ctx := t.Context()
	db, a := siloSyncStore(t)
	b, err := db.CreateConnection(ctx, Connection{Uses: &groups.Uses{Playback: true}, Kind: "silo", Name: "Second", URL: "http://another.test"}, "key")
	require.NoError(t, err)
	require.NoError(t, db.BeginWatchSync(ctx, b, "other"))
	for id, server := range map[string]Connection{"s": a, "other": b} {
		entry := siloViewerPlay("play", 1)
		entry.Play.ServerID = id
		entry.Play.Title = new("Title")
		entry.Play.MediaType = new("movie")
		entry.Play.TMDBID = new(int64(42))
		require.NoError(t, db.SaveWatchPage(ctx, server, id, []ViewerPlay{entry}, nil, true))
	}
	filter := PlayFilter{Search: "Title"}
	require.NoError(t, db.ResolveSearch(ctx, &filter))
	for _, tc := range []struct {
		record, paused bool
		want           int
	}{{true, true, 1}, {false, false, 0}, {true, false, 2}} {
		snap, err := db.GroupSettings(ctx, groups.Providers{})
		require.NoError(t, err)
		snap.Settings.Groups[groups.Playback].Options[groups.Recording] = tc.record
		snap.Settings.Connections[b.ID] = groups.Uses{Playback: true, Paused: tc.paused}
		require.NoError(t, db.SaveGroupSettings(ctx, snap, snap.Settings))
		plays, err := db.FilteredPlays(ctx, filter, 10, nil)
		require.NoError(t, err)
		require.Len(t, plays, tc.want)
		if tc.paused {
			require.Equal(t, "s", plays[0].ServerID)
		}
		count, _, err := db.PlayCount(ctx, filter)
		require.NoError(t, err)
		require.Equal(t, tc.want, count)
		viewers, err := db.WatchViewers(ctx)
		require.NoError(t, err)
		require.Len(t, viewers, tc.want)
		stats, err := db.WatchStats(ctx, StatsQuery{Period: "all", Show: "plays", Location: time.UTC})
		require.NoError(t, err)
		require.Equal(t, tc.want, stats.Plays)
		title, err := db.TitleWatch(ctx, WatchTitle{Kind: WatchMovie, ID: 42})
		require.NoError(t, err)
		require.Equal(t, tc.want, title.Plays)
	}
}
