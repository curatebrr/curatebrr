// SPDX-License-Identifier: GPL-2.0-or-later

package store

import (
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestAlbumMigrationAndRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "existing.db")
	db, err := sql.Open("sqlite", path)
	require.NoError(t, err)
	s := &Store{db: db, now: time.Now}
	require.NoError(t, s.migrate(t.Context(), migrationsBefore(t, 22)))
	const folder = "/Music/Artist/Album"
	const payload = `{"album":{"mbId":"group","title":"Album"},"artist":{"mbId":"artist","name":"Artist"}}`
	// A v21 import key covers generation, type and folder only:
	// "lidarr:" + hex(sha256("1\x00Download\x00/Music/Artist/Album")).
	const key = "lidarr:8163cf432ce35f2d19d3b81fd4b3d887ffa31aaf81b7ff9c45962cd89d951547"
	_, err = db.ExecContext(t.Context(), `INSERT INTO connections (id,kind,name,url,profile_id,mapping_from,mapping_to,credential,revision,arr_generation)
 VALUES ('lidarr','lidarr','Lidarr',X'00','','','',X'00','source',1), ('plex','plex','Music Plex',X'00','','','',X'00','server',0)`)
	require.NoError(t, err)
	_, err = db.ExecContext(t.Context(), `INSERT INTO arr_events (connection_id,event_key,history_id,title_id,title_key,event_type,occurred_at,payload,backfill)
 VALUES ('lidarr',?,0,0,?,'Download','2026-11-29T11:59:00Z',?,FALSE)`, key, folder, payload)
	require.NoError(t, err)
	_, err = db.ExecContext(t.Context(), `INSERT INTO refresh_pending (connection_id,folder,activity_at,revision) VALUES ('lidarr',?,'2026-11-29T11:59:00Z','pending')`, folder)
	require.NoError(t, err)
	_, err = db.ExecContext(t.Context(), `INSERT INTO connection_libraries (connection_id,id,name,paths,selected,type) VALUES ('plex','music','Music','["/Music"]',TRUE,'artist');
 INSERT INTO settings (key,value) VALUES ('retained','value')`)
	require.NoError(t, err)
	// These rows have no read that skips credential decryption.
	tables := []string{
		"SELECT id,kind,name,url,profile_id,mapping_from,mapping_to,credential,revision,webhook_auth,arr_generation,arr_removal_revision FROM connections ORDER BY id",
		"SELECT * FROM connection_libraries",
		"SELECT * FROM settings",
	}
	before := make([]string, len(tables))
	for i, query := range tables {
		before[i] = tableRows(t, s, query)
	}
	require.NoError(t, s.migrate(t.Context(), migrations))
	for i, query := range tables {
		require.Equal(t, before[i], tableRows(t, s, query))
	}

	events, err := s.ArrEvents(t.Context(), "lidarr")
	require.NoError(t, err)
	require.Len(t, events, 1)
	require.JSONEq(t, payload, string(events[0].Payload))
	pending, err := s.PendingRefreshes(t.Context())
	require.NoError(t, err)
	require.Equal(t, []PendingRefresh{{ConnectionID: "lidarr", Folder: folder, ActivityAt: time.Date(2026, 11, 29, 11, 59, 0, 0, time.UTC), Revision: "pending"}}, pending)
	at := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	enableAlbumConfirmation(t, s)
	plex := Connection{ID: "plex", Revision: "server", CredentialRevision: "server"}
	require.NoError(t, s.RecordAlbumRefreshSent(t.Context(), plex, folder, at, at))
	checks, err := s.AlbumChecks(t.Context())
	require.NoError(t, err)
	require.Len(t, checks, 1)
	require.NoError(t, s.SaveAlbumScope(t.Context(), checks[0], AlbumScope{Tracks: 2}))
	require.NoError(t, db.Close())

	db, err = sql.Open("sqlite", path)
	require.NoError(t, err)
	defer func() { require.NoError(t, db.Close()) }()
	s = &Store{db: db}
	require.NoError(t, s.migrate(t.Context(), migrations))
	restored, err := s.AlbumChecks(t.Context())
	require.NoError(t, err)
	require.Len(t, restored, 1)
	require.Equal(t, checks[0].Revision, restored[0].Revision)
	require.Equal(t, 2, restored[0].Expected.Tracks)
	require.NoError(t, s.ConfirmAlbum(t.Context(), restored[0], at.Add(2*time.Minute), 2, 2, AlbumMatch{}))
	rows, err := s.AlbumConfirmations(t.Context(), time.Time{})
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.Equal(t, "Artist", rows[0].ArtistName)
	require.Equal(t, "Album", rows[0].Title)
	require.Equal(t, plex.ID, rows[0].ServerID)
	require.Equal(t, at.Add(2*time.Minute), rows[0].ConfirmedAt)
}

func TestAlbumReadIndexesMigrateExistingLidarrEvents(t *testing.T) {
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "legacy.db"))
	require.NoError(t, err)
	defer func() { require.NoError(t, db.Close()) }()
	s := &Store{db: db, now: time.Now}
	require.NoError(t, s.migrate(t.Context(), migrationsBefore(t, 27)))
	_, err = db.ExecContext(t.Context(), `INSERT INTO connections (id,kind,name,url,profile_id,mapping_from,mapping_to,credential,revision,credential_revision,arr_generation)
 VALUES ('lidarr','lidarr','',X'00','','','',X'00','source','source',1), ('plex','plex','',X'00','','','',X'00','server','server',0)`)
	require.NoError(t, err)
	at := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	folder := "/Music/Artist/Album"
	payload := []byte(`{"album":{"mbId":" \tGROUP\n ","title":"Album"},"artist":{"mbId":"ARTIST","name":"Artist"}}`)
	// Seed a v26 event directly. Today's webhook writer requires the current queue schema.
	_, err = db.ExecContext(t.Context(), `INSERT INTO arr_events (connection_id,event_key,history_id,title_id,title_key,event_type,occurred_at,payload,backfill)
 VALUES ('lidarr',?,0,0,?,'Download',?,?,FALSE)`, lidarrEventKey(1, "Download", folder, "group"), folder, at.Format(time.RFC3339Nano), string(payload))
	require.NoError(t, err)
	require.NoError(t, s.migrate(t.Context(), migrations))
	enableAlbumConfirmation(t, s)
	plex := Connection{ID: "plex", Revision: "server", CredentialRevision: "server"}
	require.NoError(t, s.RecordAlbumRefreshSent(t.Context(), plex, folder, at, at))
	checks, err := s.AlbumChecks(t.Context())
	require.NoError(t, err)
	require.Len(t, checks, 1)
	require.Equal(t, "group", checks[0].ReleaseGroupID)
	require.NoError(t, s.ConfirmAlbum(t.Context(), checks[0], at.Add(time.Minute), 1, 1, AlbumMatch{}))
	rows, err := s.AlbumConfirmations(t.Context(), time.Time{})
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.Equal(t, "group", rows[0].ReleaseGroupID)
}

func enableAlbumConfirmation(t *testing.T, s *Store) {
	t.Helper()
	cipher, err := credentialCipher(filepath.Join(t.TempDir(), "legacy.db"), false)
	require.NoError(t, err)
	s.credentials = cipher
	hook := cipher.Seal(nil, nil, []byte(`{"Username":"fixture","PasswordHash":"fixture"}`), []byte("lidarr:webhook")) //nolint:gosec // NewGCMWithRandomNonce supplies the nonce.
	_, err = s.db.ExecContext(t.Context(), "UPDATE connections SET webhook_auth=? WHERE id='lidarr'", hook)
	require.NoError(t, err)
	_, err = s.db.ExecContext(t.Context(), `INSERT INTO connection_libraries (connection_id,id,name,paths,selected,type) VALUES ('plex','music','Music','["/Music"]',TRUE,'artist') ON CONFLICT DO NOTHING`)
	require.NoError(t, err)
	require.NoError(t, s.upgradeGroups(t.Context()))
}
