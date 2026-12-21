// SPDX-License-Identifier: GPL-2.0-or-later

package store

import (
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestAlbumLibraryMigrationPreservesExistingRows(t *testing.T) {
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "old.db"))
	require.NoError(t, err)
	defer func() { require.NoError(t, db.Close()) }()
	s := &Store{db: db}
	require.NoError(t, s.migrate(t.Context(), migrationsBefore(t, 23)))
	_, err = db.ExecContext(t.Context(), `INSERT INTO album_confirmations (connection_id,release_group,server_id,arr_generation,server_revision,artist_id,artist_name,title,confirmed_at,observed_tracks,expected_tracks) VALUES ('lidarr','group','plex',1,'revision','artist','Artist','Album','2026-11-29T12:00:00Z',2,2)`)
	require.NoError(t, err)
	before := tableRows(t, s, "SELECT * FROM album_confirmations")
	require.NoError(t, s.migrate(t.Context(), migrations))
	require.Equal(t, before, tableRows(t, s, "SELECT connection_id,release_group,server_id,arr_generation,server_revision,artist_id,artist_name,title,confirmed_at,observed_tracks,expected_tracks FROM album_confirmations"))
	var library, releaseIDs sql.NullString
	require.NoError(t, db.QueryRowContext(t.Context(), "SELECT library_id, release_ids FROM album_confirmations").Scan(&library, &releaseIDs))
	require.False(t, library.Valid, "old confirmation has no inferred library")
	require.False(t, releaseIDs.Valid, "old confirmation has no inferred edition aliases")
	require.NoError(t, s.migrate(t.Context(), migrations))
}
