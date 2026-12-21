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
	db, err := Open(ctx, path, WithClock(func() time.Time { return at }))
	require.NoError(t, err)
	server, err := db.CreateConnection(ctx, Connection{Name: "Silo", Kind: "silo", URL: "http://silo.test"}, "key")
	require.NoError(t, err)
	for _, record := range []bool{true, false, true, false, true} {
		snap, err := db.GroupSettings(ctx, groups.Providers{})
		require.NoError(t, err)
		snap.Settings.Groups[groups.Playback].Options[groups.Recording] = record
		require.NoError(t, db.SaveGroupSettings(ctx, snap, snap.Settings))
		at = at.Add(time.Hour)
	}
	require.NoError(t, db.Close())
	db, err = Open(ctx, path)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	rt, err := db.Runtime(ctx)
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
	db, err := Open(ctx, filepath.Join(t.TempDir(), "test.db"), WithClock(func() time.Time { return at }))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	arr, err := db.CreateConnection(ctx, Connection{Kind: "radarr", Name: "Movies", URL: "http://radarr.test"}, "key")
	require.NoError(t, err)
	server, err := db.CreateConnection(ctx, Connection{Kind: "silo", Name: "Silo", URL: "http://silo.test", Libraries: []Library{{ID: "1", Paths: []string{"/Movies"}}}}, "key")
	require.NoError(t, err)
	snap, err := db.GroupSettings(ctx, groups.Providers{})
	require.NoError(t, err)
	require.NoError(t, db.SaveGroupSettings(ctx, snap, snap.Settings))
	at = at.Add(time.Minute)
	server.SelectedLibraries = []string{"1"}
	_, err = db.UpdateConnection(ctx, server, nil)
	require.NoError(t, err)
	rt, err := db.Runtime(ctx)
	require.NoError(t, err)
	require.Equal(t, at, rt.Since(groups.Refreshes, arr.ID))
	require.True(t, rt.Since(groups.Requests, arr.ID).IsZero())
	extra, err := db.CreateConnection(ctx, Connection{Kind: "radarr", Name: "Other", URL: "http://other.test"}, "key")
	require.NoError(t, err)
	rt, err = db.Runtime(ctx)
	require.NoError(t, err)
	require.False(t, rt.Active(extra.ID))
}

func TestDestinationGapExcludesLateHistory(t *testing.T) {
	now := time.Now().UTC()
	rt := Runtime{Chosen: true, gaps: map[use][]pause{{groups.Refreshes, "silo"}: {{now, now.Add(time.Hour)}}}}
	for _, tc := range []struct {
		event, received int
		owed            bool
	}{{-2, -1, true}, {-2, 2, false}, {-2, 61, false}, {30, 70, false}, {60, 70, true}} {
		row := PendingRefresh{OccurredAt: now.Add(time.Duration(tc.event) * time.Minute), ActivityAt: now.Add(time.Duration(tc.received) * time.Minute)}
		require.Equal(t, tc.owed, rt.Owed("silo", row))
		require.True(t, rt.Owed("plex", row))
	}
}
