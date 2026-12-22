// SPDX-License-Identifier: GPL-2.0-or-later

package dispatch_test

import (
	"net/http"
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
		{"positive confirmation is final", store.ConfirmationConfirmed, 123, 123, "blocked"},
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
				var files []store.LibraryFile
				var differences []store.RefreshConfirmation
				if found {
					files = []store.LibraryFile{{LibraryID: "movies", Path: name, Size: 123}}
				} else {
					differences = []store.RefreshConfirmation{{ServerID: server.ID, ServerRevision: server.Revision, LibraryID: "movies", ConnectionID: f.source.ID, SourceKind: f.source.Kind, Title: fresh, TitleID: fresh.ID, Folder: fresh.Path, Expected: fresh.Files, State: store.ConfirmationMismatch, Origin: "compare", TargetRevision: "compare", Difference: store.ProvenMissing, FinishedAt: f.now}}
				}
				require.NoError(t, f.db.SaveLibraryCompare(ctx, server, []store.CompareSource{source}, files, differences, first, f.now, "", nil, ""))
			}
			compare(true, false)
			key := store.UIRefreshTitleID(old)
			quiet := dispatch.New(f.db, 24*time.Hour, zerolog.Nop(), nil, dispatch.WithClock(f.db.RequestTime))
			err = quiet.RefreshNow(ctx, server.ID, key)
			if tc.outcome == "blocked" {
				require.ErrorIs(t, err, store.ErrNotMismatch)
				require.Equal(t, original, f.records(t))
				return
			}
			require.NoError(t, err)
			if tc.outcome == "shared retry" {
				require.NoError(t, quiet.RefreshNow(ctx, server.ID, store.UIRefreshTitleID(sibling)))
			}
			compare(false, tc.outcome == "resolved" || shared)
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
