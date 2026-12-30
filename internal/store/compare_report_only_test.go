// SPDX-License-Identifier: GPL-2.0-or-later

package store_test

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
)

// sentFixture is one import delivered to Silo, before any confirmation pass.
type sentFixture struct {
	compareFixture
	sent store.RefreshConfirmation
}

func newSentFixture(t *testing.T) sentFixture {
	t.Helper()
	f := sentFixture{compareFixture: newCompareFixture(t)}
	f.at = f.db.RequestTime()
	f.deliver(t, 1)
	rows, err := f.db.PendingConfirmations(t.Context())
	require.NoError(t, err)
	require.Len(t, rows, 1)
	f.sent = rows[0]
	return f
}

func (f sentFixture) importFile(t *testing.T, id int64) {
	t.Helper()
	event := store.ArrEvent{Type: "downloadFolderImported", Date: f.at, TitleID: 1, TitleKey: f.title.Key, HistoryID: id, Payload: []byte(`{"data":{"importedPath":"/media/Movies/One/one.mkv"}}`)}
	require.NoError(t, f.db.SaveArrPoll(t.Context(), f.source, f.at, []store.ArrEvent{event}, []store.ArrTitle{f.title}, false))
}

func (f sentFixture) deliver(t *testing.T, id int64) {
	t.Helper()
	f.importFile(t, id)
	pending, err := f.db.PendingRefreshFolder(t.Context(), f.title.Path)
	require.NoError(t, err)
	targets, err := f.db.RefreshTargets(t.Context(), f.server, f.title.Path, pending)
	require.NoError(t, err)
	require.Len(t, targets, 1)
	require.NoError(t, f.db.RecordRefreshSent(t.Context(), f.server, targets, f.at, false))
	require.NoError(t, f.db.CompleteRefresh(t.Context(), pending, []store.Connection{f.server}))
}

func (f sentFixture) advance(t *testing.T, state store.ConfirmationState) store.RefreshConfirmation {
	t.Helper()
	next := f.sent
	switch state {
	case store.ConfirmationConfirmed:
		next.Seen = next.Expected
		next.MarkConfirmed(f.at.Add(time.Minute).UTC())
	case store.ConfirmationRetry:
		next.State, next.RetryAt = state, f.at.Add(time.Minute).UTC()
	default:
		next.State, next.FinishedAt = state, f.at.Add(time.Minute).UTC()
	}
	changed, err := f.db.AdvanceConfirmation(t.Context(), f.sent, next)
	require.NoError(t, err)
	require.True(t, changed)
	return next
}

func (f sentFixture) reportOnly(t *testing.T, enabled bool) {
	t.Helper()
	settings, err := f.db.GroupSettings(t.Context())
	require.NoError(t, err)
	settings.Settings.Groups[groups.Refreshes].Options[groups.ReportOnly] = enabled
	require.NoError(t, f.db.SaveGroupSettings(t.Context(), settings, settings.Settings))
}

func (f sentFixture) miss() store.RefreshConfirmation {
	return store.RefreshConfirmation{Origin: "compare", LibraryID: "movies", Difference: store.ProvenMissing, ServerID: f.server.ID, ServerRevision: f.server.Revision,
		ConnectionID: f.source.ID, SourceKind: "radarr", TitleID: f.title.ID, Title: f.title, Folder: f.title.Path, Expected: f.title.Files, State: store.ConfirmationMismatch, TargetRevision: "compare"}
}

func (f sentFixture) lose(t *testing.T, after time.Duration) {
	t.Helper()
	miss := f.miss()
	miss.FinishedAt = f.at.Add(after).UTC()
	require.NoError(t, f.save(t, f.server, []store.ArrTitle{f.title}, nil, []store.RefreshConfirmation{miss}, false, f.at.Add(after), nil, ""))
}

// find saves a comparison that matches the title's file in the named library.
func (f sentFixture) find(t *testing.T, library string, after time.Duration) {
	t.Helper()
	files := slices.Clone(f.firstFiles)
	files[0].LibraryID = library
	require.NoError(t, f.save(t, f.server, []store.ArrTitle{f.title}, files, nil, false, f.at.Add(after), nil, ""))
}

func (f *sentFixture) editLibraries(t *testing.T, libraries []store.Library, selected ...string) {
	t.Helper()
	f.server.Libraries, f.server.SelectedLibraries = libraries, selected
	var err error
	f.server, err = f.db.UpdateConnection(t.Context(), f.server, nil)
	require.NoError(t, err)
}

func (f sentFixture) only(t *testing.T) store.RefreshConfirmation {
	t.Helper()
	rows, err := f.db.RefreshConfirmations(t.Context())
	require.NoError(t, err)
	require.Len(t, rows, 1)
	return rows[0]
}

func (f sentFixture) held(t *testing.T) []store.HeldRefresh {
	t.Helper()
	held, err := f.db.HeldRefreshes(t.Context())
	require.NoError(t, err)
	return held
}

func TestReportOnlyMissPreservesPassInProgress(t *testing.T) {
	for _, state := range []store.ConfirmationState{store.ConfirmationPending, store.ConfirmationRetry} {
		t.Run(string(state), func(t *testing.T) {
			f := newSentFixture(t)
			if state == store.ConfirmationRetry {
				f.advance(t, state)
			}
			before, held := f.only(t), f.held(t)
			f.reportOnly(t, true)
			f.lose(t, time.Hour)
			require.Equal(t, before, f.only(t))
			require.Equal(t, held, f.held(t))
		})
	}
}

func TestReportOnlyMissAndOwnerReservation(t *testing.T) {
	f := newSentFixture(t)
	confirmed := f.advance(t, store.ConfirmationConfirmed)
	f.reportOnly(t, true)
	f.lose(t, time.Hour)
	id := store.UIRefreshTitleID(confirmed)
	missed, err := f.db.ManualRefreshTarget(t.Context(), f.server.ID, id)
	require.NoError(t, err)
	require.Equal(t, store.ConfirmationMismatch, missed.State)
	_, err = f.db.ResetMismatch(t.Context(), missed, time.Time{})
	require.ErrorIs(t, err, store.ErrNotMismatch, "Report only accepts no owner refresh")
	require.Empty(t, f.held(t))

	f.reportOnly(t, false)
	_, err = f.db.ResetMismatch(t.Context(), missed, time.Time{})
	require.NoError(t, err)
	reserved, held := f.only(t), f.held(t)
	require.Equal(t, store.ConfirmationPending, reserved.State)
	require.Len(t, held, 1)
	f.lose(t, 2*time.Hour)
	require.Equal(t, reserved, f.only(t))
	require.Equal(t, held, f.held(t))
	f.find(t, "movies", 2*time.Hour+time.Minute)
	require.Equal(t, reserved, f.only(t), "a returned file does not cancel the owner's refresh")
	require.Equal(t, held, f.held(t))
	pending, err := f.db.PendingRefreshes(t.Context())
	require.NoError(t, err)
	require.Empty(t, pending)
	restored, err := f.db.RestoreManualMismatch(t.Context(), f.server, held[0])
	require.NoError(t, err)
	require.True(t, restored)
	require.Equal(t, missed, f.only(t), "a rejected refresh restores the reported miss")
}

// reserve leaves a confirmed file's miss waiting for the owner's refresh.
func (f sentFixture) reserve(t *testing.T) {
	t.Helper()
	confirmed := f.advance(t, store.ConfirmationConfirmed)
	f.reportOnly(t, true)
	f.lose(t, time.Hour)
	f.reportOnly(t, false)
	missed, err := f.db.ManualRefreshTarget(t.Context(), f.server.ID, store.UIRefreshTitleID(confirmed))
	require.NoError(t, err)
	_, err = f.db.ResetMismatch(t.Context(), missed, time.Time{})
	require.NoError(t, err)
	require.Len(t, f.held(t), 1)
}

func (f sentFixture) compareAgain(t *testing.T, returned bool, after time.Duration) {
	t.Helper()
	if returned {
		f.find(t, "movies", after)
	} else {
		f.lose(t, after)
	}
}

func TestReservedMissStartsOnePassAfterLibraryEdit(t *testing.T) {
	for _, returned := range []bool{false, true} {
		t.Run(fmt.Sprintf("file returned %t", returned), func(t *testing.T) {
			f := newSentFixture(t)
			f.reserve(t)
			reserved := f.only(t)
			f.editLibraries(t, append(slices.Clone(f.server.Libraries), store.Library{ID: "extra", Paths: []string{"/extra"}}), "movies")
			f.compareAgain(t, returned, 2*time.Hour)
			require.Equal(t, reserved, f.only(t))
			held := f.held(t)
			require.Len(t, held, 1)
			targets, err := f.db.RefreshTargets(t.Context(), f.server, f.title.Path, nil)
			require.NoError(t, err)
			require.Len(t, targets, 1)
			require.NoError(t, f.db.RecordRefreshSent(t.Context(), f.server, targets, f.at.Add(3*time.Hour), false))
			require.NoError(t, f.db.CompleteHeldRefresh(t.Context(), f.server, held[0]))
			passes, err := f.db.PendingConfirmations(t.Context())
			require.NoError(t, err)
			require.Len(t, passes, 1)
		})
	}
}

// Report only sends nothing, so a reserved refresh cannot hide the miss.
func TestReportOnlyCancelsReservedMiss(t *testing.T) {
	for _, edited := range []bool{false, true} {
		for _, returned := range []bool{false, true} {
			t.Run(fmt.Sprintf("edited libraries %t, file returned %t", edited, returned), func(t *testing.T) {
				f := newSentFixture(t)
				f.reserve(t)
				if edited {
					f.editLibraries(t, append(slices.Clone(f.server.Libraries), store.Library{ID: "extra", Paths: []string{"/extra"}}), "movies")
				}
				f.reportOnly(t, true)
				require.Equal(t, store.ConfirmationMismatch, f.only(t).State)
				require.NotNil(t, f.only(t).Earlier)
				require.Empty(t, f.held(t))
				f.compareAgain(t, returned, 2*time.Hour)
				row, want := f.only(t), store.ConfirmationMismatch
				if returned {
					want = store.ConfirmationConfirmed
				}
				require.Equal(t, want, row.State)
				require.Equal(t, f.server.Revision, row.ServerRevision)
				require.Empty(t, f.held(t))

				f.reportOnly(t, false)
				require.Empty(t, f.held(t), "turning Report only off revives nothing")
				f.compareAgain(t, returned, 3*time.Hour)
				pending, err := f.db.PendingRefreshes(t.Context())
				require.NoError(t, err)
				require.Equal(t, returned, len(pending) == 0, "the next normal comparison repairs a file still missing")
			})
		}
	}
}

// A delivery to the folder for another title must not start a new cycle here.
func TestReportOnlyMissKeepsItsDeliveryReceipt(t *testing.T) {
	for _, edited := range []bool{false, true} {
		t.Run(fmt.Sprintf("edited libraries %t", edited), func(t *testing.T) { missKeepsDeliveryReceipt(t, edited) })
	}
}

func missKeepsDeliveryReceipt(t *testing.T, edited bool) {
	t.Helper()
	f := newSentFixture(t)
	f.advance(t, store.ConfirmationConfirmed)
	f.reportOnly(t, true)
	if edited {
		f.editLibraries(t, append(slices.Clone(f.server.Libraries), store.Library{ID: "extra", Paths: []string{"/extra"}}), f.server.SelectedLibraries...)
	}
	f.lose(t, time.Hour)
	missed := f.only(t)
	require.Equal(t, store.ConfirmationMismatch, missed.State)
	require.NoError(t, f.db.HoldRefresh(t.Context(), f.server, f.title.Path, f.at))
	targets, err := f.db.RefreshTargets(t.Context(), f.server, f.title.Path, nil)
	require.NoError(t, err)
	require.NoError(t, f.db.RecordRefreshSent(t.Context(), f.server, targets, f.at.Add(2*time.Hour), false))
	require.Equal(t, missed, f.only(t))

	f.deliver(t, 2)
	require.Equal(t, store.ConfirmationPending, f.only(t).State, "a new import still starts its own cycle")
}

// A comparison that did not read the arr says nothing about its titles.
func TestReportOnlyMissSurvivesPausedArr(t *testing.T) {
	f := newSentFixture(t)
	f.advance(t, store.ConfirmationConfirmed)
	confirmed := f.only(t)
	f.reportOnly(t, true)
	f.lose(t, time.Hour)
	missed := f.only(t)
	require.Equal(t, store.ConfirmationMismatch, missed.State)
	require.NoError(t, f.db.SaveLibraryCompare(t.Context(), f.server, nil, nil, nil, false, f.at.Add(2*time.Hour), "", nil, ""))
	require.Equal(t, missed, f.only(t))
	require.NoError(t, f.save(t, f.server, []store.ArrTitle{f.title}, f.firstFiles, nil, false, f.at.Add(3*time.Hour), nil, ""))
	require.Equal(t, confirmed, f.only(t))
}

func TestReportOnlyMissReturnsInAnotherLibrary(t *testing.T) {
	f := newSentFixture(t)
	f.advance(t, store.ConfirmationConfirmed)
	f.reportOnly(t, true)
	f.lose(t, time.Hour)
	f.editLibraries(t, []store.Library{{ID: "new", Type: "movies", Paths: []string{"/media/Movies"}}}, "new")
	f.find(t, "new", 2*time.Hour)
	row := f.only(t)
	require.Equal(t, store.ConfirmationConfirmed, row.State)
	require.Equal(t, f.server.Revision, row.ServerRevision)
	require.Equal(t, "new", row.LibraryID)
	require.NotEmpty(t, row.TargetRevision)
}

// A confirmed removal expects no files, so no read can confirm it again.
func TestReportOnlyMissAfterConfirmedRemovalIsNotConfirmed(t *testing.T) {
	f := newSentFixture(t)
	removed := f.title
	removed.Files = nil
	event := store.ArrEvent{Type: "movieFileDeleted", Date: f.at.Add(time.Minute), TitleID: 1, TitleKey: f.title.Key, HistoryID: 2, Payload: []byte(`{"data":{"deletedPath":"/media/Movies/One/one.mkv"}}`)}
	require.NoError(t, f.db.SaveArrPoll(t.Context(), f.source, event.Date, []store.ArrEvent{event}, []store.ArrTitle{removed}, false))
	pending, err := f.db.PendingRefreshFolder(t.Context(), f.title.Path)
	require.NoError(t, err)
	targets, err := f.db.RefreshTargets(t.Context(), f.server, f.title.Path, pending)
	require.NoError(t, err)
	require.Len(t, targets, 1)
	require.Empty(t, targets[0].Expected)
	targets[0].MarkConfirmed(f.at.Add(2 * time.Minute).UTC())
	require.NoError(t, f.db.RecordRefreshSent(t.Context(), f.server, targets, event.Date, false))
	require.NoError(t, f.db.CompleteRefresh(t.Context(), pending, []store.Connection{f.server}))
	f.reportOnly(t, true)
	f.lose(t, time.Hour)
	require.NotNil(t, f.only(t).Earlier)
	require.NoError(t, f.save(t, f.server, []store.ArrTitle{otherTitle}, f.firstFiles, nil, false, f.at.Add(2*time.Hour), nil, ""))
	require.Empty(t, f.only(t).TargetRevision, "the removal is history only")
}

// The title left the arr, so nothing proves that its file came back.
func TestReportOnlyMissWithoutProofOfReturnIsNotConfirmed(t *testing.T) {
	f := newSentFixture(t)
	f.advance(t, store.ConfirmationConfirmed)
	f.reportOnly(t, true)
	f.lose(t, time.Hour)
	require.NoError(t, f.save(t, f.server, []store.ArrTitle{otherTitle}, []store.LibraryFile{otherFile}, nil, false, f.at.Add(2*time.Hour), nil, ""))
	rt, err := f.db.Runtime(t.Context())
	require.NoError(t, err)
	rows, err := f.db.CurrentRefreshes(t.Context(), rt, store.QueueScope{}, false)
	require.NoError(t, err)
	for _, row := range rows {
		require.True(t, row.Superseded || row.State != store.ConfirmationConfirmed, "%+v", row)
	}
	history, err := f.db.RefreshHistory(t.Context(), rt, f.source.ID, f.server.ID, f.title.Key)
	require.NoError(t, err)
	require.Len(t, history, 1)
	require.Equal(t, store.ConfirmationConfirmed, history[0].State)
}
