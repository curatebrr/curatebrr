// SPDX-License-Identifier: GPL-2.0-or-later

package store_test

import (
	"database/sql"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
	"github.com/curatebrr/curatebrr/internal/store/storetest"
)

// v0.2.6 opens this schema and completes comparisons without naming gaps. The
// rows it leaves behind describe an older comparison, so they no longer count.
func TestCompareGapsOnlyDescribeTheirOwnComparison(t *testing.T) {
	f := newSentFixture(t)
	titles := []store.ArrTitle{f.title}
	require.NoError(t, f.save(t, f.server, titles, f.firstFiles, nil, false, f.at.Add(time.Hour), nil, ""))
	require.NoError(t, f.save(t, f.server, titles, nil, nil, false, f.at.Add(2*time.Hour), nil, ""))
	last, err := f.db.LibraryCompare(t.Context(), f.server.ID)
	require.NoError(t, err)
	require.Equal(t, []store.CompareGap{{ConnectionID: f.server.ID, LibraryID: "movies", ListedBefore: true, Expected: true, AnsweredAt: f.at.Add(time.Hour).UTC()}}, last.Gaps)
	require.Equal(t, f.at.Add(time.Hour).UTC(), last.AnsweredAt(f.source.ID, []string{"movies"}))
	require.Equal(t, last.CompletedAt, last.AnsweredAt(f.source.ID, []string{"tv"}))
	require.False(t, last.Answered(f.source.ID, "movies"))
	require.True(t, last.Answered(f.source.ID, "tv"))
	files, err := f.db.LibraryFiles(t.Context(), f.server.ID)
	require.NoError(t, err)
	require.Len(t, files, 1, "the last files that Silo listed stay on record")

	require.NoError(t, f.db.Close())
	old, err := sql.Open("sqlite", f.path)
	require.NoError(t, err)
	_, err = old.ExecContext(t.Context(), "UPDATE library_compares SET completed_at = ?", f.at.Add(3*time.Hour).UTC().Format(time.RFC3339Nano))
	require.NoError(t, err)
	require.NoError(t, old.Close())
	f.db, err = storetest.Open(t.Context(), f.path)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, f.db.Close()) })
	last, err = f.db.LibraryCompare(t.Context(), f.server.ID)
	require.NoError(t, err)
	require.Empty(t, last.Gaps)
	require.True(t, last.Answered(f.source.ID, "movies"))
}

// Outside comparison the arr poller reads full lists only to restore titles
// after a pause. A list without files there must not look like removals, and the
// next comparison still has to see which files the arr stopped naming.
func TestRestoredInventoryWithoutFilesProvesNothing(t *testing.T) {
	bare := newSentFixture(t).title
	bare.Files = nil
	for name, titles := range map[string][]store.ArrTitle{"no titles": nil, "titles without files": {bare}} {
		t.Run(name, func(t *testing.T) { restoreWithoutFiles(t, titles) })
	}
}

func restoreWithoutFiles(t *testing.T, titles []store.ArrTitle) {
	t.Helper()
	f := newSentFixture(t)
	f.advance(t, store.ConfirmationConfirmed)
	confirmed := f.only(t)
	settings, err := f.db.GroupSettings(t.Context())
	require.NoError(t, err)
	settings.Settings.Connections[f.source.ID] = groups.Uses{}
	require.NoError(t, f.db.SaveGroupSettings(t.Context(), settings, settings.Settings))
	settings, err = f.db.GroupSettings(t.Context())
	require.NoError(t, err)
	settings.Settings.Connections[f.source.ID] = groups.Uses{Refreshes: true}
	require.NoError(t, f.db.SaveGroupSettings(t.Context(), settings, settings.Settings))
	due, err := f.db.InventoryDue(t.Context(), f.source.ID)
	require.NoError(t, err)
	require.True(t, due)
	observed, err := f.db.RuntimeHistory(t.Context())
	require.NoError(t, err)
	source, err := f.db.Connection(t.Context(), f.source.ID)
	require.NoError(t, err)
	before, err := f.db.ArrTitles(t.Context(), f.source.ID)
	require.NoError(t, err)
	require.NoError(t, f.db.RestoreInventory(t.Context(), source, titles, observed))
	after, err := f.db.ArrTitles(t.Context(), f.source.ID)
	require.NoError(t, err)
	require.Equal(t, before, after)
	due, err = f.db.InventoryDue(t.Context(), f.source.ID)
	require.NoError(t, err)
	require.True(t, due, "the next poll reads it again")
	require.Empty(t, f.pending(t))
	require.Empty(t, f.held(t))
	require.Equal(t, confirmed, f.only(t))

	// Its next list with files ends the wait, also without any comparison.
	require.NoError(t, f.db.RestoreInventory(t.Context(), source, []store.ArrTitle{otherTitle}, observed))
	after, err = f.db.ArrTitles(t.Context(), f.source.ID)
	require.NoError(t, err)
	require.Len(t, after, 2)
	require.True(t, after[0].Removed)
	require.False(t, after[1].Removed)
	due, err = f.db.InventoryDue(t.Context(), f.source.ID)
	require.NoError(t, err)
	require.False(t, due)
}
