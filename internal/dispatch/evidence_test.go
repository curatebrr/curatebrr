// SPDX-License-Identifier: GPL-2.0-or-later

package dispatch_test

import (
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/connections"
	"github.com/curatebrr/curatebrr/internal/dispatch"
	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
	"github.com/curatebrr/curatebrr/internal/store/storetest"
)

// otherFile keeps the movies library from answering with nothing.
var otherFile = store.LibraryFile{LibraryID: "movies", Path: "/media/Movies/Other/other.mkv", Size: 20}

func TestPlexPassEvidenceAndDiscord(t *testing.T) {
	for _, tc := range []struct {
		name                       string
		expected                   int64
		seen                       []int64
		omitSize, disabled, paused bool
		state                      store.ConfirmationState
		notices                    int
	}{
		{name: "equal positive", expected: 123, seen: []int64{123}, state: store.ConfirmationConfirmed},
		{name: "both zero", seen: []int64{0}, state: store.ConfirmationPending},
		{name: "unknown arr size", seen: []int64{123}, state: store.ConfirmationPending},
		{name: "zero Plex size", expected: 123, seen: []int64{0}, state: store.ConfirmationPending},
		{name: "missing Plex size", expected: 123, omitSize: true, seen: []int64{0}, state: store.ConfirmationPending},
		{name: "changed positive", expected: 123, seen: []int64{456}, state: store.ConfirmationMismatch, notices: 1},
		{name: "zero then changed", expected: 123, seen: []int64{0, 456}, state: store.ConfirmationMismatch, notices: 1},
		{name: "changed then zero", expected: 123, seen: []int64{456, 0}, state: store.ConfirmationMismatch, notices: 1},
		{name: "zero then match", expected: 123, seen: []int64{0, 123}, state: store.ConfirmationConfirmed},
		{name: "match then zero", expected: 123, seen: []int64{123, 0}, state: store.ConfirmationConfirmed},
		{name: "disabled", expected: 123, seen: []int64{456}, disabled: true, state: store.ConfirmationMismatch},
		{name: "paused", expected: 123, seen: []int64{456}, paused: true, state: store.ConfirmationMismatch},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			f := newAcceptanceFixture(t, "plex", time.Hour)
			discord, err := f.db.CreateConnection(ctx, store.Connection{Kind: "discord", URL: "http://discord.test/webhook", Uses: &groups.Uses{Refreshes: true}}, "")
			require.NoError(t, err)
			settings, err := f.db.GroupSettings(ctx)
			require.NoError(t, err)
			settings.Settings.Groups[groups.Refreshes].Options[groups.Discord] = !tc.disabled
			settings.Settings.Connections[discord.ID] = groups.Uses{Refreshes: true, Paused: tc.paused}
			require.NoError(t, f.db.SaveGroupSettings(ctx, settings, settings.Settings))
			title := f.title()
			title.Files[0].Size = tc.expected
			for _, size := range tc.seen {
				f.files = append(f.files, store.ArrFile{Path: fileRoot + "/movie.mkv", Size: size})
			}
			f.omitSize = tc.omitSize
			f.save(t, 1, "downloadFolderImported", title, map[string]any{"data": map[string]string{"importedPath": title.Files[0].Path}})
			f.dispatch(t)
			initial := f.records(t)[0]
			for range 3 {
				f.now = f.now.Add(time.Hour)
				err = f.service.Pass(ctx, f.now)
				if tc.omitSize {
					require.Error(t, err)
				} else {
					require.NoError(t, err)
				}
			}
			row := f.records(t)[0]
			require.Equal(t, tc.state, row.State)
			require.Len(t, f.notices, tc.notices)
			if tc.notices > 0 {
				require.Contains(t, f.notices[0], title.Name)
			}
			switch tc.state {
			case store.ConfirmationConfirmed:
				require.Equal(t, 1, f.reads)
				require.Equal(t, []string{fileRoot}, f.refreshPaths)
			case store.ConfirmationPending:
				require.Equal(t, initial, row)
				require.Equal(t, 3, f.reads)
				require.Equal(t, 1, f.refreshCount())
			case store.ConfirmationMismatch:
				require.Equal(t, 2, f.refreshCount())
			}
		})
	}
}

func TestRestrictedPassRequiresReadableExactFile(t *testing.T) {
	for _, kind := range []string{"jellyfin", "emby"} {
		t.Run(kind, func(t *testing.T) {
			f := newFileFixture(t, kind)
			f.files = []store.ArrFile{{Path: fileRoot + "/movie.mkv", Size: 0}}
			f.imported(t, 1, f.title(), 0)
			f.dispatch(t)
			initial := f.records(t)[0]
			f.now = f.now.Add(time.Hour)
			f.denyRead = true
			require.Error(t, f.service.Pass(t.Context(), f.now))
			require.Equal(t, initial, f.records(t)[0])
			f.denyRead = false
			f.now = f.now.Add(time.Hour)
			require.NoError(t, f.service.Pass(t.Context(), f.now))
			require.Equal(t, initial, f.records(t)[0])
			require.Len(t, f.writes, 1)
			f.files[0].Path = "/media/Movies/Other/other.mkv"
			f.now = f.now.Add(time.Hour)
			require.NoError(t, f.service.Pass(t.Context(), f.now))
			require.Equal(t, store.ConfirmationRetry, f.records(t)[0].State)
			require.Len(t, f.writes, 2)
		})
	}
}

func TestPlexInconclusiveRetryKeepsItsReceipt(t *testing.T) {
	f := newAcceptanceFixture(t, "plex", time.Hour)
	title := f.title()
	f.save(t, 1, "downloadFolderImported", title, map[string]any{"data": map[string]string{"importedPath": title.Files[0].Path}})
	f.dispatch(t)
	pass := func() store.RefreshConfirmation {
		t.Helper()
		f.now = f.now.Add(time.Hour)
		require.NoError(t, f.service.Pass(t.Context(), f.now))
		return f.records(t)[0]
	}
	retry := pass()
	require.Equal(t, store.ConfirmationRetry, retry.State)
	f.files = []store.ArrFile{{Path: fileRoot + "/movie.mkv"}}
	require.Equal(t, retry, pass())
	f.files[0].Size = 123
	require.Equal(t, store.ConfirmationConfirmed, pass().State)
	require.Equal(t, 2, f.refreshCount())
}

func TestHistoricalZeroSizeMismatchCannotBeRetriedFromBookmark(t *testing.T) {
	f := newAcceptanceFixture(t, "plex", time.Hour)
	ctx := t.Context()
	title := f.title()
	f.save(t, 1, "downloadFolderImported", title, map[string]any{"data": map[string]string{"importedPath": title.Files[0].Path}})
	f.dispatch(t)
	rows, err := f.db.PendingConfirmations(ctx)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	old := rows[0]
	old.State, old.FinishedAt = store.ConfirmationMismatch, f.now
	old.Seen = []store.ArrFile{{Path: fileRoot + "/movie.mkv"}}
	ok, err := f.db.AdvanceConfirmation(ctx, rows[0], old)
	require.NoError(t, err)
	require.True(t, ok)
	before := f.records(t)
	require.ErrorIs(t, f.service.RefreshNow(ctx, old.ServerID, store.UIRefreshTitleID(old)), store.ErrNotMismatch)
	require.Equal(t, before, f.records(t))
	require.Equal(t, 1, f.refreshCount())
}

func TestPlexInconclusiveFileDoesNotHideProvenSiblingDifference(t *testing.T) {
	for _, tc := range []struct {
		name      string
		missing   bool
		zeroFirst bool
	}{
		{"zero then missing", true, true},
		{"missing then zero", true, false},
		{"zero then changed", false, true},
		{"changed then zero", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newAcceptanceFixture(t, "plex", time.Hour)
			title := f.title()
			title.Files = append(title.Files, store.ArrFile{Path: title.Path + "/second.mkv", Size: 23})
			if !tc.zeroFirst {
				title.Files[0], title.Files[1] = title.Files[1], title.Files[0]
			}
			f.files = []store.ArrFile{{Path: fileRoot + "/movie.mkv"}}
			if !tc.missing {
				f.files = append(f.files, store.ArrFile{Path: fileRoot + "/second.mkv", Size: 24})
			}
			f.save(t, 1, "downloadFolderImported", title, map[string]any{"data": map[string]string{"importedPath": title.Files[0].Path}})
			f.dispatch(t)
			for range 2 {
				f.now = f.now.Add(time.Hour)
				require.NoError(t, f.service.Pass(t.Context(), f.now))
			}
			row := f.records(t)[0]
			require.Equal(t, store.ConfirmationMismatch, row.State)
			server, err := f.db.Connection(t.Context(), row.ServerID)
			require.NoError(t, err)
			require.Equal(t, store.ConfirmationMismatch, connections.DisplayState(server, row))
			require.Equal(t, 2, f.refreshCount())
		})
	}
}

func TestSiloPassAfterManualComparisonRefresh(t *testing.T) {
	f, row, peer := firstCompareMismatch(t, false)
	f.present = true // The path matches, but Silo reports 999 bytes instead of 123.
	f.now = f.now.Add(5 * time.Minute)
	require.NoError(t, f.service.RefreshNow(t.Context(), row.ServerID, store.UIRefreshTitleID(row)))
	f.now = f.now.Add(time.Hour)
	require.NoError(t, f.service.Pass(t.Context(), f.now))
	require.Equal(t, 1, f.refreshes)
	require.Equal(t, 1, f.reads)
	rows, err := f.db.RefreshConfirmations(t.Context())
	require.NoError(t, err)
	require.Len(t, rows, 2)
	for _, updated := range rows {
		if updated.ServerID == row.ServerID {
			require.Equal(t, store.ConfirmationConfirmed, updated.State)
			require.Empty(t, updated.Origin)
			require.Equal(t, row.TargetRevision, updated.TargetRevision)
		}
	}
	assertPeerMismatch(t, f.db, peer)
}

func TestManualPlexRetryFollowsCurrentCatalogAcrossRestart(t *testing.T) {
	for _, tc := range []struct {
		name         string
		state        store.ConfirmationState
		wanted, seen int64
		outcome      string
	}{
		{"first comparison proves missing", store.ConfirmationConfirmed, 0, 0, "send"},
		{"rename still missing", store.ConfirmationMismatch, 123, 0, "send"},
		{"sibling already confirmed", store.ConfirmationConfirmed, 0, 0, "shared"},
		{"sibling still due", store.ConfirmationMismatch, 123, 0, "shared retry"},
		{"missing file returned", store.ConfirmationConfirmed, 0, 0, "resolved"},
		{"renamed file returned", store.ConfirmationMismatch, 123, 0, "resolved"},
		{"rejection restores zero confirmation", store.ConfirmationConfirmed, 0, 0, "reject"},
		{"rejection restores mismatch", store.ConfirmationMismatch, 123, 0, "reject"},
		{"comparison changed before reservation", store.ConfirmationConfirmed, 0, 0, "stale"},
		{"comparison expired", store.ConfirmationConfirmed, 0, 0, "expired"},
		{"changed to report only", store.ConfirmationMismatch, 123, 0, "report only"},
		{"newer comparison reopens positive confirmation", store.ConfirmationConfirmed, 123, 123, "reopened"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			f := newAcceptanceFixture(t, "plex", time.Hour)
			_, err := f.db.CreateConnection(ctx, store.Connection{Kind: "discord", URL: "http://discord.test/hook", Uses: &groups.Uses{Refreshes: true}}, "")
			require.NoError(t, err)
			title := f.title()
			title.Files[0].Size = tc.wanted
			if tc.state == store.ConfirmationMismatch {
				f.save(t, 1, "movieFileRenamed", title, map[string]any{"data": map[string]string{"sourcePath": title.Path + "/old.mkv", "path": title.Files[0].Path}})
			} else {
				f.save(t, 1, "downloadFolderImported", title, map[string]any{"data": map[string]string{"importedPath": title.Files[0].Path}})
			}
			shared := tc.outcome == "shared" || tc.outcome == "shared retry"
			if shared {
				primary := f.source
				f.source, err = f.db.CreateConnection(ctx, store.Connection{Kind: "radarr", URL: "http://other.invalid", Uses: &groups.Uses{Refreshes: true}}, "fixture")
				require.NoError(t, err)
				f.save(t, 1, "downloadFolderImported", f.title(), map[string]any{"data": map[string]string{"importedPath": title.Files[0].Path}})
				f.source = primary
			}
			f.dispatch(t)
			const name = fileRoot + "/movie.mkv"
			due, err := f.db.PendingConfirmations(ctx)
			require.NoError(t, err)
			var sibling store.RefreshConfirmation
			if shared {
				require.Len(t, due, 2)
				if due[0].ConnectionID != f.source.ID {
					due[0], due[1] = due[1], due[0]
				}
				sibling = due[1]
				sibling.Seen = []store.ArrFile{{Path: name, Size: 123}}
				sibling.MarkConfirmed(f.now)
				if tc.outcome == "shared retry" {
					sibling.State = store.ConfirmationMismatch
					sibling.Seen[0].Size = 99
				}
				changed, err := f.db.AdvanceConfirmation(ctx, due[1], sibling)
				require.NoError(t, err)
				require.True(t, changed)
			} else {
				require.Len(t, due, 1)
			}
			sent := due[0]
			if tc.state == store.ConfirmationMismatch {
				require.Equal(t, []string{title.Path + "/old.mkv"}, sent.Absent)
			}
			old := sent
			old.State, old.FinishedAt = tc.state, f.now
			old.Seen = []store.ArrFile{{Path: name, Size: tc.seen}}
			ok, err := f.db.AdvanceConfirmation(ctx, sent, old)
			require.NoError(t, err)
			require.True(t, ok)
			original := f.records(t)
			server, err := f.db.Connection(ctx, sent.ServerID)
			require.NoError(t, err)
			fresh := f.title()
			compare := func(first, found bool) {
				t.Helper()
				f.now = f.now.Add(5 * time.Minute)
				before, err := f.db.ArrTitles(ctx, f.source.ID)
				require.NoError(t, err)
				source := store.CompareSource{Connection: f.source, Before: before, Titles: []store.ArrTitle{fresh}}
				files := []store.LibraryFile{otherFile}
				var differences []store.RefreshConfirmation
				if found {
					files = append(files, store.LibraryFile{LibraryID: "movies", Path: name, Size: 123})
				} else {
					differences = []store.RefreshConfirmation{{ServerID: server.ID, ServerRevision: server.Revision, LibraryID: "movies", ConnectionID: f.source.ID, SourceKind: f.source.Kind, Title: fresh, TitleID: fresh.ID, Folder: fresh.Path, Expected: fresh.Files, State: store.ConfirmationMismatch, Origin: "compare", TargetRevision: "compare", Difference: store.ProvenMissing, FinishedAt: f.now}}
				}
				require.NoError(t, f.db.SaveLibraryCompare(ctx, server, []store.CompareSource{source}, files, differences, first, f.now, "", nil, ""))
			}
			compare(true, false)
			if tc.outcome == "stale" {
				// Recheck the proof selected by RefreshNow inside the write
				// transaction, including a same-time snapshot without this arr.
				rejected := func(at time.Time) {
					t.Helper()
					_, err := f.db.ResetMismatch(ctx, old, at)
					require.ErrorIs(t, err, store.ErrNotMismatch)
					require.Equal(t, original, f.records(t))
					held, err := f.db.HeldRefreshes(ctx)
					require.NoError(t, err)
					require.Empty(t, held)
				}
				at := f.now
				compare(true, true)
				rejected(at)
				compare(true, false)
				require.NoError(t, f.db.SaveLibraryCompare(ctx, server, nil, nil, nil, true, f.now, "", nil, ""))
				rejected(f.now)
				compare(true, false)
				at = f.now
				f.now = f.now.Add(24 * time.Hour)
				rejected(at)
				return
			}
			key := store.UIRefreshTitleID(old)
			quiet := dispatch.New(f.db, 24*time.Hour, zerolog.Nop(), nil, dispatch.WithClock(f.db.RequestTime))
			if tc.outcome == "reopened" {
				require.NoError(t, f.service.RefreshNow(ctx, server.ID, key))
				require.Equal(t, 2, f.refreshCount())
				return
			}
			err = quiet.RefreshNow(ctx, server.ID, key)
			require.NoError(t, err)
			if tc.outcome == "shared retry" {
				require.NoError(t, quiet.RefreshNow(ctx, server.ID, store.UIRefreshTitleID(sibling)))
			}
			compare(false, tc.outcome == "resolved" || shared)
			switch tc.outcome {
			case "expired":
				f.now = f.now.Add(24 * time.Hour)
			case "report only":
				settings, err := f.db.GroupSettings(ctx)
				require.NoError(t, err)
				settings.Settings.Groups[groups.Refreshes].Options[groups.ReportOnly] = true
				require.NoError(t, f.db.SaveGroupSettings(ctx, settings, settings.Settings))
			}
			require.NoError(t, f.db.Close())
			f.db, err = storetest.Open(ctx, f.database, store.WithClock(func() time.Time { return f.now }))
			require.NoError(t, err)
			f.newService()
			pending, err := f.db.PendingRefreshes(ctx)
			require.NoError(t, err)
			require.Empty(t, pending)
			checks, err := f.db.RequestConfirmations(ctx, f.source, title.ID)
			require.NoError(t, err)
			require.Len(t, checks, 1)
			require.Equal(t, store.ConfirmationPending, checks[0].State)
			require.ErrorIs(t, f.service.RefreshNow(ctx, server.ID, key), store.ErrNotMismatch)
			if tc.outcome == "reject" {
				reject := dispatchTransport(func(*http.Request) (*http.Response, error) {
					return &http.Response{StatusCode: http.StatusForbidden, Body: http.NoBody}, nil
				})
				svc := dispatch.New(f.db, time.Minute, zerolog.Nop(), reject, dispatch.WithAvailability(manualAvailable{}), dispatch.WithClock(f.db.RequestTime))
				require.Error(t, svc.SendHeldNow(ctx, server.ID))
			} else {
				require.NoError(t, f.service.SendHeldNow(ctx, server.ID))
			}
			held, err := f.db.HeldRefreshes(ctx)
			require.NoError(t, err)
			require.Empty(t, held)
			f.files = []store.ArrFile{{Path: name, Size: 123}}
			for range 2 {
				f.now = f.now.Add(time.Hour)
				require.NoError(t, f.service.Pass(ctx, f.now))
			}
			require.Empty(t, f.notices)
			switch tc.outcome {
			case "shared retry":
				require.Equal(t, 2, f.refreshCount())
				rows := f.records(t)
				for i, row := range rows {
					if row.ConnectionID == f.source.ID {
						require.Equal(t, original[i], row)
					} else {
						require.Equal(t, store.ConfirmationConfirmed, row.State)
					}
				}
			case "send":
				require.Equal(t, 2, f.refreshCount())
				row := f.records(t)[0]
				require.Equal(t, store.ConfirmationConfirmed, row.State)
				require.Len(t, row.Expected, 1)
				require.Equal(t, fresh.Files[0].Path, row.Expected[0].Path)
				require.EqualValues(t, 123, row.Expected[0].Size)
			default:
				require.Equal(t, 1, f.refreshCount())
				require.Equal(t, original, f.records(t))
			}
		})
	}
}

// unmeasuredPlexReceipt sends one import that Plex confirms without a size, so
// only a comparison can judge it.
func unmeasuredPlexReceipt(t *testing.T) (*acceptanceFixture, store.Connection, store.RefreshConfirmation) {
	t.Helper()
	ctx := t.Context()
	f := newAcceptanceFixture(t, "plex", time.Hour)
	movie := f.title()
	movie.Files[0].Size = 0
	f.save(t, 1, "downloadFolderImported", movie, map[string]any{"data": map[string]string{"importedPath": movie.Files[0].Path}})
	f.dispatch(t)
	due, err := f.db.PendingConfirmations(ctx)
	require.NoError(t, err)
	require.Len(t, due, 1)
	old := due[0]
	old.State, old.FinishedAt, old.Seen = store.ConfirmationConfirmed, f.now, []store.ArrFile{{Path: fileRoot + "/movie.mkv"}}
	changed, err := f.db.AdvanceConfirmation(ctx, due[0], old)
	require.NoError(t, err)
	require.True(t, changed)
	server, err := f.db.Connection(ctx, old.ServerID)
	require.NoError(t, err)
	return f, server, old
}

// A file that arrives while the library lists nothing is no part of the waiting
// Retry, so it still gets its refresh when the retried file has returned. The
// other server's pass over the same folder goes on.
func TestFileThatArrivesDuringAnEmptyListOutlivesARetry(t *testing.T) {
	for _, returned := range []bool{false, true} {
		t.Run(fmt.Sprintf("retried file returned %t", returned), func(t *testing.T) {
			ctx := t.Context()
			f, server, old := unmeasuredPlexReceipt(t)
			movie := f.title()
			both := movie
			both.Files = append(slices.Clone(movie.Files), store.ArrFile{Path: movie.Path + "/extra.mkv", Size: 5})
			silo, err := f.db.CreateConnection(ctx, store.Connection{Uses: &groups.Uses{Refreshes: true}, Kind: "silo", URL: "http://silo.invalid", Mapping: server.Mapping, Libraries: server.Libraries, SelectedLibraries: server.SelectedLibraries}, "fixture")
			require.NoError(t, err)
			compareOn := func(server store.Connection, title store.ArrTitle, first bool, files []store.LibraryFile, missing ...store.ArrFile) {
				t.Helper()
				f.now = f.now.Add(5 * time.Minute)
				before, err := f.db.ArrTitles(ctx, f.source.ID)
				require.NoError(t, err)
				var differences []store.RefreshConfirmation
				if len(missing) > 0 {
					differences = []store.RefreshConfirmation{{ServerID: server.ID, ServerRevision: server.Revision, LibraryID: "movies", ConnectionID: f.source.ID, SourceKind: f.source.Kind, Title: title, TitleID: title.ID, Folder: title.Path, Expected: missing, State: store.ConfirmationMismatch, Origin: "compare", TargetRevision: "compare", Difference: store.ProvenMissing, FinishedAt: f.now}}
				}
				require.NoError(t, f.db.SaveLibraryCompare(ctx, server, []store.CompareSource{{Connection: f.source, Before: before, Titles: []store.ArrTitle{title}}}, files, differences, first, f.now, "", nil, ""))
			}
			compare := func(title store.ArrTitle, first bool, files []store.LibraryFile, missing ...store.ArrFile) {
				t.Helper()
				compareOn(server, title, first, files, missing...)
			}
			movieFile := store.LibraryFile{LibraryID: "movies", Path: fileRoot + "/movie.mkv", Size: 123}
			compare(movie, true, []store.LibraryFile{otherFile})
			compareOn(silo, movie, true, []store.LibraryFile{otherFile, movieFile})
			quiet := dispatch.New(f.db, 24*time.Hour, zerolog.Nop(), nil, dispatch.WithClock(f.db.RequestTime))
			require.NoError(t, quiet.RefreshNow(ctx, server.ID, store.UIRefreshTitleID(old)))
			compare(both, false, nil)
			require.NoError(t, f.service.SendHeldNow(ctx, server.ID))
			require.Equal(t, 1, f.refreshCount())
			compareOn(silo, both, false, []store.LibraryFile{otherFile, movieFile}, both.Files[1])
			f.dispatch(t)
			require.Equal(t, []string{"media.invalid", "silo.invalid"}, f.refreshHosts)
			pass, err := f.db.PendingConfirmations(ctx)
			require.NoError(t, err)
			require.Len(t, pass, 1)

			if returned {
				compare(both, false, []store.LibraryFile{otherFile, movieFile}, both.Files[1])
			} else {
				compare(both, false, []store.LibraryFile{otherFile}, both.Files...)
			}
			f.dispatch(t)
			require.NoError(t, f.service.SendHeldNow(ctx, server.ID))
			require.Equal(t, []string{"media.invalid", "silo.invalid", "media.invalid"}, f.refreshHosts, "one refresh covers the folder")
			held, err := f.db.HeldRefreshes(ctx)
			require.NoError(t, err)
			require.Empty(t, held)
			due, err := f.db.PendingConfirmations(ctx)
			require.NoError(t, err)
			require.Len(t, due, 2)
			for _, row := range due {
				require.ElementsMatch(t, both.Files, row.Expected)
				if row.ServerID == silo.ID {
					require.Equal(t, pass[0], row)
				}
			}
		})
	}
}

// An empty list can neither renew nor settle the difference behind a waiting
// Plex Retry, whatever the other side lists meanwhile and however long it lasts.
func TestManualPlexRetryWaitsForAUsableComparison(t *testing.T) {
	type answer struct {
		arrEmpty, plexEmpty, found bool
		later                      time.Duration
	}
	const day = 24 * time.Hour
	for _, tc := range []struct {
		name    string
		answers []answer
	}{
		{"library empty", []answer{{plexEmpty: true}, {plexEmpty: true}}},
		{"arr empty", []answer{{arrEmpty: true}, {arrEmpty: true}}},
		{"arr empty and file returned", []answer{{arrEmpty: true, found: true}, {arrEmpty: true, found: true}}},
		{"file returned before arr is empty", []answer{{found: true}, {arrEmpty: true}}},
		{"both sides in turn over days", []answer{{plexEmpty: true, later: day}, {arrEmpty: true, later: day}, {plexEmpty: true, later: day}}},
	} {
		for _, end := range []string{"still missing", "found", "file replaced", "library deselected", "report only", "folder imported"} {
			t.Run(tc.name+"/"+end, func(t *testing.T) {
				ctx := t.Context()
				f, server, old := unmeasuredPlexReceipt(t)
				movie, original := f.title(), f.records(t)
				compare := func(a answer, titles ...store.ArrTitle) {
					t.Helper()
					f.now = f.now.Add(5*time.Minute + a.later)
					before, err := f.db.ArrTitles(ctx, f.source.ID)
					require.NoError(t, err)
					source := store.CompareSource{Connection: f.source, Before: before, Titles: titles}
					files := []store.LibraryFile{otherFile}
					if a.found {
						files = append(files, store.LibraryFile{LibraryID: "movies", Path: fileRoot + "/movie.mkv", Size: 123})
					}
					if a.arrEmpty {
						source.Titles = nil
					}
					if a.plexEmpty {
						files = nil
					}
					require.NoError(t, f.db.SaveLibraryCompare(ctx, server, []store.CompareSource{source}, files, nil, true, f.now, "", nil, ""))
				}
				waiting := func() bool {
					t.Helper()
					held, err := f.db.HeldRefreshes(ctx)
					require.NoError(t, err)
					return len(held) == 1
				}
				compare(answer{}, movie)
				quiet := dispatch.New(f.db, 24*time.Hour, zerolog.Nop(), nil, dispatch.WithClock(f.db.RequestTime))
				require.NoError(t, quiet.RefreshNow(ctx, server.ID, store.UIRefreshTitleID(old)))
				for _, a := range tc.answers {
					compare(a, movie)
					if !a.arrEmpty && !a.plexEmpty {
						continue
					}
					f.newService()
					require.NoError(t, f.service.SendHeldNow(ctx, server.ID))
					require.True(t, waiting())
					require.Equal(t, 1, f.refreshCount(), "only the import")
				}

				switch end {
				case "still missing":
					compare(answer{}, movie)
				case "found":
					compare(answer{found: true}, movie)
				case "file replaced":
					replaced := movie
					replaced.Files = []store.ArrFile{{Path: movie.Path + "/other.mkv", Size: 7}}
					compare(answer{plexEmpty: true}, replaced)
				case "library deselected":
					server.Libraries = append(server.Libraries, store.Library{ID: "other", Type: "movie", Paths: []string{"/media/Other"}})
					server.SelectedLibraries = []string{"other"}
					_, err := f.db.UpdateConnection(ctx, server, nil)
					require.NoError(t, err)
				case "report only":
					settings, err := f.db.GroupSettings(ctx)
					require.NoError(t, err)
					settings.Settings.Groups[groups.Refreshes].Options[groups.ReportOnly] = true
					require.NoError(t, f.db.SaveGroupSettings(ctx, settings, settings.Settings))
				case "folder imported":
					extra := store.ArrTitle{ID: 77, Name: "Extra", Key: movie.Path + "/extra", Path: movie.Path, Files: []store.ArrFile{{Path: movie.Path + "/extra.mkv", Size: 5}}}
					f.save(t, 2, "downloadFolderImported", extra, map[string]any{"data": map[string]string{"importedPath": extra.Files[0].Path}})
					f.dispatch(t)
				}
				require.NoError(t, f.service.SendHeldNow(ctx, server.ID))
				require.False(t, waiting())
				if end == "still missing" || end == "folder imported" {
					require.Equal(t, 2, f.refreshCount())
					return
				}
				require.Equal(t, 1, f.refreshCount())
				if end != "library deselected" {
					require.Equal(t, original, f.records(t))
				}
			})
		}
	}
}

// An owner retry and the other titles in its folder have independent receipts.
func TestPlexCatalogRetrySharesFolderWithComparison(t *testing.T) {
	for _, tc := range []struct {
		name                  string
		serverOwned, resolved bool
		replacement           int64
	}{
		{"new arr comparison and retry", false, false, 0},
		{"new arr comparison only", false, true, 0},
		{"delivered extra file and retry", true, false, 0},
		{"delivered extra file and resolved retry", true, true, 0},
		{"owner file replaced before delivery", false, false, 130},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			f := newAcceptanceFixture(t, "plex", time.Hour)
			movie := f.title()
			f.save(t, 1, "downloadFolderImported", movie, map[string]any{"data": map[string]string{"importedPath": movie.Files[0].Path}})
			f.dispatch(t)
			finish := func(seen store.ArrFile) store.RefreshConfirmation {
				t.Helper()
				rows, err := f.db.PendingConfirmations(ctx)
				require.NoError(t, err)
				require.Len(t, rows, 1)
				done := rows[0]
				done.State, done.FinishedAt, done.Seen = store.ConfirmationMismatch, f.now, []store.ArrFile{seen}
				changed, err := f.db.AdvanceConfirmation(ctx, rows[0], done)
				require.NoError(t, err)
				require.True(t, changed)
				return done
			}
			const media = fileRoot + "/movie.mkv"
			old := finish(store.ArrFile{Path: media})
			server, err := f.db.Connection(ctx, old.ServerID)
			require.NoError(t, err)
			extra := store.ArrFile{Path: fileRoot + "/extra.mkv", Size: 5}
			other := store.ArrTitle{ID: 77, Name: "Extra", Key: movie.Path + "/extra.mkv", Path: movie.Path, Files: []store.ArrFile{{Path: movie.Path + "/extra.mkv", Size: extra.Size}}}
			second := server
			if !tc.serverOwned {
				second, err = f.db.CreateConnection(ctx, store.Connection{Kind: "radarr", URL: "http://other.invalid", Uses: &groups.Uses{Refreshes: true}}, "fixture")
				require.NoError(t, err)
			}
			compare := func(afterClick bool) {
				t.Helper()
				f.now = f.now.Add(5 * time.Minute)
				before, err := f.db.ArrTitles(ctx, f.source.ID)
				require.NoError(t, err)
				sources := []store.CompareSource{{Connection: f.source, Before: before, Titles: []store.ArrTitle{movie}}}
				files := []store.LibraryFile{otherFile}
				var differences []store.RefreshConfirmation
				missing := func(c store.Connection, title store.ArrTitle) store.RefreshConfirmation {
					return store.RefreshConfirmation{ServerID: server.ID, ServerRevision: server.Revision, ConnectionID: c.ID, SourceKind: "radarr", LibraryID: "movies", TitleID: title.ID, Title: title, Folder: title.Path, Expected: title.Files, State: store.ConfirmationMismatch, Difference: store.ProvenMissing, Origin: "compare", TargetRevision: "compare", FinishedAt: f.now}
				}
				if afterClick && tc.resolved {
					files = append(files, store.LibraryFile{LibraryID: "movies", Path: media, Size: 123})
				} else {
					differences = append(differences, missing(f.source, movie))
				}
				if tc.serverOwned {
					files = append(files, store.LibraryFile{LibraryID: "movies", Path: extra.Path, Size: extra.Size})
					r := missing(server, other)
					r.Expected, r.Absent, r.Seen = nil, []string{other.Key}, []store.ArrFile{extra}
					r.Removal, r.Difference = true, "unknown to arr"
					differences = append(differences, r)
				} else if afterClick {
					previous, err := f.db.ArrTitles(ctx, second.ID)
					require.NoError(t, err)
					sources = append(sources, store.CompareSource{Connection: second, Before: previous, Titles: []store.ArrTitle{other}})
					differences = append(differences, missing(second, other))
				}
				require.NoError(t, f.db.SaveLibraryCompare(ctx, server, sources, files, differences, false, f.now, "", nil, ""))
			}
			compare(false)
			if tc.serverOwned {
				f.now = f.now.Add(2 * time.Minute)
				require.NoError(t, f.service.SendHeldNow(ctx, server.ID))
				require.Equal(t, server.ID, finish(extra).ConnectionID)
			}
			original := f.records(t)
			sent := f.refreshCount()
			quiet := dispatch.New(f.db, 24*time.Hour, zerolog.Nop(), nil, dispatch.WithClock(f.db.RequestTime))
			key := store.UIRefreshTitleID(old)
			require.NoError(t, quiet.RefreshNow(ctx, server.ID, key))
			if tc.replacement > 0 {
				movie.Files[0].Size = tc.replacement
			}
			compare(true)
			if tc.serverOwned {
				require.NoError(t, f.service.SendHeldNow(ctx, server.ID))
			} else {
				pending, err := f.db.PendingRefreshes(ctx)
				require.NoError(t, err)
				want := 1
				if tc.replacement > 0 {
					want++
				}
				require.Len(t, pending, want)
				for _, row := range pending {
					require.True(t, row.CompareOnly)
				}
				f.dispatch(t)
			}
			held, err := f.db.HeldRefreshes(ctx)
			require.NoError(t, err)
			require.Empty(t, held)
			if tc.serverOwned && tc.resolved {
				require.Equal(t, sent, f.refreshCount())
				require.Equal(t, original, f.records(t))
				return
			}
			require.Equal(t, sent+1, f.refreshCount())
			f.files = []store.ArrFile{{Path: media, Size: movie.Files[0].Size}, extra}
			f.now = f.now.Add(time.Hour)
			require.NoError(t, f.service.Pass(ctx, f.now))
			checks, err := f.db.RequestConfirmations(ctx, f.source, movie.ID)
			require.NoError(t, err)
			require.Len(t, checks, 1)
			if tc.resolved {
				require.Equal(t, original[0], checks[0])
			} else {
				require.Equal(t, store.ConfirmationConfirmed, checks[0].State)
				require.True(t, checks[0].FirstSentAt.After(old.FirstSentAt))
				wantFiles := movie.Files
				require.Equal(t, wantFiles, checks[0].Expected)
			}
			require.ErrorIs(t, f.service.RefreshNow(ctx, server.ID, key), store.ErrNotMismatch)
			require.Equal(t, sent+1, f.refreshCount())
		})
	}
}

// Two Radarr connections use the same numeric ID and folder. The first
// title has an old zero-size receipt and the second has its own pass.
func TestPlexSharedFolderReceipts(t *testing.T) {
	for _, tc := range []struct {
		name           string
		sibling        store.ConfirmationState
		resolved, owed bool
		incoming       string
		wantHosts      []string
	}{
		{"disabled retry with owner click", store.ConfirmationRetry, false, true, "disabled with click", []string{"silo.invalid"}},
		{"disabled retry and Silo comparison", store.ConfirmationRetry, false, true, "disabled", []string{"silo.invalid"}},
		{"import delivers automatic retry", store.ConfirmationRetry, false, true, "import", []string{"media.invalid"}},
		{"comparison delivers automatic retry", store.ConfirmationRetry, false, true, "compare", []string{"media.invalid"}},
		{"automatic retry still owed", store.ConfirmationRetry, true, true, "", []string{"media.invalid"}},
		{"automatic retry accepted", store.ConfirmationRetry, true, false, "", nil},
		{"accepted retry and owner still due", store.ConfirmationRetry, false, false, "", []string{"media.invalid"}},
		{"Silo alone needs the folder", store.ConfirmationConfirmed, true, false, "", []string{"silo.invalid"}},
		{"replacement during active pass", store.ConfirmationPending, true, false, "", []string{"media.invalid"}},
		{"replacement after mismatch", store.ConfirmationMismatch, true, false, "", []string{"media.invalid"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			f := newAcceptanceFixture(t, "plex", time.Hour)
			first := f.source
			movie, other := f.title(), f.title()
			other.Files = []store.ArrFile{{Path: movie.Path + "/other.mkv", Size: 200}}
			save := func(title store.ArrTitle) {
				f.save(t, 1, "downloadFolderImported", title, map[string]any{"data": map[string]string{"importedPath": title.Files[0].Path}})
			}
			save(movie)
			second, err := f.db.CreateConnection(ctx, store.Connection{Kind: "radarr", URL: "http://second.invalid", Uses: &groups.Uses{Refreshes: true}}, "fixture")
			require.NoError(t, err)
			f.source = second
			save(other)
			f.dispatch(t)
			due, err := f.db.PendingConfirmations(ctx)
			require.NoError(t, err)
			require.Len(t, due, 2)
			owner, sibling := due[0], due[1]
			if owner.ConnectionID != first.ID {
				owner, sibling = sibling, owner
			}
			plex, err := f.db.Connection(ctx, owner.ServerID)
			require.NoError(t, err)
			advance := func(previous, next store.RefreshConfirmation) {
				t.Helper()
				ok, err := f.db.AdvanceConfirmation(ctx, previous, next)
				require.NoError(t, err)
				require.True(t, ok)
			}
			old := owner
			old.State, old.FinishedAt = store.ConfirmationMismatch, f.now
			old.Seen = []store.ArrFile{{Path: fileRoot + "/movie.mkv"}}
			advance(owner, old)
			next := sibling
			f.now = f.now.Add(time.Hour)
			switch tc.sibling {
			case store.ConfirmationRetry:
				if tc.owed {
					next.State, next.RetryAt = store.ConfirmationRetry, f.now
					advance(sibling, next)
				} else {
					require.NoError(t, f.service.Pass(ctx, f.now))
				}
			case store.ConfirmationConfirmed:
				next.MarkConfirmed(f.now)
				advance(sibling, next)
			case store.ConfirmationMismatch:
				next.State, next.FinishedAt = store.ConfirmationMismatch, f.now
				next.Seen = []store.ArrFile{{Path: fileRoot + "/other.mkv", Size: 77}}
				advance(sibling, next)
			}
			read := func() store.RefreshConfirmation {
				t.Helper()
				for _, r := range f.records(t) {
					if r.ServerID == plex.ID && r.ConnectionID == second.ID {
						return r
					}
				}
				t.Fatal("missing sibling receipt")
				return store.RefreshConfirmation{}
			}
			prior := read()
			require.Equal(t, tc.sibling, prior.State)
			compare := func(server store.Connection, presentA, presentB bool) {
				t.Helper()
				f.now = f.now.Add(5 * time.Minute)
				sources := make([]store.CompareSource, 0, 2)
				var files []store.LibraryFile
				var differences []store.RefreshConfirmation
				for _, item := range []struct {
					source  store.Connection
					title   store.ArrTitle
					present bool
				}{
					{first, movie, presentA}, {second, other, presentB},
				} {
					before, err := f.db.ArrTitles(ctx, item.source.ID)
					require.NoError(t, err)
					sources = append(sources, store.CompareSource{Connection: item.source, Before: before, Titles: []store.ArrTitle{item.title}})
					if item.present {
						file := item.title.Files[0]
						files = append(files, store.LibraryFile{LibraryID: "movies", Path: connections.MappedPath(plex.Mapping, file.Path), Size: file.Size})
					} else {
						differences = append(differences, store.RefreshConfirmation{ServerID: server.ID, ServerRevision: server.Revision, ConnectionID: item.source.ID, SourceKind: "radarr", LibraryID: "movies", TitleID: item.title.ID, Title: item.title, Folder: movie.Path, Expected: item.title.Files, State: store.ConfirmationMismatch, Difference: store.ProvenMissing, Origin: "compare", TargetRevision: "compare", FinishedAt: f.now})
					}
				}
				require.NoError(t, f.db.SaveLibraryCompare(ctx, server, sources, files, differences, false, f.now, "", nil, ""))
			}
			replaced := tc.sibling == store.ConfirmationPending || tc.sibling == store.ConfirmationMismatch
			setRetries := func(enabled bool) {
				t.Helper()
				snap, err := f.db.GroupSettings(ctx)
				require.NoError(t, err)
				snap.Settings.Groups[groups.Refreshes].Options[groups.Retries] = enabled
				require.NoError(t, f.db.SaveGroupSettings(ctx, snap, snap.Settings))
			}
			addSilo := func() store.Connection {
				t.Helper()
				silo, err := f.db.CreateConnection(ctx, store.Connection{Kind: "silo", URL: "http://silo.invalid", Uses: &groups.Uses{Refreshes: true}, Mapping: plex.Mapping, Libraries: plex.Libraries, SelectedLibraries: plex.SelectedLibraries}, "fixture")
				require.NoError(t, err)
				return silo
			}
			disabled := tc.incoming == "disabled" || tc.incoming == "disabled with click"
			reserve := func() {
				t.Helper()
				compare(plex, false, true)
				quiet := dispatch.New(f.db, 24*time.Hour, zerolog.Nop(), nil, dispatch.WithClock(f.db.RequestTime))
				require.NoError(t, quiet.RefreshNow(ctx, plex.ID, store.UIRefreshTitleID(old)))
			}
			switch tc.incoming {
			case "disabled", "disabled with click":
				if tc.incoming == "disabled with click" {
					reserve()
				}
				setRetries(false)
				compare(addSilo(), false, true)
			case "import", "compare":
				f.source, err = f.db.CreateConnection(ctx, store.Connection{Kind: "radarr", URL: "http://third.invalid", Uses: &groups.Uses{Refreshes: true}}, "fixture")
				require.NoError(t, err)
				third := f.title()
				third.Files[0].Path = third.Path + "/third.mkv"
				if tc.incoming == "import" {
					save(third)
				} else {
					f.now = f.now.Add(5 * time.Minute)
					before, err := f.db.ArrTitles(ctx, f.source.ID)
					require.NoError(t, err)
					source := store.CompareSource{Connection: f.source, Before: before, Titles: []store.ArrTitle{third}}
					missing := store.RefreshConfirmation{
						ServerID: plex.ID, ServerRevision: plex.Revision, ConnectionID: f.source.ID, SourceKind: "radarr",
						LibraryID: "movies", TitleID: third.ID, Title: third, Folder: movie.Path, Expected: third.Files,
						State: store.ConfirmationMismatch, Difference: store.ProvenMissing, Origin: "compare", TargetRevision: "compare", FinishedAt: f.now,
					}
					require.NoError(t, f.db.SaveLibraryCompare(ctx, plex, []store.CompareSource{source}, nil, []store.RefreshConfirmation{missing}, false, f.now, "", nil, ""))
				}
			default:
				reserve()
				if tc.sibling == store.ConfirmationRetry {
					compare(plex, tc.resolved, true)
				} else {
					silo := addSilo()
					if replaced {
						other.Files = []store.ArrFile{{Path: other.Files[0].Path, Size: 210}}
						compare(silo, true, true)
						compare(plex, true, false)
					} else {
						compare(plex, true, true)
						compare(silo, true, false)
					}
				}
			}
			require.NoError(t, f.db.Close())
			f.db, err = storetest.Open(ctx, f.database, store.WithClock(func() time.Time { return f.now }))
			require.NoError(t, err)
			f.newService()
			from := f.refreshCount()
			f.dispatch(t)
			require.NoError(t, f.service.SendHeldNow(ctx, plex.ID))
			require.ElementsMatch(t, tc.wantHosts, f.refreshHosts[from:])
			after := read()
			switch {
			case disabled:
				require.Equal(t, prior, after)
				setRetries(true)
				f.dispatch(t)
				require.ElementsMatch(t, []string{"silo.invalid", "media.invalid"}, f.refreshHosts[from:])
				require.True(t, read().RetryAt.After(prior.RetryAt))
			case tc.owed:
				require.True(t, after.RetryAt.After(prior.RetryAt))
				// Once the mixed send has been accepted, another owner hold
				// must not see the earlier automatic reservation as unpaid.
				reserve()
				compare(plex, true, true)
				n := f.refreshCount()
				require.NoError(t, f.service.SendHeldNow(ctx, plex.ID))
				require.Equal(t, n, f.refreshCount())
				require.Equal(t, after, read())
			case replaced:
				require.Equal(t, prior.TargetRevision, after.TargetRevision)
				require.Equal(t, store.ConfirmationPending, after.State)
				wantFiles := other.Files
				require.Equal(t, wantFiles, after.Expected)
				compare(plex, true, false)
				n := f.refreshCount()
				f.dispatch(t)
				require.Equal(t, n, f.refreshCount())
				f.files = []store.ArrFile{{Path: fileRoot + "/movie.mkv", Size: 123}, {Path: fileRoot + "/other.mkv", Size: 210}}
				f.now = f.now.Add(time.Hour)
				require.NoError(t, f.service.Pass(ctx, f.now))
				require.Equal(t, store.ConfirmationConfirmed, read().State)
				require.Equal(t, n, f.refreshCount())
			default:
				require.Equal(t, prior, after)
			}
		})
	}
}

// A second server can save the replacement before Plex proves it missing.
// The new delivery then shares the old target revision, even after restart.
func TestReplacementPreservesSiblingReceipt(t *testing.T) {
	for _, state := range []store.ConfirmationState{store.ConfirmationPending, store.ConfirmationConfirmed, store.ConfirmationMismatch} {
		t.Run(string(state), func(t *testing.T) {
			ctx := t.Context()
			f := newAcceptanceFixture(t, "plex", time.Hour)
			title := f.title()
			first := title.Files[0]
			save := func(id int64, file store.ArrFile) {
				t.Helper()
				f.save(t, id, "downloadFolderImported", title, map[string]any{"data": map[string]string{"importedPath": file.Path}})
				f.dispatch(t)
			}
			pass := func() {
				t.Helper()
				f.now = f.now.Add(time.Hour)
				require.NoError(t, f.service.Pass(ctx, f.now))
			}
			save(1, first)
			f.files = []store.ArrFile{{Path: fileRoot + "/movie.mkv", Size: first.Size}}
			pass()
			firstAt := f.now
			second := store.ArrFile{Path: title.Path + "/second.mkv", Size: 200}
			title.Files = []store.ArrFile{first, second}
			save(2, second)
			switch state {
			case store.ConfirmationConfirmed:
				f.files = append(f.files, store.ArrFile{Path: fileRoot + "/second.mkv", Size: second.Size})
				pass()
			case store.ConfirmationMismatch:
				pass()
				pass()
			}
			prior := f.records(t)[0]
			require.Equal(t, state, prior.State)
			require.Equal(t, firstAt, prior.ConfirmedAt(first))
			plex, err := f.db.Connection(ctx, prior.ServerID)
			require.NoError(t, err)
			silo, err := f.db.CreateConnection(ctx, store.Connection{Kind: "silo", URL: "http://silo.invalid", Uses: &groups.Uses{Refreshes: true}, Mapping: plex.Mapping, Libraries: plex.Libraries, SelectedLibraries: plex.SelectedLibraries}, "fixture")
			require.NoError(t, err)
			second.Size = 210
			title.Files = []store.ArrFile{first, second}
			compare := func(server store.Connection, missing ...store.RefreshConfirmation) {
				t.Helper()
				f.now = f.now.Add(5 * time.Minute)
				before, err := f.db.ArrTitles(ctx, f.source.ID)
				require.NoError(t, err)
				source := store.CompareSource{Connection: f.source, Before: before, Titles: []store.ArrTitle{title}}
				require.NoError(t, f.db.SaveLibraryCompare(ctx, server, []store.CompareSource{source}, []store.LibraryFile{otherFile}, missing, false, f.now, "", nil, ""))
			}
			compare(silo)
			miss := store.RefreshConfirmation{ServerID: plex.ID, ServerRevision: plex.Revision, ConnectionID: f.source.ID, SourceKind: f.source.Kind,
				LibraryID: "movies", TitleID: title.ID, Title: title, Folder: title.Path, Expected: []store.ArrFile{second},
				State: store.ConfirmationMismatch, Difference: store.ProvenMissing, Origin: "compare", TargetRevision: "compare", FinishedAt: f.now}
			compare(plex, miss)
			if state == store.ConfirmationMismatch {
				deny := dispatch.New(f.db, time.Minute, zerolog.Nop(), dispatchTransport(func(*http.Request) (*http.Response, error) {
					return &http.Response{StatusCode: http.StatusForbidden, Body: http.NoBody}, nil
				}), dispatch.WithAnchorPath(f.anchor), dispatch.WithClock(f.db.RequestTime))
				f.now = f.now.Add(2 * time.Minute)
				require.ErrorContains(t, deny.Dispatch(ctx, f.now), "HTTP 403")
				require.NoError(t, f.db.Close())
				f.db, err = storetest.Open(ctx, f.database, store.WithClock(func() time.Time { return f.now }))
				require.NoError(t, err)
				f.newService()
				require.Equal(t, []store.RefreshConfirmation{prior}, f.records(t))
				require.ErrorIs(t, f.service.RefreshNow(ctx, plex.ID, store.UIRefreshTitleID(prior)), store.ErrNotMismatch)
				compare(plex, miss)
			}
			f.dispatch(t)
			f.files = []store.ArrFile{{Path: fileRoot + "/movie.mkv", Size: first.Size}, {Path: fileRoot + "/second.mkv", Size: second.Size}}
			pass()
			for _, row := range f.records(t) {
				if row.ServerID == plex.ID {
					require.Equal(t, store.ConfirmationConfirmed, row.State)
					require.Equal(t, []store.ArrFile{first, second}, row.Expected)
					require.Equal(t, firstAt, row.ConfirmedAt(first))
					require.Equal(t, f.now, row.ConfirmedAt(second))
					return
				}
			}
			t.Fatal("missing Plex receipt")
		})
	}
}

// A new target revision does not by itself disprove a terminal file miss.
// The owner can still retry that file. A second refusal must not change the
// original receipt, and a replacement must invalidate the old action.
func TestMismatchAfterRejectedImport(t *testing.T) {
	for _, change := range []string{"same file", "renamed", "old path reused", "held with new target", "held after rejection", "held with reused target", "report only", "first comparison"} {
		t.Run(change, func(t *testing.T) {
			ctx := t.Context()
			f := newAcceptanceFixture(t, "plex", time.Hour)
			title := f.title()
			save := func(id int64) {
				t.Helper()
				f.save(t, id, "downloadFolderImported", title, map[string]any{"data": map[string]string{"importedPath": title.Files[0].Path}})
			}
			if change == "renamed" || change == "old path reused" {
				f.save(t, 1, "movieFileRenamed", title, map[string]any{"data": map[string]string{"sourcePath": title.Path + "/before.mkv", "path": title.Files[0].Path}})
			} else {
				save(1)
			}
			f.dispatch(t)
			for range 2 {
				f.now = f.now.Add(time.Hour)
				require.NoError(t, f.service.Pass(ctx, f.now))
			}
			prior := f.records(t)[0]
			require.Equal(t, store.ConfirmationMismatch, prior.State)
			id := store.UIRefreshTitleID(prior)
			plex, err := f.db.Connection(ctx, prior.ServerID)
			require.NoError(t, err)
			deny := dispatch.New(f.db, time.Minute, zerolog.Nop(), dispatchTransport(func(*http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: http.StatusForbidden, Body: http.NoBody}, nil
			}), dispatch.WithAnchorPath(f.anchor), dispatch.WithClock(f.db.RequestTime))
			compare := func(server store.Connection, first bool, diffs ...store.RefreshConfirmation) {
				t.Helper()
				f.now = f.now.Add(5 * time.Minute)
				before, err := f.db.ArrTitles(ctx, f.source.ID)
				require.NoError(t, err)
				source := store.CompareSource{Connection: f.source, Before: before, Titles: []store.ArrTitle{title}}
				require.NoError(t, f.db.SaveLibraryCompare(ctx, server, []store.CompareSource{source}, []store.LibraryFile{otherFile}, diffs, first, f.now, "", nil, ""))
			}
			if change == "held after rejection" {
				save(2)
				f.now = f.now.Add(3 * time.Minute)
				require.ErrorContains(t, deny.Dispatch(ctx, f.now), "HTTP 403")
			}
			unchanged := change == "same file" || change == "renamed"
			if change == "old path reused" {
				title.Files = append(title.Files, store.ArrFile{Path: title.Path + "/before.mkv", Size: 5})
			} else if !unchanged {
				quiet := dispatch.New(f.db, 24*time.Hour, zerolog.Nop(), nil, dispatch.WithClock(f.db.RequestTime))
				require.NoError(t, quiet.RefreshNow(ctx, plex.ID, id))
				title.Files[0].Size = 210
			}
			miss := store.RefreshConfirmation{ServerID: plex.ID, ServerRevision: plex.Revision, ConnectionID: f.source.ID, SourceKind: f.source.Kind,
				LibraryID: "movies", TitleID: title.ID, Title: title, Folder: title.Path, Expected: title.Files,
				State: store.ConfirmationMismatch, Difference: store.ProvenMissing, Origin: "compare", TargetRevision: "compare", FinishedAt: f.now}
			var silo store.Connection
			switch change {
			case "same file", "renamed", "old path reused":
				save(2)
			case "held with new target":
				compare(plex, false, miss)
			default:
				silo, err = f.db.CreateConnection(ctx, store.Connection{Kind: "silo", URL: "http://silo.invalid", Uses: &groups.Uses{Refreshes: true}, Mapping: plex.Mapping, Libraries: plex.Libraries, SelectedLibraries: plex.SelectedLibraries}, "fixture")
				require.NoError(t, err)
				compare(silo, false)
				compare(plex, false, miss)
			}
			f.now = f.now.Add(3 * time.Minute)
			require.ErrorContains(t, deny.Dispatch(ctx, f.now), "HTTP 403")
			require.Equal(t, prior, f.records(t)[0])
			snapshot, err := f.db.RefreshConfirmationSnapshot(ctx)
			require.NoError(t, err)
			require.Len(t, snapshot, 1)
			require.Equal(t, !unchanged, snapshot[0].Superseded)
			if unchanged {
				// A different server's miss can queue this folder without
				// authorizing another automatic send for the Plex backlog.
				silo, err = f.db.CreateConnection(ctx, store.Connection{Kind: "silo", URL: "http://silo.invalid", Uses: &groups.Uses{Refreshes: true}, Mapping: plex.Mapping, Libraries: plex.Libraries, SelectedLibraries: plex.SelectedLibraries}, "fixture")
				require.NoError(t, err)
				peer := miss
				peer.ServerID, peer.ServerRevision = silo.ID, silo.Revision
				compare(silo, false, peer)
				pending, err := f.db.PendingRefreshFolder(ctx, title.Path)
				require.NoError(t, err)
				require.NotEmpty(t, pending)
				targets, err := f.db.RefreshTargets(ctx, plex, title.Path, pending)
				require.NoError(t, err)
				require.Empty(t, targets)
				require.NoError(t, f.db.CompleteRefresh(ctx, pending, []store.Connection{silo}))
				compare(plex, false, miss)
				f.dispatch(t)
				require.Equal(t, 2, f.refreshCount())
				require.ErrorContains(t, deny.RefreshNow(ctx, plex.ID, id), "HTTP 403")
				require.Equal(t, prior, f.records(t)[0])
				require.NoError(t, f.service.RefreshNow(ctx, plex.ID, id))
				require.Equal(t, 3, f.refreshCount())
				require.Equal(t, store.ConfirmationPending, f.records(t)[0].State)
				return
			}
			require.ErrorIs(t, f.service.RefreshNow(ctx, plex.ID, id), store.ErrNotMismatch)
			if change == "old path reused" {
				// The former path is in use. The old action is invalid, but a
				// fresh miss for the other file still needs one delivery.
				miss.Expected = title.Files[:1]
				for range 2 {
					compare(plex, false, miss)
					f.dispatch(t)
				}
				require.Equal(t, 3, f.refreshCount())
				require.ElementsMatch(t, title.Files, f.records(t)[0].Expected)
				require.Empty(t, f.records(t)[0].Absent)
			}
			if change == "held with reused target" || change == "held after rejection" {
				// If the arr returns to the first file, a retired receipt
				// cannot cover the new miss or suppress its first send.
				title = f.title()
				compare(silo, false)
				miss.Title, miss.Expected = title, title.Files
				for range 2 {
					compare(plex, false, miss)
					f.dispatch(t)
				}
				sends := 0
				for _, host := range f.refreshHosts {
					if host == "media.invalid" {
						sends++
					}
				}
				require.Equal(t, 3, sends, "original, retry and one new send")
			}
			if change == "report only" {
				settings, err := f.db.GroupSettings(ctx)
				require.NoError(t, err)
				settings.Settings.Groups[groups.Refreshes].Options[groups.ReportOnly] = true
				require.NoError(t, f.db.SaveGroupSettings(ctx, settings, settings.Settings))
			}
			if change == "report only" || change == "first comparison" {
				compare(plex, change == "first comparison", miss)
				f.dispatch(t)
				require.Equal(t, 2, f.refreshCount())
				require.Equal(t, miss, f.records(t)[0])
			}
		})
	}
}

func TestRestrictedMismatchAfterSiblingComparison(t *testing.T) {
	for _, kind := range []string{"jellyfin", "emby"} {
		for _, event := range []string{"import", "rename", "delete last"} {
			t.Run(kind+"/"+event, func(t *testing.T) {
				ctx := t.Context()
				f := newFileFixture(t, kind)
				title := f.title()
				f.files = []store.ArrFile{{Path: "/media/Movies/Other/other.mkv", Size: 123}}
				want := []string{"Modified " + fileRoot + "/movie.mkv"}
				switch event {
				case "delete last":
					f.files = []store.ArrFile{{Path: fileRoot + "/movie.mkv", Size: 123}}
					old := title.Files[0].Path
					title.Files = []store.ArrFile{}
					f.save(t, 1, "movieFileDeleted", title, map[string]any{"sourceTitle": old, "data": map[string]string{"reason": "Manual"}})
					if kind == "emby" {
						want = []string{"/Items/00000000000000000000000000000002/Refresh"}
					}
				case "rename":
					f.save(t, 1, "movieFileRenamed", title, map[string]any{"data": map[string]string{"sourcePath": title.Path + "/before.mkv", "path": title.Files[0].Path}})
					want = append(want, "Modified "+fileRoot+"/before.mkv")
				default:
					f.imported(t, 1, title, 0)
				}
				f.dispatch(t)
				for range 2 {
					f.now = f.now.Add(time.Hour)
					require.NoError(t, f.service.Pass(ctx, f.now))
				}
				prior := f.records(t)[0]
				require.Equal(t, store.ConfirmationMismatch, prior.State)
				silo, err := f.db.CreateConnection(ctx, store.Connection{Kind: "silo", URL: "http://silo.invalid", Uses: &groups.Uses{Refreshes: true},
					Mapping: f.server.Mapping, Libraries: []store.Library{{ID: "movies", Paths: []string{"/media/Movies"}}}, SelectedLibraries: []string{"movies"}}, "fixture")
				require.NoError(t, err)
				before, err := f.db.ArrTitles(ctx, f.source.ID)
				require.NoError(t, err)
				title.Files = append(title.Files, store.ArrFile{Path: title.Path + "/extra.mkv", Size: 5})
				source := store.CompareSource{Connection: f.source, Before: before, Titles: []store.ArrTitle{title}}
				miss := store.RefreshConfirmation{ServerID: silo.ID, ServerRevision: silo.Revision, ConnectionID: f.source.ID, TitleID: title.ID, Title: title, Folder: title.Path, Expected: title.Files[len(title.Files)-1:], State: store.ConfirmationMismatch, Origin: "compare", TargetRevision: "compare", Difference: store.ProvenMissing}
				require.NoError(t, f.db.SaveLibraryCompare(ctx, silo, []store.CompareSource{source}, nil, []store.RefreshConfirmation{miss}, false, f.now, "", nil, ""))
				snapshot, err := f.db.RefreshConfirmationSnapshot(ctx)
				require.NoError(t, err)
				require.Equal(t, []store.RefreshConfirmation{prior}, snapshot)
				pending, err := f.db.PendingRefreshFolder(ctx, title.Path)
				require.NoError(t, err)
				require.NotEmpty(t, pending)
				targets, err := f.db.RefreshTargets(ctx, f.server, title.Path, pending)
				require.NoError(t, err)
				require.Empty(t, targets)
				require.NoError(t, f.db.CompleteRefresh(ctx, pending, []store.Connection{silo}))
				beforeRetry := len(f.writes)
				require.NoError(t, f.service.RefreshNow(ctx, f.server.ID, store.UIRefreshTitleID(prior)))
				require.ElementsMatch(t, want, f.writes[beforeRetry:])
				// Only the changed paths were written. The pass still needs
				// every expected file and must verify the removal.
				require.Equal(t, prior.Absent, f.records(t)[0].Absent)
				require.ElementsMatch(t, title.Files, f.records(t)[0].Expected)
				f.files = []store.ArrFile{{Path: fileRoot + "/movie.mkv", Size: 123}}
				f.now = f.now.Add(time.Hour)
				require.NoError(t, f.service.Pass(ctx, f.now))
				require.Equal(t, store.ConfirmationRetry, f.records(t)[0].State)
			})
		}
	}
}

func TestComparisonPreservesFirstConfirmation(t *testing.T) {
	for _, kind := range []string{"plex", "silo"} {
		for _, mode := range []string{"first", "report only", "resolved", "edit before", "edit between", "edit then resolve"} {
			t.Run(kind+"/"+mode, func(t *testing.T) {
				ctx := t.Context()
				f := newAcceptanceFixture(t, kind, time.Hour)
				title := f.title()
				save := func(id int64, file store.ArrFile) {
					t.Helper()
					f.save(t, id, "downloadFolderImported", title, map[string]any{"data": map[string]string{"importedPath": file.Path}})
				}
				f.files = []store.ArrFile{{Path: fileRoot + "/movie.mkv", Size: 123}}
				save(1, title.Files[0])
				f.dispatch(t)
				f.now = f.now.Add(time.Hour)
				require.NoError(t, f.service.Pass(ctx, f.now))
				first := f.records(t)[0]
				require.Equal(t, store.ConfirmationConfirmed, first.State)
				server, err := f.db.Connection(ctx, first.ServerID)
				require.NoError(t, err)

				f.now = f.now.Add(48 * time.Hour)
				extra := store.ArrFile{Path: title.Path + "/extra.mkv", Size: 5}
				title.Files = append(title.Files, extra)
				save(2, extra)
				deny := dispatch.New(f.db, time.Minute, zerolog.Nop(), dispatchTransport(func(*http.Request) (*http.Response, error) {
					return &http.Response{StatusCode: http.StatusForbidden, Body: http.NoBody}, nil
				}), dispatch.WithAnchorPath(f.anchor), dispatch.WithClock(f.db.RequestTime))
				f.now = f.now.Add(3 * time.Minute)
				require.ErrorContains(t, deny.Dispatch(ctx, f.now), "403")

				reportOnly := func(enabled bool) {
					t.Helper()
					settings, err := f.db.GroupSettings(ctx)
					require.NoError(t, err)
					settings.Settings.Groups[groups.Refreshes].Options[groups.ReportOnly] = enabled
					require.NoError(t, f.db.SaveGroupSettings(ctx, settings, settings.Settings))
				}
				edit := func() {
					t.Helper()
					previous := server.Revision
					server.Libraries = append(server.Libraries, store.Library{ID: "tv", Name: "TV", Paths: []string{"/media/TV"}})
					server.SelectedLibraries = append(server.SelectedLibraries, "tv")
					server, err = f.db.UpdateConnection(ctx, server, nil)
					require.NoError(t, err)
					require.NotEqual(t, previous, server.Revision)
				}
				if mode == "edit before" {
					edit()
				}
				if mode != "first" {
					reportOnly(true)
				}
				compare := func(diffs ...store.RefreshConfirmation) {
					t.Helper()
					f.now = f.now.Add(5 * time.Minute)
					before, err := f.db.ArrTitles(ctx, f.source.ID)
					require.NoError(t, err)
					source := store.CompareSource{Connection: f.source, Before: before, Titles: []store.ArrTitle{title}}
					require.NoError(t, f.db.SaveLibraryCompare(ctx, server, []store.CompareSource{source}, []store.LibraryFile{otherFile}, diffs, mode == "first", f.now, "", nil, ""))
				}
				missing := func() {
					t.Helper()
					compare(store.RefreshConfirmation{ServerID: server.ID, ServerRevision: server.Revision, ConnectionID: f.source.ID, SourceKind: f.source.Kind,
						LibraryID: "movies", TitleID: title.ID, Title: title, Folder: title.Path, Expected: []store.ArrFile{extra},
						State: store.ConfirmationMismatch, Difference: store.ProvenMissing, Origin: "compare", TargetRevision: "compare", FinishedAt: f.now})
					snapshot, err := f.db.RefreshConfirmationSnapshot(ctx)
					require.NoError(t, err)
					require.Len(t, snapshot, 1)
					require.Equal(t, server.Revision, snapshot[0].ServerRevision)
					require.Equal(t, store.ConfirmationMismatch, snapshot[0].State)
				}
				missing()
				if mode == "edit between" || mode == "edit then resolve" {
					edit()
				}
				if mode == "edit between" {
					missing()
				}
				if mode == "resolved" || mode == "edit then resolve" {
					compare()
					snapshot, err := f.db.RefreshConfirmationSnapshot(ctx)
					require.NoError(t, err)
					require.Len(t, snapshot, 1)
					require.Equal(t, first.FinishedAt, snapshot[0].FinishedAt)
					require.True(t, snapshot[0].Superseded, "the earlier confirmation is history, not current proof")
					if mode == "resolved" {
						missing()
					}
				}
				if mode != "first" {
					reportOnly(false)
				}
				f.dispatch(t)
				require.Equal(t, 1, f.refreshCount())
				save(3, extra)
				f.dispatch(t)
				f.files = append(f.files, store.ArrFile{Path: fileRoot + "/extra.mkv", Size: 5})
				f.now = f.now.Add(time.Hour)
				require.NoError(t, f.service.Pass(ctx, f.now))
				row := f.records(t)[0]
				require.Equal(t, store.ConfirmationConfirmed, row.State)
				require.Equal(t, first.FinishedAt, row.ConfirmedAt(title.Files[0]))
				require.Equal(t, f.now, row.ConfirmedAt(extra))
				digest, err := f.db.ConfirmedActivity(ctx, f.source)
				require.NoError(t, err)
				require.Len(t, digest, 1)
				require.Equal(t, first.FinishedAt, digest[0].Observation.ConfirmedAt(title.Files[0]))
			})
		}
	}
}
