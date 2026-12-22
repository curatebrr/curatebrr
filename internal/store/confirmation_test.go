// SPDX-License-Identifier: GPL-2.0-or-later

package store

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/groups"
)

func TestDailyScanAfterUsesConfiguredTimeZone(t *testing.T) {
	location, err := time.LoadLocation("America/New_York")
	require.NoError(t, err)
	s, err := openTestStore(t.Context(), filepath.Join(t.TempDir(), "daily.db"), WithLocation(location))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, s.Close()) })
	// The daily read lands just after 05:00 New York time.
	for _, tc := range []struct{ name, now, want string }{
		{"winter before five", "2026-11-06T04:00:00Z", "2026-11-06T10:00:00.000000001Z"},
		{"summer before five", "2026-07-06T08:59:59Z", "2026-07-06T09:00:00.000000001Z"},
		{"exactly five", "2026-11-06T10:00:00Z", "2026-11-07T10:00:00.000000001Z"},
		{"spring DST transition", "2027-03-14T04:00:00Z", "2027-03-14T09:00:00.000000001Z"},
		{"fall DST transition", "2026-11-01T03:00:00Z", "2026-11-01T10:00:00.000000001Z"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now, err := time.Parse(time.RFC3339, tc.now)
			require.NoError(t, err)
			want, err := time.Parse(time.RFC3339Nano, tc.want)
			require.NoError(t, err)
			got := s.AlbumDailyCheckAfter(now)
			require.Equal(t, want, got)
			require.Equal(t, time.UTC, got.Location())
		})
	}
}

// A single folder lookup must stay bounded even before SQLite collects
// statistics. Only the list of configured connections can be enumerated.
func TestRefreshTargetsLookUpOneFolder(t *testing.T) {
	ctx := t.Context()
	db, err := openTestStore(ctx, filepath.Join(t.TempDir(), "targets.db"))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	for _, tc := range []struct {
		name, query string
		args        []any
	}{
		{"arr", arrRefreshTargetsQuery, []any{"plex", "plex", "revision", "/movies/one"}},
		{"server", serverRefreshTargetsQuery, []any{"plex", "revision", "plex", "/movies/one"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rows, err := db.db.QueryContext(ctx, "EXPLAIN QUERY PLAN "+tc.query, tc.args...)
			require.NoError(t, err)
			var plan []string
			for rows.Next() {
				var id, parent, unused int
				var detail string
				require.NoError(t, rows.Scan(&id, &parent, &unused, &detail))
				plan = append(plan, detail)
			}
			require.NoError(t, rows.Err())
			require.NoError(t, rows.Close())
			paths := strings.Join(plan, "\n")
			require.Contains(t, paths, "SEARCH t ")
			require.Contains(t, paths, "(connection_id=? AND folder=?")
			require.Contains(t, paths, "SEARCH f ")
			if tc.name == "arr" {
				require.Contains(t, paths, "(connection_id=? AND arr_id=?)")
			}
		})
	}
}

func newPlexPass(t *testing.T) (*Store, Connection, RefreshConfirmation) {
	t.Helper()
	ctx := t.Context()
	db, err := openTestStore(ctx, filepath.Join(t.TempDir(), "receipt.db"))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	uses := &groups.Uses{Refreshes: true}
	plex, err := db.CreateConnection(ctx, Connection{Kind: "plex", Uses: uses, URL: "http://plex.invalid", Libraries: []Library{{ID: "movies", Paths: []string{"/movies"}}}, SelectedLibraries: []string{"movies"}}, "fixture")
	require.NoError(t, err)
	arr, err := db.CreateConnection(ctx, Connection{Kind: "radarr", Uses: uses, URL: "http://arr.invalid"}, "fixture")
	require.NoError(t, err)
	at := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	return db, plex, sendImportRefresh(t, db, plex, "/movies/one", at, arr)[0]
}

// A replacement can keep every SQL key and timestamp while an earlier
// pass is reading the server. Neither answer can consume the other pass.
func TestLatePassCannotConsumeReplacement(t *testing.T) {
	ctx := t.Context()
	db, plex, old := newPlexPass(t)
	at := old.FirstSentAt
	replacement := old
	replacement.Expected = []ArrFile{{Path: "/movies/one/new.mkv", Size: 210}}
	replacement.Title.Files = replacement.Expected
	// Legacy formatting must be accepted without re-encoding the captured row.
	data, err := json.MarshalIndent(replacement, "", "  ")
	require.NoError(t, err)
	_, err = db.db.ExecContext(ctx, "UPDATE refresh_confirmations SET record = ? WHERE server_id = ?", string(data), plex.ID)
	require.NoError(t, err)
	changed, err := db.DropConfirmation(ctx, old)
	require.NoError(t, err)
	require.False(t, changed)
	retry := old
	retry.State, retry.RetryAt = ConfirmationRetry, at.Add(time.Hour)
	changed, err = db.AdvanceConfirmation(ctx, old, retry)
	require.NoError(t, err)
	require.False(t, changed)
	due, err := db.PendingConfirmations(ctx)
	require.NoError(t, err)
	require.Len(t, due, 1)
	require.Equal(t, replacement.Expected, due[0].Expected)
	confirmed := due[0]
	confirmed.MarkConfirmed(at.Add(time.Hour))
	changed, err = db.AdvanceConfirmation(ctx, due[0], confirmed)
	require.NoError(t, err)
	require.True(t, changed)
}

func TestMixedRetryReceiptRequiresCurrentDelivery(t *testing.T) {
	for _, outcome := range []string{"accepted", "gone", "hold retired", "target replaced"} {
		t.Run(outcome, func(t *testing.T) {
			ctx := t.Context()
			db, plex, row := newPlexPass(t)
			retry := row
			retry.State, retry.RetryAt = ConfirmationRetry, row.FirstSentAt.Add(time.Hour)
			changed, err := db.AdvanceConfirmation(ctx, row, retry)
			require.NoError(t, err)
			require.True(t, changed)
			require.NoError(t, db.HoldRefresh(ctx, plex, row.Folder, retry.RetryAt))
			held, err := db.HeldRefresh(ctx, plex.ID, row.Folder)
			require.NoError(t, err)
			require.NotNil(t, held)
			require.False(t, held.Retry)
			held.MappedFolder = "/media/one"
			switch outcome {
			case "hold retired":
				require.NoError(t, db.CompleteHeldRefresh(ctx, plex, *held))
			case "target replaced":
				_, err = db.db.ExecContext(ctx, "UPDATE refresh_targets SET revision = ? WHERE connection_id = ?", "new", row.ConnectionID)
				require.NoError(t, err)
			}
			at := retry.RetryAt.Add(time.Minute)
			require.NoError(t, db.RecordRetrySent(ctx, plex, *held, at, outcome == "gone", nil))
			receipt, err := db.RetryReceipt(ctx, plex, held.MappedFolder)
			require.NoError(t, err)
			if outcome == "accepted" {
				require.Equal(t, at, receipt)
			} else {
				require.Zero(t, receipt)
			}
		})
	}
}

// A title with no remaining files still owns its deletion. A detached
// receipt or missing title has no inventory to support that action.
func TestLastRemovalNeedsCurrentTitle(t *testing.T) {
	ctx := t.Context()
	db, plex, row := newPlexPass(t)
	old := row.Folder + "/one.mkv"
	row.Expected = nil
	row.Absent = []string{old}
	row.State = ConfirmationMismatch
	row.Removal = true
	row.FinishedAt = row.FirstSentAt.Add(time.Hour)
	data, err := json.Marshal(row)
	require.NoError(t, err)
	_, err = db.db.ExecContext(ctx, "UPDATE refresh_confirmations SET record=?, state='mismatch' WHERE server_id=?", string(data), plex.ID)
	require.NoError(t, err)
	_, err = db.db.ExecContext(ctx, "UPDATE refresh_targets SET revision='new' WHERE connection_id=?", row.ConnectionID)
	require.NoError(t, err)
	for _, tc := range []struct {
		name, files                   string
		removed, detached, superseded bool
	}{
		{"empty inventory", "[]", false, false, false},
		{"adopted path", `[{"Path":"/movies/one/one.mkv","Size":123}]`, false, false, true},
		{"removed title", "[]", true, false, true},
		{"detached", "[]", false, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			revision := row.TargetRevision
			if tc.detached {
				revision = ""
			}
			_, err := db.db.ExecContext(ctx, "UPDATE refresh_confirmations SET target_revision=? WHERE server_id=?", revision, plex.ID)
			require.NoError(t, err)
			_, err = db.db.ExecContext(ctx, "UPDATE arr_titles SET files=?, removed=? WHERE connection_id=? AND arr_id=?", tc.files, tc.removed, row.ConnectionID, row.TitleID)
			require.NoError(t, err)
			snapshot, err := db.RefreshConfirmationSnapshot(ctx)
			require.NoError(t, err)
			require.Len(t, snapshot, 1)
			require.Equal(t, tc.superseded, snapshot[0].Superseded)
		})
	}
}
