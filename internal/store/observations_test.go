// SPDX-License-Identifier: GPL-2.0-or-later

package store

import (
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestObservationMigration(t *testing.T) {
	ctx := t.Context()
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "history.db"))
	require.NoError(t, err)
	defer func() { require.NoError(t, db.Close()) }()
	db.SetMaxOpenConns(1)
	s := &Store{db: db}
	_, err = db.ExecContext(ctx, "PRAGMA foreign_keys=ON")
	require.NoError(t, err)
	require.NoError(t, s.migrate(ctx, migrationsBefore(t, 48)))
	linkUser(t, s, "one", "Pat")
	_, err = db.ExecContext(ctx, `
 INSERT INTO linked_accounts(id,user_id,server_kind,server_id,account_id,name,created_at) VALUES(6,'one','plex','','user','Pat','2026-01-01');
 INSERT INTO linked_viewers(account_id,server_kind,server_id,native_id,server_name,name) VALUES(6,'plex','home','user','Home','Pat');
 INSERT INTO watch_people(id,user_id,name,created_at) VALUES(8,'one','Pat','2026-01-01');
 INSERT INTO watch_viewers(id,person_id,server_kind,server_id,native_id,name,first_seen_at,last_seen_at)
 VALUES(11,8,'plex','home','user','Pat','2026-01-01','2026-01-02'),
       (13,NULL,'silo','home','user','Pat','2026-01-01','2026-01-02');
 INSERT INTO watch_plays(id,server_kind,server_id,native_id,source,viewer_id,started_at,ended_at,watched_seconds,library_id)
 VALUES(100,'plex','home','1','recorder',11,'2026-01-01','2026-01-02',10.5,'7'),
       (101,'plex','home','2','tautulli',11,'2026-01-01','2026-01-02',NULL,NULL),
       (102,'silo','home','1','silo',13,'2026-01-01','2026-01-02',120,'7')`)
	require.NoError(t, err)
	before, err := s.Plays(ctx, 10, nil)
	require.NoError(t, err)
	require.Len(t, before, 3)
	require.NoError(t, s.migrate(ctx, migrations))
	after, err := s.Plays(ctx, 10, nil)
	require.NoError(t, err)
	require.Equal(t, before, after)
	var person, count int
	require.NoError(t, db.QueryRowContext(ctx, `SELECT p.id FROM watch_people p JOIN watch_viewers v ON p.id=v.person_id JOIN linked_viewers l USING(server_kind,server_id,native_id) WHERE l.account_id=6`).Scan(&person))
	require.Equal(t, 8, person)
	require.NoError(t, db.QueryRowContext(ctx, "SELECT COUNT(*) FROM pragma_foreign_key_check").Scan(&count))
	require.Zero(t, count)
	_, err = db.ExecContext(ctx, "INSERT INTO watch_devices(viewer_id,device_id,play_id) VALUES(11,'screen',999)")
	require.ErrorContains(t, err, "FOREIGN KEY")
}
