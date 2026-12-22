// SPDX-License-Identifier: GPL-2.0-or-later

package store

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/groups"
)

func siloSyncStore(t *testing.T) (*Store, Connection) {
	t.Helper()
	db, err := openTestStore(t.Context(), filepath.Join(t.TempDir(), "watch.db"))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	c, err := db.CreateConnection(t.Context(), Connection{Uses: &groups.Uses{Playback: true}, Kind: "silo", Name: "Silo", URL: "http://silo.test"}, "fake")
	require.NoError(t, err)
	require.NoError(t, db.BeginWatchSync(t.Context(), c, "s"))
	return db, c
}

func siloViewerPlay(id string, minute int) ViewerPlay {
	ended := time.Date(2026, 12, 5, 12, minute, 0, 0, time.UTC)
	return ViewerPlay{
		Viewer: Viewer{NativeID: "u/p", Name: "Viewer"},
		Play:   Play{ServerKind: "silo", ServerID: "s", NativeID: id, Source: "silo", StartedAt: ended.Add(-time.Minute).Format(WatchTimeFormat), EndedAt: ended.Format(WatchTimeFormat)},
	}
}

func TestWatchPageRollbackKeepsCommittedCursor(t *testing.T) {
	db, c := siloSyncStore(t)
	first := siloViewerPlay("committed", 1)
	cursor := first.Play.EndedAt
	require.NoError(t, db.SaveWatchPage(t.Context(), c, "s", []ViewerPlay{first}, &cursor, false))
	good := siloViewerPlay("rolled-back", 2)
	invalid := good
	invalid.Play.NativeID = "invalid"
	invalid.Play.Source = "unsupported"
	next := good.Play.EndedAt
	require.Error(t, db.SaveWatchPage(t.Context(), c, "s", []ViewerPlay{good, invalid}, &next, true))
	plays, err := db.Plays(t.Context(), 50, nil)
	require.NoError(t, err)
	require.Len(t, plays, 1)
	require.Equal(t, "committed", plays[0].NativeID)
	state, err := db.WatchSync(t.Context(), c.ID)
	require.NoError(t, err)
	require.Equal(t, &cursor, state.Cursor)
	require.Nil(t, state.BackfilledAt)
}

func TestWatchViewerNameFollowsNewestPlay(t *testing.T) {
	db, c := siloSyncStore(t)
	newer := siloViewerPlay("new", 4)
	newer.Viewer.Name = "Current name"
	older := siloViewerPlay("old", 1)
	older.Viewer.Name = "Old name"
	require.NoError(t, db.SaveWatchPage(t.Context(), c, "s", []ViewerPlay{newer, older}, nil, true))
	require.NoError(t, db.SaveWatchPage(t.Context(), c, "s", []ViewerPlay{older}, nil, true))
	plays, err := db.Plays(t.Context(), 50, nil)
	require.NoError(t, err)
	require.Len(t, plays, 2)
	require.Equal(t, "Current name", plays[0].ViewerName)
	require.Equal(t, plays[0].ViewerID, plays[1].ViewerID)
	require.Equal(t, "Current name", plays[1].ViewerName)
}

func TestIncrementalCursorWaitsForEveryPage(t *testing.T) {
	db, c := siloSyncStore(t)
	first := siloViewerPlay("original", 1)
	original := first.Play.EndedAt
	require.NoError(t, db.SaveWatchPage(t.Context(), c, "s", []ViewerPlay{first}, &original, true))
	newest := siloViewerPlay("newest", 40)
	maximum := newest.Play.EndedAt
	require.NoError(t, db.SaveWatchPage(t.Context(), c, "s", []ViewerPlay{newest}, &maximum, false))
	state, err := db.WatchSync(t.Context(), c.ID)
	require.NoError(t, err)
	require.Equal(t, &original, state.Cursor)
	require.NoError(t, db.SaveWatchPage(t.Context(), c, "s", []ViewerPlay{siloViewerPlay("earlier", 10)}, &maximum, true))
	state, err = db.WatchSync(t.Context(), c.ID)
	require.NoError(t, err)
	require.Equal(t, &maximum, state.Cursor)
	plays, err := db.Plays(t.Context(), 50, nil)
	require.NoError(t, err)
	require.Len(t, plays, 3)
}
