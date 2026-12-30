// SPDX-License-Identifier: GPL-2.0-or-later

package store_test

import (
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
	"github.com/curatebrr/curatebrr/internal/store/storetest"
)

func newMissFixture(t *testing.T) (sentFixture, store.RefreshConfirmation) {
	t.Helper()
	f := newSentFixture(t)
	f.advance(t, store.ConfirmationMismatch)
	return f, f.only(t)
}

func (f sentFixture) confirmation(t *testing.T, enabled bool) {
	t.Helper()
	settings, err := f.db.GroupSettings(t.Context())
	require.NoError(t, err)
	settings.Settings.Groups[groups.Refreshes].Options[groups.Confirmation] = enabled
	require.NoError(t, f.db.SaveGroupSettings(t.Context(), settings, settings.Settings))
}

func (f sentFixture) pending(t *testing.T) []store.PendingRefresh {
	t.Helper()
	pending, err := f.db.PendingRefreshes(t.Context())
	require.NoError(t, err)
	return pending
}

func TestComparisonConfirmsMissAndKeepsIt(t *testing.T) {
	for _, reportOnly := range []bool{false, true} {
		for _, confirmation := range []bool{false, true} {
			t.Run(map[bool]string{false: "normal", true: "report only"}[reportOnly]+map[bool]string{false: ", confirmation off"}[confirmation], func(t *testing.T) {
				f, missed := newMissFixture(t)
				f.reportOnly(t, reportOnly)
				f.confirmation(t, confirmation)
				require.NoError(t, f.db.Close())
				var err error
				f.db, err = storetest.Open(t.Context(), f.path)
				require.NoError(t, err)
				t.Cleanup(func() { require.NoError(t, f.db.Close()) })

				f.find(t, "movies", time.Hour)
				row := f.only(t)
				require.Equal(t, store.ConfirmationConfirmed, row.State)
				require.Equal(t, "compare", row.Origin)
				require.Equal(t, f.at.Add(time.Hour).UTC(), row.FinishedAt)
				require.Equal(t, missed.TargetRevision, row.TargetRevision, "the title keeps its delivery")
				require.Empty(t, row.Difference)
				require.NotNil(t, row.Earlier)
				earlier := missed
				earlier.TargetRevision = ""
				require.Equal(t, earlier, *row.Earlier)
				require.Empty(t, f.pending(t))
				require.Empty(t, f.held(t))

				f.find(t, "movies", 2*time.Hour)
				require.Equal(t, row, f.only(t), "a repeated match changes nothing")
			})
		}
	}
}

func TestComparisonWithoutProofKeepsMiss(t *testing.T) {
	file := store.LibraryFile{LibraryID: "movies", Path: "/media/Movies/One/one.mkv", Size: 10}
	with := func(change func(*store.LibraryFile)) []store.LibraryFile {
		changed := file
		change(&changed)
		return []store.LibraryFile{changed}
	}
	for _, tc := range []struct {
		name  string
		files []store.LibraryFile
	}{
		{"absent", nil},
		{"unknown size", with(func(f *store.LibraryFile) { f.Size = 0 })},
		{"another size", with(func(f *store.LibraryFile) { f.Size = 9 })},
		{"another path", with(func(f *store.LibraryFile) { f.Path = "/media/Movies/One/One.mkv" })},
		{"another folder", with(func(f *store.LibraryFile) { f.Path = "/media/Movies/Two/one.mkv" })},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, missed := newMissFixture(t)
			require.NoError(t, f.save(t, f.server, []store.ArrTitle{f.title}, tc.files, nil, false, f.at.Add(time.Hour), nil, ""))
			require.Equal(t, missed, f.only(t))
			require.Empty(t, f.pending(t))
		})
	}

	t.Run("still missing", func(t *testing.T) {
		f, missed := newMissFixture(t)
		f.lose(t, time.Hour)
		require.Equal(t, missed, f.only(t))
		require.Empty(t, f.pending(t))
	})
	t.Run("arr not read", func(t *testing.T) {
		f, missed := newMissFixture(t)
		require.NoError(t, f.db.SaveLibraryCompare(t.Context(), f.server, nil, f.firstFiles, nil, false, f.at.Add(time.Hour), "", nil, ""))
		require.Equal(t, missed, f.only(t))
	})
	t.Run("title not read", func(t *testing.T) {
		f, missed := newMissFixture(t)
		unread := f.title
		unread.FilesUnavailable = true
		require.NoError(t, f.save(t, f.server, []store.ArrTitle{unread}, f.firstFiles, nil, false, f.at.Add(time.Hour), nil, ""))
		require.Equal(t, missed, f.only(t))
	})
	t.Run("title left the arr", func(t *testing.T) {
		f, missed := newMissFixture(t)
		require.NoError(t, f.save(t, f.server, nil, f.firstFiles, nil, false, f.at.Add(time.Hour), nil, ""))
		require.Equal(t, missed, f.only(t))
	})
	t.Run("outdated", func(t *testing.T) {
		f, missed := newMissFixture(t)
		old := f.server
		f.editLibraries(t, append(slices.Clone(old.Libraries), store.Library{ID: "extra", Paths: []string{"/extra"}}), "movies")
		require.Error(t, f.save(t, old, []store.ArrTitle{f.title}, f.firstFiles, nil, false, f.at.Add(time.Hour), nil, ""))
		require.Equal(t, missed, f.only(t))
	})
}

func (f sentFixture) changeAndMiss(t *testing.T, event store.ArrEvent, files []store.ArrFile) store.RefreshConfirmation {
	t.Helper()
	f.title.Files = files
	event.Date, event.TitleID, event.TitleKey, event.HistoryID = f.at.Add(time.Minute), 1, f.title.Key, 2
	require.NoError(t, f.db.SaveArrPoll(t.Context(), f.source, event.Date, []store.ArrEvent{event}, []store.ArrTitle{f.title}, false))
	pending, err := f.db.PendingRefreshFolder(t.Context(), f.title.Path)
	require.NoError(t, err)
	targets, err := f.db.RefreshTargets(t.Context(), f.server, f.title.Path, pending)
	require.NoError(t, err)
	require.Len(t, targets, 1)
	targets[0].State, targets[0].Difference, targets[0].FinishedAt = store.ConfirmationMismatch, store.OldPathPresent, event.Date.UTC()
	require.NoError(t, f.db.RecordRefreshSent(t.Context(), f.server, targets, event.Date, false))
	require.NoError(t, f.db.CompleteRefresh(t.Context(), pending, []store.Connection{f.server}))
	return f.only(t)
}

func TestComparisonKeepsRemovalMiss(t *testing.T) {
	f := newSentFixture(t)
	missed := f.changeAndMiss(t, store.ArrEvent{Type: "movieFileDeleted", Payload: []byte(`{"data":{"deletedPath":"/media/Movies/One/one.mkv"}}`)}, nil)
	require.Empty(t, missed.Expected)
	require.Equal(t, store.ConfirmationMismatch, missed.State)
	other := store.ArrFile{Path: "/media/Movies/One/two.mkv", Size: 20}
	f.title.Files = []store.ArrFile{other}
	for i, files := range [][]store.LibraryFile{f.firstFiles, {{LibraryID: "movies", Path: other.Path, Size: other.Size}}} {
		require.NoError(t, f.save(t, f.server, []store.ArrTitle{f.title}, files, nil, false, f.at.Add(time.Duration(i+1)*time.Hour), nil, ""))
		require.Equal(t, missed.FinishedAt, f.only(t).FinishedAt)
		require.Equal(t, store.ConfirmationMismatch, f.only(t).State, "another file does not prove the removal")
	}
}

func TestComparisonKeepsRenameMissWhileOldPathRemains(t *testing.T) {
	f := newSentFixture(t)
	next := store.ArrFile{Path: "/media/Movies/One/renamed.mkv", Size: 10}
	missed := f.changeAndMiss(t, store.ArrEvent{Type: "movieFileRenamed", Payload: []byte(`{"data":{"sourcePath":"/media/Movies/One/one.mkv","path":"/media/Movies/One/renamed.mkv"}}`)}, []store.ArrFile{next})
	require.Equal(t, []string{"/media/Movies/One/one.mkv"}, missed.Absent)
	f.title.Files = []store.ArrFile{next}
	found := store.LibraryFile{LibraryID: "movies", Path: next.Path, Size: next.Size}
	require.NoError(t, f.save(t, f.server, []store.ArrTitle{f.title}, append(slices.Clone(f.firstFiles), found), nil, false, f.at.Add(time.Hour), nil, ""))
	require.Equal(t, missed, f.only(t))
	require.NoError(t, f.save(t, f.server, []store.ArrTitle{f.title}, []store.LibraryFile{found}, nil, false, f.at.Add(2*time.Hour), nil, ""))
	require.Equal(t, store.ConfirmationConfirmed, f.only(t).State)
}

func TestComparisonKeepsOwedWork(t *testing.T) {
	t.Run("new import", func(t *testing.T) {
		f, _ := newMissFixture(t)
		f.importFile(t, 2)
		pending := f.pending(t)
		require.Len(t, pending, 1)
		f.find(t, "movies", time.Hour)
		require.Equal(t, pending, f.pending(t))
		targets, err := f.db.RefreshTargets(t.Context(), f.server, f.title.Path, pending)
		require.NoError(t, err)
		require.Len(t, targets, 1)
	})
	t.Run("held", func(t *testing.T) {
		f, _ := newMissFixture(t)
		f.importFile(t, 2)
		pending := f.pending(t)
		require.NoError(t, f.db.HoldPendingRefresh(t.Context(), f.server, pending))
		require.NoError(t, f.db.CompleteRefresh(t.Context(), pending, []store.Connection{f.server}))
		held := f.held(t)
		require.Len(t, held, 1)
		f.find(t, "movies", time.Hour)
		require.Equal(t, held, f.held(t))
		targets, err := f.db.RefreshTargets(t.Context(), f.server, f.title.Path, nil)
		require.NoError(t, err)
		require.Len(t, targets, 1)
	})
	t.Run("owner retry", func(t *testing.T) {
		f, missed := newMissFixture(t)
		_, err := f.db.ResetMismatch(t.Context(), missed, time.Time{})
		require.NoError(t, err)
		reserved, held := f.only(t), f.held(t)
		require.Len(t, held, 1)
		f.find(t, "movies", time.Hour)
		require.Equal(t, reserved, f.only(t))
		require.Equal(t, held, f.held(t))
	})
}

func TestFoundMissIsRepairedWhenItsFileDisappearsAgain(t *testing.T) {
	f, _ := newMissFixture(t)
	f.find(t, "movies", time.Hour)
	require.Equal(t, store.ConfirmationConfirmed, f.only(t).State)
	f.lose(t, 2*time.Hour)
	pending := f.pending(t)
	require.Len(t, pending, 1)
	require.True(t, pending[0].CompareOnly)
	targets, err := f.db.RefreshTargets(t.Context(), f.server, f.title.Path, pending)
	require.NoError(t, err)
	require.Len(t, targets, 1)
}

func TestFoundMissIsShownWhenItsFileDisappearsInReportOnly(t *testing.T) {
	f, missed := newMissFixture(t)
	f.reportOnly(t, true)
	f.find(t, "movies", time.Hour)
	found := f.only(t)
	f.lose(t, 2*time.Hour)
	row := f.only(t)
	require.Equal(t, store.ConfirmationMismatch, row.State)
	require.NotNil(t, row.Earlier)
	require.Equal(t, store.ConfirmationConfirmed, row.Earlier.State)
	require.NotNil(t, row.Earlier.Earlier)
	require.Equal(t, missed.FinishedAt, row.Earlier.Earlier.FinishedAt)
	require.Empty(t, f.pending(t))
	f.find(t, "movies", 3*time.Hour)
	require.Equal(t, found, f.only(t))
}

func TestAnotherServersRepairLeavesFoundMissAlone(t *testing.T) {
	f, _ := newMissFixture(t)
	other, err := f.db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Refreshes: true}, Kind: "plex", URL: "http://plex", Name: "Other",
		Libraries: []store.Library{{ID: "movies", Type: "movie", Paths: []string{"/media/Movies"}}}, SelectedLibraries: []string{"movies"}}, "token")
	require.NoError(t, err)
	require.NoError(t, f.save(t, other, []store.ArrTitle{f.title}, f.firstFiles, nil, true, f.at.Add(time.Minute), nil, ""))
	f.find(t, "movies", time.Hour)
	miss := f.miss()
	miss.ServerID, miss.ServerRevision, miss.FinishedAt = other.ID, other.Revision, f.at.Add(2*time.Hour).UTC()
	require.NoError(t, f.save(t, other, []store.ArrTitle{f.title}, nil, []store.RefreshConfirmation{miss}, false, f.at.Add(2*time.Hour), nil, ""))
	pending := f.pending(t)
	require.Len(t, pending, 1)
	for id, want := range map[string]int{f.server.ID: 0, other.ID: 1} {
		server, err := f.db.Connection(t.Context(), id)
		require.NoError(t, err)
		targets, err := f.db.RefreshTargets(t.Context(), server, f.title.Path, pending)
		require.NoError(t, err)
		require.Len(t, targets, want, server.Kind)
	}
}
