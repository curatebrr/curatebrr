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

func TestTokenRotationFencesConfirmationRead(t *testing.T) {
	db, err := openTestStore(t.Context(), filepath.Join(t.TempDir(), "fence.db"))
	require.NoError(t, err)
	defer func() { require.NoError(t, db.Close()) }()
	server, err := db.CreateConnection(t.Context(), Connection{Uses: &groups.Uses{Requests: true, Playback: true, Refreshes: true}, Kind: "silo", Libraries: []Library{{ID: "films", Paths: []string{"/media"}}}, SelectedLibraries: []string{"films"}}, "old")
	require.NoError(t, err)
	source, err := db.CreateConnection(t.Context(), Connection{Uses: &groups.Uses{Requests: true, Refreshes: true}, Kind: "radarr"}, "key")
	require.NoError(t, err)
	rows := sendImportRefresh(t, db, server, "/media/title", time.Now(), source)
	_, err = db.UpdateConnection(t.Context(), server, new("new"))
	require.NoError(t, err)
	next := rows[0]
	next.MarkConfirmed(time.Now())
	changed, err := db.AdvanceConfirmation(t.Context(), rows[0], next)
	require.NoError(t, err)
	require.False(t, changed)
	changed, err = db.DropConfirmation(t.Context(), rows[0])
	require.NoError(t, err)
	require.False(t, changed)
	current, err := db.PendingConfirmations(t.Context())
	require.NoError(t, err)
	require.Len(t, current, 1)
	next = current[0]
	next.MarkConfirmed(time.Now())
	changed, err = db.AdvanceConfirmation(t.Context(), current[0], next)
	require.NoError(t, err)
	require.True(t, changed)
}

func TestCredentialRevisionMigrationAndRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "upgrade.db")
	db, err := sql.Open("sqlite", path)
	require.NoError(t, err)
	s := &Store{db: db}
	require.NoError(t, s.migrate(t.Context(), migrationsBefore(t, 24)))
	_, err = db.ExecContext(t.Context(), `INSERT INTO connections (id,kind,name,url,profile_id,mapping_from,mapping_to,credential,revision) VALUES ('server','plex','Server',X'00','','','',X'00','evidence')`)
	require.NoError(t, err)
	_, err = db.ExecContext(t.Context(), `INSERT INTO library_compare_attempts (server_id,server_revision,attempted_at) VALUES ('server','evidence','2026-11-29T00:00:00Z')`)
	require.NoError(t, err)
	require.NoError(t, s.migrate(t.Context(), migrations))
	server := Connection{ID: "server", Revision: "evidence", CredentialRevision: "evidence"}
	attemptedAt := time.Date(2026, 11, 29, 0, 0, 0, 0, time.UTC)
	attempt, interrupted, err := s.LibraryCompareAttempt(t.Context(), server)
	require.NoError(t, err)
	require.False(t, interrupted, "an upgrade is not a credential edit")
	require.Equal(t, attemptedAt, attempt)
	require.NoError(t, db.Close())

	db, err = sql.Open("sqlite", path)
	require.NoError(t, err)
	defer func() { require.NoError(t, db.Close()) }()
	s = &Store{db: db}
	require.NoError(t, s.migrate(t.Context(), migrations))
	_, interrupted, err = s.LibraryCompareAttempt(t.Context(), server)
	require.NoError(t, err)
	require.False(t, interrupted)
	// Completing needs the connection's migrated credential revision to match the attempt's.
	require.NoError(t, s.CompleteLibraryCompareAttempt(t.Context(), server, attemptedAt))
	attempt, _, err = s.LibraryCompareAttempt(t.Context(), server)
	require.NoError(t, err)
	require.Zero(t, attempt)
}

func TestCredentialRevisionEditKinds(t *testing.T) {
	for _, edit := range []string{"credential", "same credential", "name", "kind", "profile", "URL", "mapping", "libraries", "library ID", "library type", "selection"} {
		t.Run(edit, func(t *testing.T) {
			db, err := openTestStore(t.Context(), filepath.Join(t.TempDir(), "edit.db"))
			require.NoError(t, err)
			defer func() { require.NoError(t, db.Close()) }()
			before, err := db.CreateConnection(t.Context(), Connection{Uses: &groups.Uses{Requests: true, Playback: true, Refreshes: true}, Kind: "silo", URL: "http://server.invalid", Libraries: []Library{{ID: "movies", Paths: []string{"/media"}}}, SelectedLibraries: []string{"movies"}}, "old")
			require.NoError(t, err)
			require.NotEmpty(t, before.CredentialRevision)
			c := before
			var key *string
			switch edit {
			case "credential":
				key = new("new")
			case "same credential":
				key = new("old")
			case "name":
				c.Name = "New name"
			case "kind":
				c.Kind = "plex"
			case "profile":
				c.ProfileID = "other"
			case "URL":
				c.URL = "http://replacement.invalid"
			case "mapping":
				c.Mapping = PathMapping{From: "/arr", To: "/media"}
			case "libraries":
				c.Libraries = []Library{{ID: "movies", Paths: []string{"/other"}}}
			case "library ID":
				c.Libraries = []Library{{ID: "other", Paths: []string{"/media"}}}
				c.SelectedLibraries = []string{"other"}
			case "library type":
				c.Libraries = []Library{{ID: "movies", Type: "series", Paths: []string{"/media"}}}
			case "selection":
				c.SelectedLibraries = nil
			}
			after, err := db.UpdateConnection(t.Context(), c, key)
			require.NoError(t, err)
			switch edit {
			case "credential", "same credential":
				require.Equal(t, before.Revision, after.Revision)
				require.NotEqual(t, before.CredentialRevision, after.CredentialRevision)
			case "name":
				require.Equal(t, before.Revision, after.Revision)
				require.Equal(t, before.CredentialRevision, after.CredentialRevision)
			default:
				require.NotEqual(t, before.Revision, after.Revision)
				require.NotEqual(t, before.CredentialRevision, after.CredentialRevision)
			}
		})
	}
}

func TestTokenRotationFencesOutageAcknowledgement(t *testing.T) {
	db, err := openTestStore(t.Context(), filepath.Join(t.TempDir(), "outage.db"))
	require.NoError(t, err)
	defer func() { require.NoError(t, db.Close()) }()
	server, err := db.CreateConnection(t.Context(), Connection{Uses: &groups.Uses{Requests: true, Playback: true, Refreshes: true}, Kind: "silo"}, "old")
	require.NoError(t, err)
	destination, err := db.CreateConnection(t.Context(), Connection{Uses: &groups.Uses{Requests: true, Playback: true, Refreshes: true}, Kind: "discord"}, "old")
	require.NoError(t, err)
	require.NoError(t, db.SaveServerHealth(t.Context(), server, ServerHealth{OutageID: "outage", Unhealthy: true}))
	deliveries, err := db.OutageDeliveries(t.Context(), server, "outage")
	require.NoError(t, err)
	require.Len(t, deliveries, 1)
	deliveries[0].DownDelivered = true
	_, err = db.UpdateConnection(t.Context(), destination, new("new"))
	require.NoError(t, err)
	require.ErrorIs(t, db.SaveOutageDelivery(t.Context(), server, deliveries[0]), ErrConnectionChanged)
	current, err := db.OutageDeliveries(t.Context(), server, "outage")
	require.NoError(t, err)
	require.Len(t, current, 1)
	require.False(t, current[0].DownDelivered)
	current[0].DownDelivered = true
	require.NoError(t, db.SaveOutageDelivery(t.Context(), server, current[0]))
	health, err := db.ServerHealth(t.Context(), server.ID)
	require.NoError(t, err)
	require.True(t, health.DownEmitted)
	_, err = db.UpdateConnection(t.Context(), server, new("new"))
	require.NoError(t, err)
	require.ErrorIs(t, db.SaveOutageDelivery(t.Context(), server, current[0]), ErrConnectionChanged)
}
