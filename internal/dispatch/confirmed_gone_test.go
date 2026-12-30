// SPDX-License-Identifier: GPL-2.0-or-later

package dispatch_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
)

// Two titles share a folder and one file is gone from both sides. Its delivery
// still counts, so work for the other title behaves as if nothing changed.
func TestGoneFileOwesNoRefreshInSharedFolder(t *testing.T) {
	// Plex can confirm a file without its size, and only such a retry ends unsent.
	plex, both := []string{"plex"}, []string{"silo", "plex"}
	for _, tc := range []struct {
		name  string
		kinds []string
		// act changes the folder after the comparison and returns the refreshes it owes.
		act func(*sharedFolder, *testing.T) int
		// gone is the state of the title whose file is gone.
		gone store.ConfirmationState
	}{
		{name: "found before its retry", kinds: plex, act: (*sharedFolder).foundBeforeRetry, gone: "unknown"},
		{name: "found before its retry, gone file missing again", kinds: plex, act: (*sharedFolder).foundBeforeRetryMissing, gone: store.ConfirmationMismatch},
		{name: "new import paused", kinds: both, act: (*sharedFolder).pausedImport, gone: "unknown"},
		{name: "new import", kinds: both, act: (*sharedFolder).importMovie, gone: "unknown"},
		{name: "arr lists the gone file again", kinds: both, act: (*sharedFolder).relistGone, gone: store.ConfirmationPending},
		{name: "both sides list the gone file again", kinds: both, act: (*sharedFolder).returnGone, gone: store.ConfirmationConfirmed},
	} {
		for _, kind := range tc.kinds {
			t.Run(tc.name+" "+kind, func(t *testing.T) {
				f := newSharedFolder(t, kind)
				f.compare(t, true, true, true, true)
				f.compare(t, true, false, false, false)
				require.EqualValues(t, "unknown", f.state(t, f.second))
				sent := f.refreshCount()
				owed := tc.act(f, t)
				require.Equal(t, sent+owed, f.refreshCount())
				require.Equal(t, tc.gone, f.state(t, f.second))
				held, err := f.db.HeldRefreshes(t.Context())
				require.NoError(t, err)
				require.Empty(t, held)
			})
		}
	}
}

type sharedFolder struct {
	*acceptanceFixture
	server                store.Connection
	second                store.Connection
	movie, gone           store.ArrTitle
	movieServer, goneFile store.LibraryFile
}

func newSharedFolder(t *testing.T, kind string) *sharedFolder {
	t.Helper()
	ctx := t.Context()
	f := &sharedFolder{acceptanceFixture: newAcceptanceFixture(t, kind, time.Hour)}
	f.movie, f.gone = f.title(), f.title()
	f.movieServer = store.LibraryFile{LibraryID: "movies", Path: fileRoot + "/movie.mkv", Size: f.movie.Files[0].Size}
	f.goneFile = store.LibraryFile{LibraryID: "movies", Path: fileRoot + "/gone.mkv", Size: 77}
	unmeasured := kind == "plex"
	if unmeasured {
		f.movie.Files[0].Size = 0
	}
	f.gone.Files = []store.ArrFile{{Path: f.gone.Path + "/gone.mkv", Size: 77}}
	first := f.source
	var err error
	f.second, err = f.db.CreateConnection(ctx, store.Connection{Kind: "radarr", URL: "http://other.invalid", Uses: &groups.Uses{Refreshes: true}}, "fixture")
	require.NoError(t, err)
	f.save(t, 1, "downloadFolderImported", f.movie, map[string]any{"data": map[string]string{"importedPath": f.movie.Files[0].Path}})
	f.source = f.second
	f.save(t, 1, "downloadFolderImported", f.gone, map[string]any{"data": map[string]string{"importedPath": f.gone.Files[0].Path}})
	f.source = first
	f.dispatch(t)
	due, err := f.db.PendingConfirmations(ctx)
	require.NoError(t, err)
	require.Len(t, due, 2)
	for _, pass := range due {
		seen := f.movieServer
		if pass.ConnectionID == f.second.ID {
			seen = f.goneFile
		}
		next := pass
		next.Seen = []store.ArrFile{{Path: seen.Path, Size: seen.Size}}
		next.MarkConfirmed(f.now)
		if unmeasured && pass.ConnectionID == first.ID {
			next.State, next.FinishedAt, next.Seen[0].Size = store.ConfirmationConfirmed, f.now, 0
		}
		changed, err := f.db.AdvanceConfirmation(ctx, pass, next)
		require.NoError(t, err)
		require.True(t, changed)
	}
	f.movie = f.title()
	f.server, err = f.db.Connection(ctx, due[0].ServerID)
	require.NoError(t, err)
	return f
}

// compare saves a comparison in which each side lists or lacks each file.
func (f *sharedFolder) compare(t *testing.T, movieFound, arrLists, serverLists, first bool) {
	t.Helper()
	ctx := t.Context()
	f.now = f.now.Add(5 * time.Minute)
	read := func(source store.Connection, title store.ArrTitle) store.CompareSource {
		before, err := f.db.ArrTitles(ctx, source.ID)
		require.NoError(t, err)
		results, err := f.db.DispatchedResults(ctx, f.server.ID, source.ID)
		require.NoError(t, err)
		return store.CompareSource{Connection: source, Before: before, Titles: []store.ArrTitle{title}, Results: results}
	}
	missing := func(source store.Connection, title store.ArrTitle) store.RefreshConfirmation {
		return store.RefreshConfirmation{ServerID: f.server.ID, ServerRevision: f.server.Revision, LibraryID: "movies", ConnectionID: source.ID, SourceKind: source.Kind, Title: title, TitleID: title.ID, Folder: title.Path, Expected: title.Files,
			State: store.ConfirmationMismatch, Origin: "compare", TargetRevision: "compare", Difference: store.ProvenMissing, FinishedAt: f.now}
	}
	files := []store.LibraryFile{{LibraryID: "movies", Path: "/media/Movies/Other/other.mkv", Size: 5}}
	var differences []store.RefreshConfirmation
	if movieFound {
		files = append(files, f.movieServer)
	} else {
		differences = append(differences, missing(f.source, f.movie))
	}
	gone := f.gone
	switch {
	case serverLists:
		files = append(files, f.goneFile)
	case arrLists:
		differences = append(differences, missing(f.second, gone))
	}
	if !arrLists {
		gone.Files = nil
	}
	require.NoError(t, f.db.SaveLibraryCompare(ctx, f.server, []store.CompareSource{read(f.source, f.movie), read(f.second, gone)}, files, differences, first, f.now, "", nil, ""))
}

func (f *sharedFolder) state(t *testing.T, source store.Connection) store.ConfirmationState {
	t.Helper()
	rt, err := f.db.Runtime(t.Context())
	require.NoError(t, err)
	rows, err := f.db.CurrentRefreshes(t.Context(), rt, store.QueueScope{}, false)
	require.NoError(t, err)
	for _, row := range rows {
		if row.ConnectionID != source.ID {
			continue
		}
		if row.Superseded {
			return "unknown"
		}
		return row.State
	}
	return ""
}

// foundBeforeRetry reserves the owner's retry, then finds the file before it is sent.
func (f *sharedFolder) foundBeforeRetry(t *testing.T) int {
	return f.retryFound(t, false, false)
}

// foundBeforeRetryMissing also shows the gone file as missing, in Report only.
func (f *sharedFolder) foundBeforeRetryMissing(t *testing.T) int {
	return f.retryFound(t, true, true)
}

func (f *sharedFolder) retryFound(t *testing.T, arrLists, first bool) int {
	f.compare(t, false, arrLists, false, true)
	for _, row := range f.records(t) {
		if row.ConnectionID == f.source.ID {
			held, err := f.db.ResetMismatch(t.Context(), row, f.now)
			require.NoError(t, err)
			require.NotNil(t, held)
		}
	}
	f.compare(t, true, arrLists, false, first)
	require.NoError(t, f.service.SendHeldNow(t.Context(), f.server.ID))
	return 0
}

func (f *sharedFolder) importMovie(t *testing.T) int {
	f.save(t, 2, "downloadFolderImported", f.movie, map[string]any{"data": map[string]string{"importedPath": f.movie.Files[0].Path}})
	f.dispatch(t)
	return 1
}

// pausedImport pauses refreshes while the import is held. On resume, only the
// import can still be due.
func (f *sharedFolder) pausedImport(t *testing.T) int {
	f.save(t, 2, "downloadFolderImported", f.movie, map[string]any{"data": map[string]string{"importedPath": f.movie.Files[0].Path}})
	pending, err := f.db.PendingRefreshFolder(t.Context(), f.movie.Path)
	require.NoError(t, err)
	require.NoError(t, f.db.HoldPendingRefresh(t.Context(), f.server, pending))
	require.NoError(t, f.db.CompleteRefresh(t.Context(), pending, []store.Connection{f.server}))
	for _, enabled := range []bool{false, true} {
		settings, err := f.db.GroupSettings(t.Context())
		require.NoError(t, err)
		refreshes := settings.Settings.Groups[groups.Refreshes]
		refreshes.Enabled = enabled
		settings.Settings.Groups[groups.Refreshes] = refreshes
		require.NoError(t, f.db.SaveGroupSettings(t.Context(), settings, settings.Settings))
	}
	targets, err := f.db.RefreshTargets(t.Context(), f.server, f.movie.Path, nil)
	require.NoError(t, err)
	covered := map[string]bool{}
	for _, target := range targets {
		covered[target.ConnectionID] = target.CoveredBeforePause
	}
	require.Equal(t, map[string]bool{f.source.ID: false, f.second.ID: true}, covered)
	held, err := f.db.HeldRefreshes(t.Context())
	require.NoError(t, err)
	require.Len(t, held, 1)
	require.NoError(t, f.db.CompleteHeldRefresh(t.Context(), f.server, held[0]))
	return 0
}

func (f *sharedFolder) relistGone(t *testing.T) int {
	f.compare(t, true, true, false, false)
	f.dispatch(t)
	return 1
}

func (f *sharedFolder) returnGone(t *testing.T) int {
	f.compare(t, true, true, true, false)
	f.dispatch(t)
	return 0
}
