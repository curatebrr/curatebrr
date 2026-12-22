// SPDX-License-Identifier: GPL-2.0-or-later

package store

import (
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestLegacyLidarrAlbumEventConfirmsAfterMigration(t *testing.T) {
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "legacy.db"))
	require.NoError(t, err)
	defer func() { require.NoError(t, db.Close()) }()
	s := &Store{db: db, now: time.Now}
	require.NoError(t, s.migrate(t.Context(), migrationsBefore(t, 25)))
	const folder = "/Music/Artist"
	const occurred = "2026-11-30T12:00:00Z"
	const payload = `{"album":{"mbId":"  GROUP  ","title":"Album"},"artist":{"name":"Artist"}}`
	// Before 0025 an import was keyed by generation, type and folder only:
	// "lidarr:" + hex(sha256("1\x00Download\x00/Music/Artist")).
	const legacyKey = "lidarr:a9477eb7d6d1c218d157a7969c0e2c6ca7f3096439962a2a754904cfa5add737"
	_, err = db.ExecContext(t.Context(), `INSERT INTO connections (id,kind,name,url,profile_id,mapping_from,mapping_to,credential,revision,credential_revision,arr_generation)
 VALUES ('lidarr','lidarr','',X'00','','','',X'00','source','source',1), ('plex','plex','',X'00','','','',X'00','server','server',0)`)
	require.NoError(t, err)
	_, err = db.ExecContext(t.Context(), `INSERT INTO arr_events (connection_id,event_key,history_id,title_id,title_key,event_type,occurred_at,payload,backfill)
 VALUES ('lidarr',?,0,0,?,'Download',?,?,FALSE)`, legacyKey, folder, occurred, payload)
	require.NoError(t, err)
	// The check this import already started must survive 0025 with its import ID,
	// so the re-keyed event still confirms it. Before 0025 reads counted every
	// attempt, past the three that move a check to daily reads.
	importID := albumImportID("lidarr", 1, occurred, payload)
	_, err = db.ExecContext(t.Context(), `INSERT INTO album_checks (server_id,connection_id,release_group,arr_generation,server_revision,artist_id,artist_name,title,folder,import_id,imported_at,sent_at,due_at,expected,reads,revision)
 VALUES ('plex','lidarr','group',1,'server','','Artist','Album',?,?,?,'2026-11-30T12:00:00Z','2026-11-30T13:00:00Z','{"tracks":2}',5,'check')`, folder, importID, time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC).UnixNano())
	require.NoError(t, err)
	_, err = db.ExecContext(t.Context(), `INSERT INTO lidarr_refresh_receipts (server_id,folder,sent_at) VALUES ('plex',?,?)`, folder, occurred)
	require.NoError(t, err)
	require.NoError(t, s.migrate(t.Context(), migrations))

	at := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	enableAlbumConfirmation(t, s)
	server := Connection{ID: "plex", Revision: "server", CredentialRevision: "server"}
	receipts, err := s.LidarrSent(t.Context())
	require.NoError(t, err)
	require.Len(t, receipts, 1)
	require.Equal(t, at, receipts[0].SentAt)
	revisions, err := s.LidarrDelivery(t.Context(), server, folder)
	require.NoError(t, err)
	require.Empty(t, revisions, "a timestamp cannot prove which pending revision the old server accepted")
	require.NoError(t, s.RecordAlbumRefreshSent(t.Context(), server, folder, at, at))
	checks, err := s.AlbumChecks(t.Context())
	require.NoError(t, err)
	require.Len(t, checks, 1, "the refresh after migration must reuse the surviving check")
	check := checks[0]
	require.Equal(t, "group", check.ReleaseGroupID)
	require.Equal(t, importID, check.ImportID)
	require.Equal(t, 3, check.Reads)
	require.Equal(t, 5, check.Attempts)
	require.Zero(t, check.UnavailableStreak)
	require.Equal(t, time.Date(2026, 11, 30, 13, 0, 0, 0, time.UTC), check.DueAt)
	require.Equal(t, 2, check.Expected.Tracks)
	require.NoError(t, s.ConfirmAlbum(t.Context(), check, at, 2, 2, AlbumMatch{LibraryID: "music"}))
	rows, err := s.AlbumConfirmations(t.Context(), time.Time{})
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.Equal(t, "group", rows[0].ReleaseGroupID)
	events, err := s.ArrEvents(t.Context(), "lidarr")
	require.NoError(t, err)
	require.Len(t, events, 1)
	require.JSONEq(t, payload, string(events[0].Payload))
}
