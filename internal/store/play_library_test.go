// SPDX-License-Identifier: GPL-2.0-or-later

package store

import (
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestPlayLibraryMigration(t *testing.T) {
	ctx := t.Context()
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "plays.db"))
	require.NoError(t, err)
	defer func() { require.NoError(t, db.Close()) }()
	s := &Store{db: db}
	require.NoError(t, s.migrate(ctx, migrationsBefore(t, 40)))
	_, err = db.ExecContext(ctx, `INSERT INTO watch_viewers(id,server_kind,server_id,native_id,name,first_seen_at,last_seen_at)
 VALUES (1,'plex','server','42','Guest','2026-01-01','2026-01-02');
 INSERT INTO watch_plays(server_kind,server_id,native_id,source,viewer_id,title,started_at,ended_at)
 VALUES ('plex','server','old','recorder',1,'Arrival','2026-01-01T12:00:00Z','2026-01-01T13:00:00Z')`)
	require.NoError(t, err)
	require.NoError(t, s.migrate(ctx, migrations))
	plays, err := s.Plays(ctx, 10, nil)
	require.NoError(t, err)
	require.Len(t, plays, 1)
	require.Equal(t, new("Arrival"), plays[0].Title)
	require.Nil(t, plays[0].LibraryID)
	require.Nil(t, plays[0].LibraryName)
}
