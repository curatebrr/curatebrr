// SPDX-License-Identifier: GPL-2.0-or-later

package store

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/groups"
)

func TestPlaybackGapsSurviveRestart(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "test.db")
	at := time.Now().UTC()
	db, err := openTestStore(ctx, path, WithClock(func() time.Time { return at }))
	require.NoError(t, err)
	server, err := db.CreateConnection(ctx, Connection{Uses: &groups.Uses{Requests: true, Playback: true, Refreshes: true}, Name: "Silo", Kind: "silo", URL: "http://silo.test"}, "key")
	require.NoError(t, err)
	for _, record := range []bool{true, false, true, false, true} {
		snap, err := db.GroupSettings(ctx)
		require.NoError(t, err)
		snap.Settings.Groups[groups.Playback].Options[groups.Recording] = record
		require.NoError(t, db.SaveGroupSettings(ctx, snap, snap.Settings))
		at = at.Add(time.Hour)
	}
	require.NoError(t, db.Close())
	db, err = openTestStore(ctx, path)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	rt, err := db.RuntimeHistory(ctx)
	require.NoError(t, err)
	require.Equal(t, at.Add(-time.Hour), rt.Since(groups.Playback, server.ID))
	for _, tc := range []struct {
		ago     time.Duration
		allowed bool
	}{{6, true}, {4, false}, {3, true}, {2, false}, {1, true}} {
		start := at.Add(-tc.ago * time.Hour)
		require.Equal(t, tc.allowed, rt.Recorded(server.ID, start, start.Add(time.Minute)))
	}
	require.False(t, rt.Recorded(server.ID, at.Add(-6*time.Hour), at))
}

func TestLibraryEditResumesRefreshOnly(t *testing.T) {
	ctx := t.Context()
	at := time.Now().UTC()
	db, err := openTestStore(ctx, filepath.Join(t.TempDir(), "test.db"), WithClock(func() time.Time { return at }))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	arr, err := db.CreateConnection(ctx, Connection{Uses: &groups.Uses{Requests: true, Refreshes: true}, Kind: "radarr", Name: "Movies", URL: "http://radarr.test"}, "key")
	require.NoError(t, err)
	server, err := db.CreateConnection(ctx, Connection{Uses: &groups.Uses{Requests: true, Playback: true, Refreshes: true}, Kind: "silo", Name: "Silo", URL: "http://silo.test", Libraries: []Library{{ID: "1", Paths: []string{"/Movies"}}}}, "key")
	require.NoError(t, err)
	snap, err := db.GroupSettings(ctx)
	require.NoError(t, err)
	require.NoError(t, db.SaveGroupSettings(ctx, snap, snap.Settings))
	at = at.Add(time.Minute)
	server.SelectedLibraries = []string{"1"}
	_, err = db.UpdateConnection(ctx, server, nil)
	require.NoError(t, err)
	rt, err := db.RuntimeHistory(ctx)
	require.NoError(t, err)
	require.Equal(t, at, rt.Since(groups.Refreshes, arr.ID))
	require.True(t, rt.Since(groups.Requests, arr.ID).IsZero())
	extra, err := db.CreateConnection(ctx, Connection{Uses: &groups.Uses{}, Kind: "radarr", Name: "Other", URL: "http://other.test"}, "key")
	require.NoError(t, err)
	rt, err = db.RuntimeHistory(ctx)
	require.NoError(t, err)
	require.False(t, rt.Active(extra.ID))
}

func TestDestinationGapExcludesLateHistory(t *testing.T) {
	now := time.Now().UTC()
	rt := RuntimeHistory{gaps: map[use][]pause{{groups.Refreshes, "silo"}: {{now, now.Add(time.Hour)}}}}
	for _, tc := range []struct {
		event, received int
		owed            bool
	}{{-2, -1, true}, {-2, 2, false}, {-2, 61, false}, {30, 70, false}, {60, 70, true}} {
		row := PendingRefresh{OccurredAt: now.Add(time.Duration(tc.event) * time.Minute), ActivityAt: now.Add(time.Duration(tc.received) * time.Minute)}
		require.Equal(t, tc.owed, rt.Owed("silo", row))
		require.True(t, rt.Owed("plex", row))
	}
}

func TestPausedDestinationKeepsOnlyEarlierFileChanges(t *testing.T) {
	ctx := t.Context()
	at := time.Now().UTC()
	db, err := openTestStore(ctx, filepath.Join(t.TempDir(), "test.db"), WithClock(func() time.Time { return at }))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	source, err := db.CreateConnection(ctx, Connection{Uses: &groups.Uses{Requests: true, Refreshes: true}, Kind: "sonarr", Name: "TV", URL: "http://arr.test"}, "key")
	require.NoError(t, err)
	servers := make([]Connection, 0, 2)
	for _, kind := range []string{"jellyfin", "emby"} {
		server, err := db.CreateConnection(ctx, Connection{Uses: &groups.Uses{Refreshes: true}, Kind: kind, Name: kind, URL: "http://" + kind + ".test", Libraries: []Library{{ID: "1", Paths: []string{"/TV"}}}, SelectedLibraries: []string{"1"}}, "key")
		require.NoError(t, err)
		servers = append(servers, server)
	}
	save := func(paused bool) {
		snap, err := db.GroupSettings(ctx)
		require.NoError(t, err)
		snap.Settings.Connections[servers[0].ID] = groups.Uses{Refreshes: true, Paused: paused}
		require.NoError(t, db.SaveGroupSettings(ctx, snap, snap.Settings))
		at = at.Add(time.Minute)
	}
	title := ArrTitle{ID: 1, Key: "/TV/Test", Name: "Test", Path: "/TV/Test"}
	for i, file := range []string{"/TV/Test/a.mkv", "/TV/Test/b.mkv"} {
		save(i == 1)
		title.Files = append(title.Files, ArrFile{Path: file, Size: 123})
		require.NoError(t, db.SaveArrPoll(ctx, source, at, []ArrEvent{{HistoryID: int64(i + 1), TitleID: 1, TitleKey: title.Key, Type: "downloadFolderImported", Date: at, Payload: []byte(`{"data":{"importedPath":"` + file + `"}}`)}}, []ArrTitle{title}, false))
		at = at.Add(time.Minute)
	}
	save(false)
	rows, err := db.PendingRefreshes(ctx)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	for i, server := range servers {
		targets, err := db.RefreshTargets(ctx, server, title.Key, rows)
		require.NoError(t, err)
		require.Len(t, targets, 1)
		require.Len(t, targets[0].Changes, i+1, server.Kind)
		require.Equal(t, "/TV/Test/a.mkv", targets[0].Changes[0].Path)
	}
}

func TestMissingChoicesNeverEnableWork(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "choices.db")
	db, err := Open(ctx, path)
	require.NoError(t, err)
	view, err := db.OwnerGroups(ctx)
	require.NoError(t, err)
	require.True(t, view.SetupPending)
	require.Equal(t, groups.Defaults(), view.Settings)
	_, err = db.db.ExecContext(ctx, "DELETE FROM group_options; DELETE FROM feature_groups")
	require.NoError(t, err)
	rt, err := db.Runtime(ctx)
	require.Error(t, err)
	require.False(t, rt.Ready(groups.Requests))
	require.False(t, rt.Allows(groups.Refreshes, "silo"))
	require.False(t, rt.Option(groups.Playback, groups.Recording))
	require.False(t, rt.OutsideSources().Enabled(groups.TMDBAPI))
	require.NoError(t, db.Close())
	_, err = Open(ctx, path)
	require.Error(t, err)
}
