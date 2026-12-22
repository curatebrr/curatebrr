// SPDX-License-Identifier: GPL-2.0-or-later

package store

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/groups"
)

func TestPlexDiscoveryDoesNotCommitPollState(t *testing.T) {
	db, err := openTestStore(t.Context(), filepath.Join(t.TempDir(), "discovery.db"))
	require.NoError(t, err)
	defer func() { require.NoError(t, db.Close()) }()
	c, err := db.CreateConnection(t.Context(), Connection{Uses: &groups.Uses{Playback: true}, Kind: "plex", Name: "Plex", URL: "http://localhost"}, "fake")
	require.NoError(t, err)
	before, err := db.WatchSync(t.Context(), c.ID)
	require.NoError(t, err)
	owner, err := db.PlexRecorderOwner(t.Context(), c, "server")
	require.NoError(t, err)
	require.Equal(t, c.ID, owner)
	after, err := db.WatchSync(t.Context(), c.ID)
	require.NoError(t, err)
	require.Equal(t, before, after)
}

func TestPlexDuplicateCannotDeleteAfterOwnerChanges(t *testing.T) {
	ctx := t.Context()
	db, err := openTestStore(ctx, filepath.Join(t.TempDir(), "ownership.db"))
	require.NoError(t, err)
	defer func() { require.NoError(t, db.Close()) }()
	low, err := db.CreateConnection(ctx, Connection{Uses: &groups.Uses{Playback: true}, Kind: "plex", Name: "First", URL: "http://localhost"}, "fake")
	require.NoError(t, err)
	high, err := db.CreateConnection(ctx, Connection{Uses: &groups.Uses{Playback: true}, Kind: "plex", Name: "Second", URL: "http://localhost"}, "fake")
	require.NoError(t, err)
	if low.ID > high.ID {
		low, high = high, low
	}
	_, err = db.PlexRecorderOwner(ctx, low, "server")
	require.NoError(t, err)
	row := PlexStream{ConnectionID: low.ID, SessionID: "session", SessionKey: "key", RatingKey: "1", LastState: "playing", LastSeenAt: "2026-01-01T00:00:00.000000000Z", Viewer: Viewer{NativeID: "42", Name: "Shared"}, Play: Play{ServerKind: "plex", ServerID: "server", Source: "recorder", StartedAt: "2026-01-01T00:00:00.000000000Z"}}
	require.NoError(t, db.SavePlexPoll(ctx, low, "server", low.ID, []PlexStream{row}, nil))
	owner, err := db.PlexRecorderOwner(ctx, high, "server")
	require.NoError(t, err)
	require.Equal(t, low.ID, owner)
	low.Name = "Edited"
	_, err = db.UpdateConnection(ctx, low, new("rotated"))
	require.NoError(t, err)
	err = db.SavePlexPoll(ctx, high, "server", owner, nil, nil)
	require.ErrorIs(t, err, ErrConnectionChanged)
	rows, err := db.PlexStreams(ctx, low.ID)
	require.NoError(t, err)
	require.Len(t, rows, 1)
}
