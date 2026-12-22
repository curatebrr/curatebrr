// SPDX-License-Identifier: GPL-2.0-or-later

package store

import (
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/groups"
)

func TestPlexPollAtomicReplacement(t *testing.T) {
	ctx := t.Context()
	db, err := openTestStore(ctx, filepath.Join(t.TempDir(), "plex.db"))
	require.NoError(t, err)
	defer func() { require.NoError(t, db.Close()) }()
	c, err := db.CreateConnection(ctx, Connection{Uses: &groups.Uses{Playback: true}, Kind: "plex", Name: "Plex", URL: "http://localhost"}, "fake")
	require.NoError(t, err)
	row := PlexStream{ConnectionID: c.ID, SessionID: "stream", SessionKey: "1", RatingKey: "track", LastSeenAt: "2026-01-01T00:00:10.000000000Z", LastState: "playing", FirstMissingAt: new("2026-01-01T00:00:20.000000000Z"), MissedPolls: 1, Viewer: Viewer{NativeID: "42", Name: "Shared"}, Play: Play{ServerKind: "plex", ServerID: "machine", Source: "recorder", StartedAt: "2026-01-01T00:00:00.000000000Z", Measured: new(true)}, PositionLag: 7.5, PositionStalled: true, UncountedStart: 2.5, PositionInterrupted: true, ReclaimablePause: 5}
	require.NoError(t, db.SavePlexPoll(ctx, c, "machine", c.ID, []PlexStream{row}, nil))
	restored, err := db.PlexStreams(ctx, c.ID)
	require.NoError(t, err)
	require.Equal(t, []PlexStream{row}, restored)
	finished := ViewerPlay{Viewer: row.Viewer, Play: row.Play}
	finished.Play.NativeID = "stream:track:1"
	finished.Play.EndedAt = row.LastSeenAt
	bad := row
	bad.Play.ServerID = "other"
	require.ErrorIs(t, db.SavePlexPoll(ctx, c, "machine", c.ID, []PlexStream{bad}, []ViewerPlay{finished}), ErrConnectionChanged)
	plays, err := db.Plays(ctx, 10, nil)
	require.NoError(t, err)
	require.Empty(t, plays)
	restored, err = db.PlexStreams(ctx, c.ID)
	require.NoError(t, err)
	require.Len(t, restored, 1)
	require.NoError(t, db.SavePlexPoll(ctx, c, "machine", c.ID, nil, []ViewerPlay{finished}))
	require.NoError(t, db.SavePlexPoll(ctx, c, "machine", c.ID, nil, []ViewerPlay{finished}))
	plays, err = db.Plays(ctx, 10, nil)
	require.NoError(t, err)
	require.Len(t, plays, 1)
	restored, err = db.PlexStreams(ctx, c.ID)
	require.NoError(t, err)
	require.Empty(t, restored)
	_, err = db.UpdateConnection(ctx, c, new("new token"))
	require.NoError(t, err)
	require.ErrorIs(t, db.SavePlexPoll(ctx, c, "machine", c.ID, []PlexStream{row}, nil), ErrConnectionChanged)
	require.NoError(t, db.DeleteConnection(ctx, c.ID))
	require.ErrorIs(t, db.SavePlexPoll(ctx, c, "machine", c.ID, nil, nil), ErrConnectionChanged)
	plays, err = db.Plays(ctx, 10, nil)
	require.NoError(t, err)
	require.Len(t, plays, 1)
}

func TestPlexPlayerMigrationPreservesOpenStream(t *testing.T) {
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "legacy.db"))
	require.NoError(t, err)
	defer func() { require.NoError(t, db.Close()) }()
	s := &Store{db: db, now: time.Now}
	require.NoError(t, s.migrate(t.Context(), migrationsBefore(t, 33)))
	_, err = db.ExecContext(t.Context(), `INSERT INTO connections (id,kind,name,url,profile_id,mapping_from,mapping_to,credential,revision,credential_revision)
 VALUES ('plex','plex','Plex',X'00','','','',X'00','server','server')`)
	require.NoError(t, err)
	_, err = db.ExecContext(t.Context(), `INSERT INTO plex_streams (connection_id,server_id,session_id,session_key,rating_key,viewer_native_id,viewer_name,started_at,last_seen_at,last_state,last_position)
 VALUES ('plex','machine','legacy-stream','39','1','1','Owner','2026-12-05T00:00:00.000000000Z','2026-12-05T00:00:10.000000000Z','playing',10)`)
	require.NoError(t, err)
	require.NoError(t, s.migrate(t.Context(), migrations))
	require.NoError(t, s.upgradeGroups(t.Context()))
	c := Connection{ID: "plex", Revision: "server", CredentialRevision: "server"}
	row := PlexStream{ConnectionID: c.ID, SessionID: "legacy-stream", SessionKey: "39", RatingKey: "1", Viewer: Viewer{NativeID: "1", Name: "Owner"}, Play: Play{ServerKind: "plex", ServerID: "machine", Source: "recorder", StartedAt: "2026-12-05T00:00:00.000000000Z", Measured: new(true)}, LastState: "playing", LastSeenAt: "2026-12-05T00:00:10.000000000Z", LastPosition: new(10.0)}
	restored, err := s.PlexStreams(t.Context(), c.ID)
	require.NoError(t, err)
	require.Equal(t, []PlexStream{row}, restored)
	row.PlayerID = "phone"
	require.NoError(t, s.SavePlexPoll(t.Context(), c, "machine", c.ID, []PlexStream{row}, nil))
	restored, err = s.PlexStreams(t.Context(), c.ID)
	require.NoError(t, err)
	require.Equal(t, []PlexStream{row}, restored)
}
