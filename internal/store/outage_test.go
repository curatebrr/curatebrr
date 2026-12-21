// SPDX-License-Identifier: GPL-2.0-or-later

package store

import (
	"database/sql"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestOutageMigrationPreservesAcknowledgedDownsAndRetainedRecoveries(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	require.NoError(t, err)
	db.SetMaxOpenConns(1)
	defer func() { require.NoError(t, db.Close()) }()
	s := &Store{db: db}
	require.NoError(t, s.migrate(t.Context(), migrationsBefore(t, 15)))
	for _, c := range []Connection{{ID: "media", Kind: "plex"}, {ID: "a", Kind: "discord"}, {ID: "b", Kind: "discord"}} {
		_, err = db.ExecContext(t.Context(), `INSERT INTO connections
			(id, kind, name, url, profile_id, mapping_from, mapping_to, credential, revision)
			VALUES (?, ?, '', ?, '', '', '', ?, 'one')`, c.ID, c.Kind, []byte("url"), []byte("credential"))
		require.NoError(t, err)
	}
	_, err = db.ExecContext(t.Context(), `INSERT INTO server_health
		(connection_id, connection_revision, outage_id, down_emitted) VALUES ('media', 'one', 'active', TRUE)`)
	require.NoError(t, err)
	_, err = db.ExecContext(t.Context(), `INSERT INTO health_recovered
		(connection_id, outage_id, available_since) VALUES ('media', 'previous', '2026-11-05T12:00:00Z')`)
	require.NoError(t, err)
	require.NoError(t, s.migrate(t.Context(), migrations))
	c := Connection{ID: "media", Revision: "one", CredentialRevision: "one"}
	deliveries, err := s.OutageDeliveries(t.Context(), c, "active")
	require.NoError(t, err)
	require.Len(t, deliveries, 2, "known active Downs must not repeat after upgrade")
	for _, d := range deliveries {
		require.Equal(t, "previous", d.OutageID)
		require.True(t, d.Recovered)
		d.RecoveredDelivered = true
		require.NoError(t, s.SaveOutageDelivery(t.Context(), c, d))
	}
	h, err := s.ServerHealth(t.Context(), c.ID)
	require.NoError(t, err)
	require.Empty(t, h.PendingRecovered)
	h.OutageID, h.DownEmitted = "", false
	require.NoError(t, s.SaveServerHealth(t.Context(), c, h))
	deliveries, err = s.OutageDeliveries(t.Context(), c, "")
	require.NoError(t, err)
	require.Len(t, deliveries, 2, "both migrated active Downs must retain their Recovered")
	for _, d := range deliveries {
		require.Equal(t, "active", d.OutageID)
		require.True(t, d.Recovered)
		d.RecoveredDelivered = true
		require.NoError(t, s.SaveOutageDelivery(t.Context(), c, d))
	}
	deliveries, err = s.OutageDeliveries(t.Context(), c, "")
	require.NoError(t, err)
	require.Empty(t, deliveries)
}
