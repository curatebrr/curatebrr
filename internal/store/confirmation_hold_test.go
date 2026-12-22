// SPDX-License-Identifier: GPL-2.0-or-later

package store

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/groups"
)

// sendImportRefresh records an arr import into folder from each source and the
// server's accepted refresh for it, returning the confirmations it now owes.
func sendImportRefresh(t *testing.T, db *Store, server Connection, folder string, at time.Time, sources ...Connection) []RefreshConfirmation {
	t.Helper()
	title := ArrTitle{ID: 1, Key: folder, Name: "One", Path: folder}
	event := ArrEvent{HistoryID: 1, TitleID: title.ID, TitleKey: folder, Type: "downloadFolderImported", Date: at, Payload: []byte(`{"data":{"importedPath":"` + folder + `/one.mkv"}}`)}
	for _, source := range sources {
		require.NoError(t, db.SaveArrPoll(t.Context(), source, at, []ArrEvent{event}, []ArrTitle{title}, false))
	}
	pending, err := db.PendingRefreshFolder(t.Context(), folder)
	require.NoError(t, err)
	targets, err := db.RefreshTargets(t.Context(), server, folder, pending)
	require.NoError(t, err)
	require.NoError(t, db.CompleteRefresh(t.Context(), pending, []Connection{server}))
	require.NoError(t, db.RecordRefreshSent(t.Context(), server, targets, at, false))
	owed, err := db.PendingConfirmations(t.Context())
	require.NoError(t, err)
	require.Len(t, owed, len(sources))
	return owed
}

func TestAdvanceConfirmationPreservesOtherHeldWork(t *testing.T) {
	for _, kind := range []string{"absent", "retry", "ordinary", "compare-only"} {
		t.Run(kind, func(t *testing.T) {
			db, err := openTestStore(t.Context(), filepath.Join(t.TempDir(), "hold.db"))
			require.NoError(t, err)
			t.Cleanup(func() { require.NoError(t, db.Close()) })
			server, err := db.CreateConnection(t.Context(), Connection{Uses: &groups.Uses{Refreshes: true}, Kind: "silo", Libraries: []Library{{ID: "films", Paths: []string{"/"}}}, SelectedLibraries: []string{"films"}, URL: "http://silo.invalid"}, "token")
			require.NoError(t, err)
			first, err := db.CreateConnection(t.Context(), Connection{Uses: &groups.Uses{Refreshes: true}, Kind: "radarr", URL: "http://first.invalid"}, "token")
			require.NoError(t, err)
			second, err := db.CreateConnection(t.Context(), Connection{Uses: &groups.Uses{Refreshes: true}, Kind: "radarr", URL: "http://second.invalid"}, "token")
			require.NoError(t, err)
			const folder = "/movies/one"
			at := time.Date(2026, 11, 5, 12, 0, 0, 0, time.UTC)
			owed := sendImportRefresh(t, db, server, folder, at, first, second)
			retry := func(previous RefreshConfirmation) {
				next := previous
				next.State, next.RetryAt = ConfirmationRetry, at.Add(time.Hour)
				changed, err := db.AdvanceConfirmation(t.Context(), previous, next)
				require.NoError(t, err)
				require.True(t, changed)
			}
			switch kind {
			case "retry":
				retry(owed[1])
			case "ordinary":
				require.NoError(t, db.HoldRefresh(t.Context(), server, folder, at.Add(time.Minute)))
			case "compare-only":
				// Silo holds a file in folder that no arr knows about.
				const name = folder + "/extra.mkv"
				extra := RefreshConfirmation{Origin: "compare", ServerID: server.ID, ServerRevision: server.Revision, ConnectionID: server.ID, TitleID: 99, ServerTitleID: "movie-99", Folder: folder, Title: ArrTitle{ID: 99, Key: name, Path: folder}, Absent: []string{name}, Removal: true, State: ConfirmationMismatch}
				require.NoError(t, db.SaveLibraryCompare(t.Context(), server, nil, nil, []RefreshConfirmation{extra}, false, at, at.Format(time.DateOnly), nil, ""))
			}
			if kind != "absent" {
				held, err := db.HeldRefresh(t.Context(), server.ID, folder)
				require.NoError(t, err)
				require.NotNil(t, held)
				require.Equal(t, kind == "retry", held.Retry)
				require.Equal(t, kind == "compare-only", held.CompareOnly)
			}
			retry(owed[0])
			held, err := db.HeldRefresh(t.Context(), server.ID, folder)
			require.NoError(t, err)
			require.NotNil(t, held)
			pureRetry := kind == "absent" || kind == "retry"
			require.Equal(t, pureRetry, held.Retry)
			require.False(t, held.CompareOnly)
			server.URL = "http://replacement.invalid"
			_, err = db.UpdateConnection(t.Context(), server, nil)
			require.NoError(t, err)
			claimed, err := db.ClaimHeldRefresh(t.Context(), *held)
			require.NoError(t, err)
			if pureRetry {
				require.Nil(t, claimed, "an obsolete pure retry can be discarded")
			} else {
				require.NotNil(t, claimed, "other held work must still be delivered")
			}
		})
	}
}
