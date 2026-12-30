// SPDX-License-Identifier: GPL-2.0-or-later

package store_test

import (
	"database/sql"
	"encoding/json"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
	"github.com/curatebrr/curatebrr/internal/store/storetest"
)

type compareFixture struct {
	db         *store.Store
	path       string
	server     store.Connection
	source     store.Connection
	title      store.ArrTitle
	at         time.Time
	firstFiles []store.LibraryFile
}

func newCompareFixture(t *testing.T) compareFixture {
	t.Helper()
	name := filepath.Join(t.TempDir(), "compare.db")
	db, err := storetest.Open(t.Context(), name)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	server, err := db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Refreshes: true}, Kind: "silo", URL: "http://silo", Name: "Primary",
		Libraries: []store.Library{{ID: "movies", Type: "movies", Paths: []string{"/media/Movies"}}}, SelectedLibraries: []string{"movies"}}, "server-token")
	require.NoError(t, err)
	source, err := db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Refreshes: true}, Kind: "radarr", URL: "http://radarr"}, "arr-token")
	require.NoError(t, err)
	at := time.Date(2026, 11, 5, 6, 30, 0, 0, time.FixedZone("local", -5*60*60))
	title := store.ArrTitle{ID: 1, Key: "/media/Movies/One", Name: "One", Path: "/media/Movies/One", ExternalID: "tmdb:1", Files: []store.ArrFile{{Path: "/media/Movies/One/one.mkv", Size: 10}}}
	require.NoError(t, db.SaveArrPoll(t.Context(), source, at, nil, []store.ArrTitle{title}, true))
	f := compareFixture{db: db, path: name, server: server, source: source, title: title, at: at,
		firstFiles: []store.LibraryFile{{LibraryID: "movies", Path: title.Files[0].Path, Size: 10}}}
	require.NoError(t, f.save(t, server, []store.ArrTitle{title}, f.firstFiles, nil, true, at, nil, ""))
	return f
}

func (f compareFixture) save(t *testing.T, server store.Connection, titles []store.ArrTitle, files []store.LibraryFile, observations []store.RefreshConfirmation, first bool, at time.Time, summary json.RawMessage, eventID string) error {
	t.Helper()
	before, err := f.db.ArrTitles(t.Context(), f.source.ID)
	require.NoError(t, err)
	results, err := f.db.DispatchedResults(t.Context(), server.ID, f.source.ID)
	require.NoError(t, err)
	return f.db.SaveLibraryCompare(t.Context(), server, []store.CompareSource{{Connection: f.source, Before: before, Results: results, Titles: titles}}, files, observations, first, at, at.Format(time.DateOnly), summary, eventID)
}

func TestSaveLibraryCompareRollsBackIncompleteSnapshot(t *testing.T) {
	f := newCompareFixture(t)
	prior, err := f.db.LibraryCompare(t.Context(), f.server.ID)
	require.NoError(t, err)
	changed := f.title
	changed.Files = []store.ArrFile{{Path: "/media/Movies/One/new.mkv", Size: 20}}
	// The second file fails its library foreign key after earlier writes have
	// replaced arr state and deleted the old catalog inside the transaction.
	partial := []store.LibraryFile{{LibraryID: "movies", Path: changed.Files[0].Path, Size: 20}, {LibraryID: "not-a-library", Path: "/elsewhere/file.mkv", Size: 30}}
	err = f.save(t, f.server, []store.ArrTitle{changed}, partial, nil, false, f.at.Add(time.Hour), json.RawMessage(`{"incomplete":true}`), "bad")
	require.Error(t, err)
	files, err := f.db.LibraryFiles(t.Context(), f.server.ID)
	require.NoError(t, err)
	require.Equal(t, []store.LibraryFile{{LibraryID: "movies", Path: f.title.Files[0].Path, Size: 10, ObservedAt: f.at.UTC()}}, files)
	titles, err := f.db.ArrTitles(t.Context(), f.source.ID)
	require.NoError(t, err)
	require.Equal(t, []store.ArrTitle{f.title}, titles)
	progress, err := f.db.LibraryCompare(t.Context(), f.server.ID)
	require.NoError(t, err)
	require.Equal(t, prior, progress)
	claims, err := f.db.PendingCompareSummaries(t.Context(), "any-discord")
	require.NoError(t, err)
	require.Empty(t, claims)
}

func TestCompareFailureRestoresMismatchAndIdentity(t *testing.T) {
	ctx := t.Context()
	f := newCompareFixture(t)
	mismatch := store.RefreshConfirmation{Origin: "compare", LibraryID: "movies", Difference: "missing on server", ServerID: f.server.ID, ServerRevision: f.server.Revision,
		ConnectionID: f.source.ID, SourceKind: "radarr", TitleID: f.title.ID, Title: f.title, Folder: f.title.Path,
		Expected: f.title.Files, State: store.ConfirmationMismatch, FinishedAt: f.at.UTC(), TargetRevision: "compare"}
	saved := []store.LibraryFile{{LibraryID: "movies", Path: "/media/Movies/One/old.mkv", Size: 5, Identities: []string{f.title.ExternalID}}}
	require.NoError(t, f.save(t, f.server, []store.ArrTitle{f.title}, saved, []store.RefreshConfirmation{mismatch}, true, f.at, nil, ""))
	raw, err := sql.Open("sqlite", f.path)
	require.NoError(t, err)
	_, err = raw.ExecContext(ctx, `CREATE TRIGGER fail_compare BEFORE UPDATE ON library_compares
 BEGIN SELECT RAISE(ABORT, 'interrupted comparison'); END;`)
	require.NoError(t, err)
	require.NoError(t, raw.Close())
	f.firstFiles[0].Identities = []string{"tmdb:2"}
	require.ErrorContains(t, f.save(t, f.server, []store.ArrTitle{f.title}, f.firstFiles, nil, false, f.at.Add(time.Hour), nil, ""), "interrupted comparison")
	records, err := f.db.RefreshConfirmations(ctx)
	require.NoError(t, err)
	require.Equal(t, []store.RefreshConfirmation{mismatch}, records)
	paths := []store.CatalogPath{{LibraryID: "movies", Path: saved[0].Path}, {LibraryID: "movies", Path: f.firstFiles[0].Path}}
	before, err := f.db.ReadRequestCatalog(ctx, f.server, paths, store.CatalogIdentity{ExternalID: f.title.ExternalID})
	require.NoError(t, err)
	require.Equal(t, []string{"movies"}, before.Libraries)
	require.Equal(t, map[store.CatalogPath]int64{paths[0]: 5}, before.Sizes)
	require.Equal(t, f.at.UTC(), before.CompletedAt)
	after, err := f.db.ReadRequestCatalog(ctx, f.server, nil, store.CatalogIdentity{ExternalID: "tmdb:2"})
	require.NoError(t, err)
	require.Empty(t, after.Libraries)
}

func TestSaveLibraryCompareRejectsConcurrentArrInventory(t *testing.T) {
	f := newCompareFixture(t)
	before, err := f.db.ArrTitles(t.Context(), f.source.ID)
	require.NoError(t, err)
	changed := f.title
	changed.Files = []store.ArrFile{{Path: "/media/Movies/One/upgraded.mkv", Size: 99}}
	require.NoError(t, f.db.SaveArrPoll(t.Context(), f.source, f.at.Add(time.Minute), nil, []store.ArrTitle{changed}, false))
	err = f.db.SaveLibraryCompare(t.Context(), f.server, []store.CompareSource{{Connection: f.source, Before: before, Titles: []store.ArrTitle{f.title}}}, nil, nil, false, f.at.Add(time.Hour), "2026-11-06", nil, "")
	require.ErrorIs(t, err, store.ErrArrPollStale)
	titles, err := f.db.ArrTitles(t.Context(), f.source.ID)
	require.NoError(t, err)
	require.Equal(t, []store.ArrTitle{changed}, titles, "a stale comparison must not overwrite the newer import")
	files, err := f.db.LibraryFiles(t.Context(), f.server.ID)
	require.NoError(t, err)
	require.Len(t, files, 1)
	require.Equal(t, int64(10), files[0].Size)
	progress, err := f.db.LibraryCompare(t.Context(), f.server.ID)
	require.NoError(t, err)
	require.Equal(t, f.at.UTC(), progress.CompletedAt)
}

func TestSaveLibraryCompareRejectsReplacedServer(t *testing.T) {
	f := newCompareFixture(t)
	updated := f.server
	updated.URL = "http://replacement-silo"
	updated, err := f.db.UpdateConnection(t.Context(), updated, nil)
	require.NoError(t, err)
	newFiles := []store.LibraryFile{{LibraryID: "movies", Path: "/media/Movies/One/replacement.mkv", Size: 22}}
	require.NoError(t, f.save(t, updated, []store.ArrTitle{f.title}, newFiles, nil, true, f.at.Add(time.Minute), nil, ""))
	err = f.save(t, f.server, []store.ArrTitle{f.title}, nil, nil, false, f.at.Add(time.Hour), nil, "")
	require.ErrorIs(t, err, store.ErrConnectionChanged)
	files, err := f.db.LibraryFiles(t.Context(), updated.ID)
	require.NoError(t, err)
	require.Len(t, files, 1)
	require.Equal(t, newFiles[0].Path, files[0].Path)
	progress, err := f.db.LibraryCompare(t.Context(), updated.ID)
	require.NoError(t, err)
	require.Equal(t, updated.Revision, progress.ServerRevision)
	require.Equal(t, f.at.Add(time.Minute).UTC(), progress.CompletedAt)
}

func TestSaveLibraryCompareRejectsChangedSelection(t *testing.T) {
	f := newCompareFixture(t)
	updated := f.server
	updated.SelectedLibraries = []string{}
	_, err := f.db.UpdateConnection(t.Context(), updated, nil)
	require.NoError(t, err)
	err = f.save(t, f.server, []store.ArrTitle{f.title}, f.firstFiles, nil, false, f.at.Add(time.Hour), nil, "")
	require.ErrorIs(t, err, store.ErrConnectionChanged, "an in-flight comparison cannot repopulate an unselected library")
	files, err := f.db.LibraryFiles(t.Context(), f.server.ID)
	require.NoError(t, err)
	require.Empty(t, files)
}

func TestCompareSummaryReceiptsPersistPerDiscord(t *testing.T) {
	f := newCompareFixture(t)
	channels := make([]store.Connection, 0, 2)
	for range 2 {
		c, err := f.db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Refreshes: true}, Kind: "discord", URL: "https://discord.invalid"}, "token")
		require.NoError(t, err)
		channels = append(channels, c)
	}
	data := json.RawMessage(`{"agreeing":1,"missing":2}`)
	require.NoError(t, f.save(t, f.server, []store.ArrTitle{f.title}, f.firstFiles, nil, true, f.at, data, "first"))
	for _, channel := range channels {
		pending, err := f.db.PendingCompareSummaries(t.Context(), channel.ID)
		require.NoError(t, err)
		require.Len(t, pending, 1)
		require.JSONEq(t, string(data), string(pending[0].Data))
	}
	for range 2 {
		require.NoError(t, f.db.RecordCompareSummary(t.Context(), f.server.ID, "first", channels[0].ID))
	}
	// A separate Store instance reads committed receipts from SQLite, rather
	// than relying on notifier process memory to suppress another delivery.
	reopened, err := storetest.Open(t.Context(), f.path)
	require.NoError(t, err)
	defer func() { require.NoError(t, reopened.Close()) }()
	for i, channel := range channels {
		pending, err := reopened.PendingCompareSummaries(t.Context(), channel.ID)
		require.NoError(t, err)
		if i == 0 {
			require.Empty(t, pending)
		} else {
			require.Len(t, pending, 1)
		}
	}
}

func TestDeletingServerCascadesCompareState(t *testing.T) {
	f := newCompareFixture(t)
	channel, err := f.db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Refreshes: true}, Kind: "discord"}, "token")
	require.NoError(t, err)
	require.NoError(t, f.save(t, f.server, []store.ArrTitle{f.title}, f.firstFiles, nil, true, f.at, json.RawMessage(`{}`), "first"))
	require.NoError(t, f.db.RecordCompareSummary(t.Context(), f.server.ID, "first", channel.ID))
	require.NoError(t, f.db.DeleteConnection(t.Context(), f.server.ID))
	files, err := f.db.LibraryFiles(t.Context(), f.server.ID)
	require.NoError(t, err)
	require.Empty(t, files)
	progress, err := f.db.LibraryCompare(t.Context(), f.server.ID)
	require.NoError(t, err)
	require.Nil(t, progress)
	pending, err := f.db.PendingCompareSummaries(t.Context(), channel.ID)
	require.NoError(t, err)
	require.Empty(t, pending)
	require.Error(t, f.db.RecordCompareSummary(t.Context(), f.server.ID, "first", channel.ID), "server deletion must cascade the summary owning this receipt")
	titles, err := f.db.ArrTitles(t.Context(), f.source.ID)
	require.NoError(t, err)
	require.Equal(t, []store.ArrTitle{f.title}, titles, "server ownership must not delete arr state")
}

func TestRemovingLibraryCascadesItsFiles(t *testing.T) {
	f := newCompareFixture(t)
	updated := f.server
	updated.Libraries = []store.Library{}
	updated.SelectedLibraries = []string{}
	_, err := f.db.UpdateConnection(t.Context(), updated, nil)
	require.NoError(t, err)
	files, err := f.db.LibraryFiles(t.Context(), f.server.ID)
	require.NoError(t, err)
	require.Empty(t, files)
}

func TestRenamingConnectionPreservesLibrarySnapshotAndProgress(t *testing.T) {
	f := newCompareFixture(t)
	beforeFiles, err := f.db.LibraryFiles(t.Context(), f.server.ID)
	require.NoError(t, err)
	beforeProgress, err := f.db.LibraryCompare(t.Context(), f.server.ID)
	require.NoError(t, err)
	renamed := f.server
	renamed.Name = "Renamed primary"
	renamed, err = f.db.UpdateConnection(t.Context(), renamed, nil)
	require.NoError(t, err)
	require.Equal(t, f.server.Revision, renamed.Revision, "a display-name edit does not change catalog identity")
	afterFiles, err := f.db.LibraryFiles(t.Context(), f.server.ID)
	require.NoError(t, err)
	require.Equal(t, beforeFiles, afterFiles, "a name-only edit must not cascade cached file observations")
	afterProgress, err := f.db.LibraryCompare(t.Context(), f.server.ID)
	require.NoError(t, err)
	require.Equal(t, beforeProgress, afterProgress)
}

func TestFirstComparePreservesOpenMismatchesAndQueuesOnlyNewDifferences(t *testing.T) {
	f := newCompareFixture(t)
	r := store.RefreshConfirmation{Origin: "compare", LibraryID: "movies", Difference: "missing on server", ServerID: f.server.ID, ServerRevision: f.server.Revision,
		ConnectionID: f.source.ID, SourceKind: "radarr", TitleID: f.title.ID, Title: f.title, Folder: f.title.Path,
		Expected: f.title.Files, State: store.ConfirmationMismatch, FinishedAt: f.at.UTC(), TargetRevision: "compare"}
	require.NoError(t, f.save(t, f.server, []store.ArrTitle{f.title}, nil, []store.RefreshConfirmation{r}, true, f.at, json.RawMessage(`{}`), "first"))
	records, err := f.db.RefreshConfirmations(t.Context())
	require.NoError(t, err)
	require.Equal(t, []store.RefreshConfirmation{r}, records)
	pending, err := f.db.PendingRefreshes(t.Context())
	require.NoError(t, err)
	require.Empty(t, pending, "first compare sends no refreshes or future refresh work")
	passes, err := f.db.PendingConfirmations(t.Context())
	require.NoError(t, err)
	require.Empty(t, passes, "first-run terminal observations cannot enter retry passes")

	require.NoError(t, f.save(t, f.server, []store.ArrTitle{f.title}, nil, []store.RefreshConfirmation{r}, false, f.at.Add(24*time.Hour), nil, ""))
	pending, err = f.db.PendingRefreshes(t.Context())
	require.NoError(t, err)
	require.Empty(t, pending, "an open mismatch is left for the owner to fix")
	records, err = f.db.RefreshConfirmations(t.Context())
	require.NoError(t, err)
	require.Equal(t, []store.RefreshConfirmation{r}, records, "the mismatch revision and completion time survive")

	newTitle := store.ArrTitle{ID: 2, Key: "/media/Movies/Two", Path: "/media/Movies/Two", Files: []store.ArrFile{{Path: "/media/Movies/Two/two.mkv", Size: 20}}}
	newRecord := r
	newRecord.TitleID, newRecord.Title, newRecord.Folder, newRecord.Expected = newTitle.ID, newTitle, newTitle.Path, newTitle.Files
	require.NoError(t, f.save(t, f.server, []store.ArrTitle{f.title, newTitle}, nil, []store.RefreshConfirmation{r, newRecord}, false, f.at.Add(48*time.Hour), nil, ""))
	pending, err = f.db.PendingRefreshes(t.Context())
	require.NoError(t, err)
	require.Len(t, pending, 1)
	require.Equal(t, newTitle.Path, pending[0].Folder)
	targets, err := f.db.RefreshTargets(t.Context(), f.server, newTitle.Path, pending)
	require.NoError(t, err)
	require.Len(t, targets, 1)
	want, got := newTitle.Files, targets[0].Expected
	require.Equal(t, want, got)
	require.NotEqual(t, "compare", targets[0].TargetRevision)
}

func TestArrAdoptionRetiresUnknownTargetsWithoutDroppingOtherWork(t *testing.T) {
	for _, stage := range []string{"queued", "dispatched", "shared-hold"} {
		t.Run(stage, func(t *testing.T) {
			f := newCompareFixture(t)
			const folder = "/media/Movies/Adopted"
			const name = folder + "/adopted.mkv"
			r := store.RefreshConfirmation{Origin: "compare", ServerID: f.server.ID, ServerRevision: f.server.Revision, ConnectionID: f.server.ID, TitleID: 99, ServerTitleID: "movie-tmdb-99", Folder: folder, Title: store.ArrTitle{ID: 99, Key: name, Path: folder}, Absent: []string{name}, Removal: true, State: store.ConfirmationMismatch}
			files := append(slices.Clone(f.firstFiles), store.LibraryFile{LibraryID: "movies", Path: name, Size: 22})
			require.NoError(t, f.save(t, f.server, []store.ArrTitle{f.title}, files, []store.RefreshConfirmation{r}, false, f.at, nil, ""))
			if stage == "dispatched" {
				held, err := f.db.HeldRefresh(t.Context(), f.server.ID, folder)
				require.NoError(t, err)
				require.NotNil(t, held)
				targets, err := f.db.RefreshTargets(t.Context(), f.server, folder, nil)
				require.NoError(t, err)
				require.Len(t, targets, 1)
				require.NoError(t, f.db.RecordRefreshSent(t.Context(), f.server, targets, f.at, false))
				require.NoError(t, f.db.CompleteHeldRefresh(t.Context(), f.server, *held))
			}
			if stage == "shared-hold" {
				require.NoError(t, f.db.HoldRefresh(t.Context(), f.server, folder, f.at))
			}
			adopted := store.ArrTitle{ID: 2, Key: folder, Path: folder, Files: []store.ArrFile{{Path: name, Size: 22}}}
			require.NoError(t, f.save(t, f.server, []store.ArrTitle{f.title, adopted}, files, nil, false, f.at.Add(time.Minute), nil, ""))
			targets, err := f.db.RefreshTargets(t.Context(), f.server, folder, nil)
			require.NoError(t, err)
			require.Empty(t, targets, "adopted file must not inherit an obsolete absence assertion")
			rows, err := f.db.RefreshConfirmations(t.Context())
			require.NoError(t, err)
			require.Empty(t, rows)
			held, err := f.db.HeldRefresh(t.Context(), f.server.ID, folder)
			require.NoError(t, err)
			if stage == "shared-hold" {
				require.NotNil(t, held, "ordinary held work retains its owner")
			} else {
				require.Nil(t, held)
			}
		})
	}
}

func TestRepeatedComparePreservesActiveTargetAndTerminalMismatch(t *testing.T) {
	for _, unknown := range []bool{false, true} {
		t.Run(map[bool]string{false: "arr-title", true: "unknown-file"}[unknown], func(t *testing.T) {
			f := newCompareFixture(t)
			r := store.RefreshConfirmation{Origin: "compare", ServerID: f.server.ID, ServerRevision: f.server.Revision,
				ConnectionID: f.source.ID, SourceKind: "radarr", TitleID: f.title.ID, Title: f.title, Folder: f.title.Path,
				Expected: f.title.Files, State: store.ConfirmationMismatch, TargetRevision: "compare"}
			if unknown {
				r.ConnectionID, r.Expected, r.Absent, r.Removal = f.server.ID, nil, []string{f.title.Files[0].Path}, true
			}
			save := func(at time.Time) {
				require.NoError(t, f.save(t, f.server, []store.ArrTitle{f.title}, nil, []store.RefreshConfirmation{r}, false, at, nil, ""))
			}
			pending := func() []store.PendingRefresh {
				rows, err := f.db.PendingRefreshes(t.Context())
				require.NoError(t, err)
				return rows
			}
			save(f.at)
			targets, err := f.db.RefreshTargets(t.Context(), f.server, r.Folder, pending())
			require.NoError(t, err)
			require.Len(t, targets, 1)
			heldBefore, err := f.db.HeldRefreshes(t.Context())
			require.NoError(t, err)
			pendingBefore := pending()
			save(f.at.Add(time.Minute))
			again, err := f.db.RefreshTargets(t.Context(), f.server, r.Folder, pending())
			require.NoError(t, err)
			require.Equal(t, targets, again, "a queued target retains its revision")
			require.Equal(t, pendingBefore, pending(), "repeated compares cannot reset the quiet deadline")
			heldAfter, err := f.db.HeldRefreshes(t.Context())
			require.NoError(t, err)
			require.Equal(t, heldBefore, heldAfter)
			require.NoError(t, f.db.RecordRefreshSent(t.Context(), f.server, targets, f.at, false))
			require.NoError(t, f.db.CompleteRefresh(t.Context(), pending(), nil))
			for _, h := range heldBefore {
				require.NoError(t, f.db.CompleteHeldRefresh(t.Context(), f.server, h))
			}
			for _, state := range []store.ConfirmationState{store.ConfirmationPending, store.ConfirmationRetry, store.ConfirmationMismatch} {
				save(f.at.Add(24 * time.Hour))
				rows, err := f.db.RefreshConfirmations(t.Context())
				require.NoError(t, err)
				require.Len(t, rows, 1)
				require.Equal(t, state, rows[0].State)
				require.Equal(t, targets[0].TargetRevision, rows[0].TargetRevision, "a compare cannot invalidate pass results")
				require.Empty(t, pending())
				held, err := f.db.HeldRefreshes(t.Context())
				require.NoError(t, err)
				require.Empty(t, held)
				if state == store.ConfirmationMismatch {
					break
				}
				next := rows[0]
				next.State = store.ConfirmationRetry
				if state == store.ConfirmationRetry {
					next.State = store.ConfirmationMismatch
				}
				previous := rows[0]
				previous.CredentialRevision = f.server.CredentialRevision
				advanced, err := f.db.AdvanceConfirmation(t.Context(), previous, next)
				require.NoError(t, err)
				require.True(t, advanced)
				// Delivery is already covered. Clear the retry hold here.
				held, err = f.db.HeldRefreshes(t.Context())
				require.NoError(t, err)
				for _, h := range held {
					require.NoError(t, f.db.CompleteHeldRefresh(t.Context(), f.server, h))
				}
			}
		})
	}
}

func TestCompareNewDesiredFileSupersedesActiveTarget(t *testing.T) {
	f := newCompareFixture(t)
	r := store.RefreshConfirmation{Origin: "compare", ServerID: f.server.ID, ServerRevision: f.server.Revision,
		ConnectionID: f.source.ID, SourceKind: "radarr", TitleID: f.title.ID, Title: f.title, Folder: f.title.Path,
		Expected: f.title.Files, State: store.ConfirmationMismatch}
	require.NoError(t, f.save(t, f.server, []store.ArrTitle{f.title}, nil, []store.RefreshConfirmation{r}, false, f.at, nil, ""))
	pending, err := f.db.PendingRefreshes(t.Context())
	require.NoError(t, err)
	targets, err := f.db.RefreshTargets(t.Context(), f.server, r.Folder, pending)
	require.NoError(t, err)
	require.Len(t, targets, 1)
	require.NoError(t, f.db.RecordRefreshSent(t.Context(), f.server, targets, f.at, false))
	require.NoError(t, f.db.CompleteRefresh(t.Context(), pending, nil))
	changed := f.title
	changed.Files = []store.ArrFile{{Path: f.title.Files[0].Path, Size: 99}}
	r.Title, r.Expected = changed, changed.Files
	require.NoError(t, f.save(t, f.server, []store.ArrTitle{changed}, nil, []store.RefreshConfirmation{r}, false, f.at.Add(time.Minute), nil, ""))
	pending, err = f.db.PendingRefreshes(t.Context())
	require.NoError(t, err)
	require.Len(t, pending, 1, "a new desired file still enters the normal flow")
	again, err := f.db.RefreshTargets(t.Context(), f.server, r.Folder, pending)
	require.NoError(t, err)
	require.Len(t, again, 1)
	require.NotEqual(t, targets[0].TargetRevision, again[0].TargetRevision)
}
