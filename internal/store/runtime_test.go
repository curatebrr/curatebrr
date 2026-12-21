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
