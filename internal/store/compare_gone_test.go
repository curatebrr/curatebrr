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

// otherFile keeps the movies library from answering with nothing.
var otherFile = store.LibraryFile{LibraryID: "movies", Path: "/media/Movies/Two/two.mkv", Size: 20}

// otherTitle keeps the arr from answering with nothing.
var otherTitle = store.ArrTitle{ID: 2, Key: "/media/Movies/Two", Name: "Two", Path: "/media/Movies/Two", Files: []store.ArrFile{{Path: otherFile.Path, Size: otherFile.Size}}}

func newConfirmedFixture(t *testing.T) (sentFixture, store.RefreshConfirmation) {
	t.Helper()
	f := newSentFixture(t)
	f.advance(t, store.ConfirmationConfirmed)
	return f, f.only(t)
}

// emptied is the title after its arr stopped listing its file.
func (f sentFixture) emptied() store.ArrTitle {
	title := f.title
	title.Files = nil
	return title
}

func (f sentFixture) vanish(t *testing.T, after time.Duration) {
	t.Helper()
	require.NoError(t, f.save(t, f.server, []store.ArrTitle{f.emptied()}, []store.LibraryFile{otherFile}, nil, false, f.at.Add(after), nil, ""))
}

// shown returns the title's current state, or Unknown when newer evidence replaced it.
func (f sentFixture) shown(t *testing.T) store.ConfirmationState {
	t.Helper()
	rt, err := f.db.Runtime(t.Context())
	require.NoError(t, err)
	rows, err := f.db.CurrentRefreshes(t.Context(), rt, store.QueueScope{}, false)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	if rows[0].Superseded {
		return "unknown"
	}
	return rows[0].State
}

func (f sentFixture) history(t *testing.T) []store.ConfirmationState {
	t.Helper()
	rt, err := f.db.Runtime(t.Context())
	require.NoError(t, err)
	rows, err := f.db.RefreshHistory(t.Context(), rt, f.source.ID, f.server.ID, f.title.Key)
	require.NoError(t, err)
	states := make([]store.ConfirmationState, 0, len(rows))
	for _, row := range rows {
		states = append(states, row.State)
	}
	return states
}

func TestComparisonRetiresConfirmationGoneFromBothSides(t *testing.T) {
	const confirmed = store.ConfirmationConfirmed
	for _, reportOnly := range []bool{false, true} {
		for _, found := range []bool{false, true} {
			t.Run(map[bool]string{false: "normal", true: "report only"}[reportOnly]+map[bool]string{true: ", confirmed by a comparison"}[found], func(t *testing.T) {
				f, first := newConfirmedFixture(t)
				history := []store.ConfirmationState{confirmed}
				if found {
					f, _ = newMissFixture(t)
					f.find(t, "movies", time.Minute)
					first, history = f.only(t), []store.ConfirmationState{confirmed, store.ConfirmationMismatch}
				}
				f.reportOnly(t, reportOnly)
				for hour := range 2 {
					f.vanish(t, time.Duration(hour+1)*time.Hour)
					require.EqualValues(t, "unknown", f.shown(t))
					require.Equal(t, first, f.only(t), "the receipt stays as it was recorded")
					require.Equal(t, history, f.history(t))
					require.Empty(t, f.pending(t))
					require.Empty(t, f.held(t))
				}
				require.NoError(t, f.db.Close())
				var err error
				f.db, err = storetest.Open(t.Context(), f.path)
				require.NoError(t, err)
				t.Cleanup(func() { require.NoError(t, f.db.Close()) })
				require.EqualValues(t, "unknown", f.shown(t))

				f.find(t, "movies", 3*time.Hour)
				require.Equal(t, confirmed, f.shown(t), "a file that both sides list again is confirmed")
				require.Equal(t, slices.Concat([]store.ConfirmationState{confirmed}, history), f.history(t))
				again := f.only(t)
				require.Equal(t, "compare", again.Origin)
				require.Equal(t, f.at.Add(3*time.Hour).UTC(), again.FinishedAt)
				f.find(t, "movies", 4*time.Hour)
				require.Equal(t, again, f.only(t), "a repeated match changes nothing")
				f.vanish(t, 5*time.Hour)
				require.EqualValues(t, "unknown", f.shown(t))
				require.Empty(t, f.pending(t))
				require.Empty(t, f.held(t))
			})
		}
	}
}

func TestComparisonWithoutProofKeepsConfirmation(t *testing.T) {
	sibling := store.ArrFile{Path: "/media/Movies/One/two.mkv", Size: 20}
	for _, tc := range []struct {
		name   string
		titles func(sentFixture) []store.ArrTitle
		files  []store.LibraryFile
	}{
		{"server still lists it", func(f sentFixture) []store.ArrTitle { return []store.ArrTitle{f.emptied()} }, []store.LibraryFile{{LibraryID: "movies", Path: "/media/Movies/One/one.mkv", Size: 10}}},
		{"server lists it without a size", func(f sentFixture) []store.ArrTitle { return []store.ArrTitle{f.emptied()} }, []store.LibraryFile{{LibraryID: "movies", Path: "/media/Movies/One/one.mkv"}, otherFile}},
		{"arr still lists it", func(f sentFixture) []store.ArrTitle { return []store.ArrTitle{f.title} }, []store.LibraryFile{otherFile}},
		{"another file remains", func(f sentFixture) []store.ArrTitle {
			f.title.Files = []store.ArrFile{sibling}
			return []store.ArrTitle{f.title}
		}, []store.LibraryFile{{LibraryID: "movies", Path: sibling.Path, Size: sibling.Size}}},
		{"arr could not read the title", func(f sentFixture) []store.ArrTitle {
			title := f.emptied()
			title.FilesUnavailable = true
			return []store.ArrTitle{title}
		}, []store.LibraryFile{otherFile}},
		{"arr listed no titles", func(sentFixture) []store.ArrTitle { return nil }, []store.LibraryFile{otherFile}},
		{"both sides list it at another size", func(f sentFixture) []store.ArrTitle {
			f.title.Files = []store.ArrFile{{Path: f.title.Files[0].Path, Size: 12}}
			return []store.ArrTitle{f.title}
		}, []store.LibraryFile{{LibraryID: "movies", Path: "/media/Movies/One/one.mkv", Size: 12}}},
		{"library listed no files", func(f sentFixture) []store.ArrTitle { return []store.ArrTitle{f.emptied()} }, nil},
	} {
		for _, returned := range []bool{false, true} {
			t.Run(tc.name+map[bool]string{true: ", after the file returned"}[returned], func(t *testing.T) {
				f, before := newConfirmedFixture(t)
				if returned {
					f.vanish(t, time.Minute)
					f.find(t, "movies", 2*time.Minute)
					before = f.only(t)
					require.Equal(t, "compare", before.Origin)
				}
				for hour := range 2 {
					require.NoError(t, f.save(t, f.server, tc.titles(f), tc.files, nil, false, f.at.Add(time.Duration(hour+1)*time.Hour), nil, ""))
					require.Equal(t, store.ConfirmationConfirmed, f.shown(t))
					require.Equal(t, before, f.only(t))
					require.Empty(t, f.pending(t))
				}
			})
		}
	}

	t.Run("arr not read", func(t *testing.T) {
		f, before := newConfirmedFixture(t)
		require.NoError(t, f.db.SaveLibraryCompare(t.Context(), f.server, nil, []store.LibraryFile{otherFile}, nil, false, f.at.Add(time.Hour), "", nil, ""))
		require.Equal(t, store.ConfirmationConfirmed, f.shown(t))
		require.Equal(t, before, f.only(t))
	})
	t.Run("server paused", func(t *testing.T) {
		f, _ := newConfirmedFixture(t)
		settings, err := f.db.GroupSettings(t.Context())
		require.NoError(t, err)
		settings.Settings.Groups[groups.Refreshes].Options[groups.Comparison] = false
		require.NoError(t, f.db.SaveGroupSettings(t.Context(), settings, settings.Settings))
		require.ErrorIs(t, f.save(t, f.server, []store.ArrTitle{f.emptied()}, []store.LibraryFile{otherFile}, nil, false, f.at.Add(time.Hour), nil, ""), store.ErrPaused)
		require.Equal(t, store.ConfirmationConfirmed, f.shown(t))
	})
	t.Run("changed mapping", func(t *testing.T) {
		f, _ := newConfirmedFixture(t)
		moved := f.server
		moved.Mapping = store.PathMapping{From: "/media/Movies/One", To: "/media/Movies/Elsewhere"}
		require.NoError(t, f.save(t, moved, []store.ArrTitle{f.emptied()}, []store.LibraryFile{otherFile}, nil, false, f.at.Add(time.Hour), nil, ""))
		require.Equal(t, store.ConfirmationConfirmed, f.shown(t))
	})
	t.Run("outdated library selection", func(t *testing.T) {
		f, _ := newConfirmedFixture(t)
		old := f.server
		f.editLibraries(t, append(slices.Clone(old.Libraries), store.Library{ID: "extra", Paths: []string{"/extra"}}), "movies")
		require.Error(t, f.save(t, old, []store.ArrTitle{f.emptied()}, []store.LibraryFile{otherFile}, nil, false, f.at.Add(time.Hour), nil, ""))
		require.Equal(t, []store.ConfirmationState{store.ConfirmationConfirmed}, f.history(t))
	})
	t.Run("only another library listed files", func(t *testing.T) {
		f, _ := newConfirmedFixture(t)
		f.editLibraries(t, append(slices.Clone(f.server.Libraries), store.Library{ID: "tv", Type: "series", Paths: []string{"/media/TV"}}), "movies", "tv")
		f.deliver(t, 2)
		passes, err := f.db.PendingConfirmations(t.Context())
		require.NoError(t, err)
		require.Len(t, passes, 1)
		f.sent = passes[0]
		f.advance(t, store.ConfirmationConfirmed)
		require.NoError(t, f.save(t, f.server, []store.ArrTitle{f.emptied()}, []store.LibraryFile{{LibraryID: "tv", Path: "/media/TV/Show/1.mkv", Size: 1}}, nil, false, f.at.Add(time.Hour), nil, ""))
		require.Equal(t, store.ConfirmationConfirmed, f.shown(t))
	})
}

func TestReturnedFileLeavesOwedRefresh(t *testing.T) {
	f, _ := newConfirmedFixture(t)
	f.vanish(t, time.Hour)
	f.importFile(t, 2)
	pending := f.pending(t)
	require.Len(t, pending, 1)
	f.find(t, "movies", 2*time.Hour)
	require.Equal(t, pending, f.pending(t))
	require.EqualValues(t, "unknown", f.shown(t), "the new import has not been confirmed")
	targets, err := f.db.RefreshTargets(t.Context(), f.server, f.title.Path, pending)
	require.NoError(t, err)
	require.Len(t, targets, 1)

	require.NoError(t, f.db.HoldPendingRefresh(t.Context(), f.server, pending))
	require.NoError(t, f.db.CompleteRefresh(t.Context(), pending, []store.Connection{f.server}))
	held := f.held(t)
	require.Len(t, held, 1)
	f.find(t, "movies", 3*time.Hour)
	require.Equal(t, held, f.held(t))
	targets, err = f.db.RefreshTargets(t.Context(), f.server, f.title.Path, nil)
	require.NoError(t, err)
	require.Len(t, targets, 1)
}

func TestAnotherServerKeepsItsConfirmation(t *testing.T) {
	f, _ := newConfirmedFixture(t)
	other, err := f.db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Refreshes: true}, Kind: "plex", URL: "http://plex", Name: "Other",
		Libraries: []store.Library{{ID: "movies", Type: "movie", Paths: []string{"/media/Movies"}}}, SelectedLibraries: []string{"movies"}}, "token")
	require.NoError(t, err)
	f.importFile(t, 2)
	pending := f.pending(t)
	for _, server := range []store.Connection{f.server, other} {
		targets, err := f.db.RefreshTargets(t.Context(), server, f.title.Path, pending)
		require.NoError(t, err)
		require.Len(t, targets, 1)
		targets[0].Seen = f.title.Files
		targets[0].MarkConfirmed(f.at.Add(time.Minute).UTC())
		require.NoError(t, f.db.RecordRefreshSent(t.Context(), server, targets, f.at, false))
	}
	require.NoError(t, f.db.CompleteRefresh(t.Context(), pending, []store.Connection{f.server, other}))
	f.vanish(t, time.Hour)
	require.NoError(t, f.save(t, other, []store.ArrTitle{f.emptied()}, append(slices.Clone(f.firstFiles), otherFile), nil, false, f.at.Add(time.Hour), nil, ""))
	rt, err := f.db.Runtime(t.Context())
	require.NoError(t, err)
	rows, err := f.db.CurrentRefreshes(t.Context(), rt, store.QueueScope{}, false)
	require.NoError(t, err)
	require.Len(t, rows, 2)
	for _, row := range rows {
		require.Equal(t, row.ServerID == f.server.ID, row.Superseded)
	}
}
