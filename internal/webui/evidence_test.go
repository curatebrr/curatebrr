// SPDX-License-Identifier: GPL-2.0-or-later

package webui_test

import (
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/dispatch"
	"github.com/curatebrr/curatebrr/internal/store"
)

func TestHistoricalPlexReceipts(t *testing.T) {
	for _, tc := range []struct {
		name                                   string
		state                                  store.ConfirmationState
		size, seen                             int64
		missing, partial, zeroSibling, oldPath bool
		display                                string
		mismatches                             int
	}{
		{name: "two zeros", state: store.ConfirmationConfirmed, display: "Unknown"},
		{name: "one zero", state: store.ConfirmationMismatch, size: 12, display: "Unknown"},
		{name: "arr size unknown", state: store.ConfirmationMismatch, seen: 12, display: "Unknown"},
		{name: "legacy comparison omitted matching sibling", state: store.ConfirmationMismatch, size: 12, partial: true, display: "Unknown"},
		{name: "path missing", state: store.ConfirmationMismatch, missing: true, display: "Mismatch", mismatches: 1},
		{name: "old name still present", state: store.ConfirmationMismatch, size: 12, oldPath: true, display: "Mismatch", mismatches: 1},
		{name: "positive difference", state: store.ConfirmationMismatch, size: 12, seen: 14, display: "Mismatch", mismatches: 1},
		{name: "positive conflict and zero sibling", state: store.ConfirmationMismatch, size: 12, seen: 14, zeroSibling: true, display: "Mismatch", mismatches: 1},
		{name: "matching file and zero sibling", state: store.ConfirmationMismatch, size: 12, seen: 12, zeroSibling: true, display: "Unknown"},
		{name: "positive match", state: store.ConfirmationConfirmed, size: 12, seen: 12, display: "Confirmed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			f := setup(t, "radarr")
			f.at = f.db.RequestTime()
			const name = "/Media/Test/file.mkv"
			title := store.ArrTitle{ID: 1, Key: "/Media/Test", Path: "/Media/Test", Name: "Test", ExternalID: "tmdb:42", Files: []store.ArrFile{{Path: name, Size: tc.size}}}
			if tc.partial || tc.zeroSibling {
				title.Files = append(title.Files, store.ArrFile{Path: "/Media/Test/second.mkv", Size: 20})
			}
			event := store.ArrEvent{Type: "downloadFolderImported", Date: f.at, TitleID: 1, TitleKey: title.Key, HistoryID: 1, Payload: []byte(`{"data":{"importedPath":"/Media/Test/file.mkv"}}`)}
			require.NoError(t, f.db.SaveArrPoll(ctx, f.source, f.at, []store.ArrEvent{event}, []store.ArrTitle{title}, false))
			pending, err := f.db.PendingRefreshFolder(ctx, title.Path)
			require.NoError(t, err)
			targets, err := f.db.RefreshTargets(ctx, f.server, title.Path, pending)
			require.NoError(t, err)
			require.Len(t, targets, 1)
			r := &targets[0]
			r.State, r.FinishedAt = tc.state, f.at.Add(time.Hour)
			if tc.partial {
				r.Difference = "missing on server" // A stale reason retained by the old comparison.
			}
			if !tc.missing {
				r.Seen = []store.ArrFile{{Path: name, Size: tc.seen}}
			}
			if tc.oldPath {
				r.Absent = []string{"/Media/Test/old.mkv"}
				r.Seen = append(r.Seen, store.ArrFile{Path: r.Absent[0], Size: 12})
			}
			if tc.zeroSibling {
				r.Difference = "size differs"
				r.Seen = append(r.Seen, store.ArrFile{Path: title.Files[1].Path})
			}
			require.NoError(t, f.db.RecordRefreshSent(ctx, f.server, targets, f.at, false))
			require.NoError(t, f.db.CompleteRefresh(ctx, pending, []store.Connection{f.server}))
			original, err := f.db.RefreshConfirmations(ctx)
			require.NoError(t, err)
			var list struct {
				activity
				Summary struct{ Mismatches, AwaitingConfirmation int }
			}
			f.get(t, "/ui/activity?state="+tc.display, &list)
			require.Len(t, list.Items, 1)
			require.Equal(t, tc.display, list.Items[0].State)
			require.Equal(t, tc.mismatches, list.Summary.Mismatches)
			require.Zero(t, list.Summary.AwaitingConfirmation)
			var detail struct{ Rows, Events []struct{ State string } }
			f.get(t, "/titles/movie/42/refresh", &detail)
			require.Len(t, detail.Rows, 1)
			require.Equal(t, tc.display, detail.Rows[0].State)
			require.NotEmpty(t, detail.Events)
			require.Equal(t, tc.display, detail.Events[0].State)
			var issues struct{ Items []struct{ Title string } }
			f.get(t, "/mismatches", &issues)
			require.Len(t, issues.Items, tc.mismatches)
			stored, err := f.db.RefreshConfirmations(ctx)
			require.NoError(t, err)
			require.Equal(t, original, stored)
			due, err := f.db.PendingConfirmations(ctx)
			require.NoError(t, err)
			require.Empty(t, due)
			if tc.name == "two zeros" {
				fresh := title
				fresh.Files = []store.ArrFile{{Path: name, Size: 12}}
				src := store.CompareSource{Connection: f.source, Before: []store.ArrTitle{title}, Titles: []store.ArrTitle{fresh}}
				files := []store.LibraryFile{{LibraryID: "library", Path: name, Size: 12}}
				require.NoError(t, f.db.SaveLibraryCompare(ctx, f.server, []store.CompareSource{src}, files, nil, false, f.at.Add(2*time.Hour), "", nil, ""))
				f.get(t, "/titles/movie/42/refresh", &detail)
				require.Equal(t, "Confirmed", detail.Rows[0].State)
				require.Equal(t, "Unknown", detail.Events[0].State)
				stored, err = f.db.RefreshConfirmations(ctx)
				require.NoError(t, err)
				require.Equal(t, original, stored)
			}
			// Editing the libraries must not change the result of a past pass.
			updated := f.server
			updated.Libraries = append(updated.Libraries, store.Library{ID: "extra", Name: "Extra", Paths: []string{"/Extra"}})
			_, err = f.db.UpdateConnection(ctx, updated, nil)
			require.NoError(t, err)
			archived, err := f.db.Connection(ctx, f.server.ID)
			require.NoError(t, err)
			require.NotEqual(t, f.server.Revision, archived.Revision)
			f.get(t, "/activity/"+list.Items[0].ID+"/events", &detail)
			require.NotEmpty(t, detail.Events)
			require.Equal(t, tc.display, detail.Events[0].State)
		})
	}
}

func TestCurrentPlexComparisonDoesNotRewriteSentEvidence(t *testing.T) {
	for _, tc := range []struct {
		name  string
		seen  int64
		retry bool
	}{
		{"sibling returns", 0, false}, {"retry while missing", 0, true}, {"positive pass difference survives", 11, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := setup(t, "radarr")
			ctx := t.Context()
			now := f.db.RequestTime()
			at := time.Date(now.Year(), now.Month(), now.Day(), 2, 0, 0, 0, now.Location())
			title := store.ArrTitle{ID: 1, Key: "/Media/Test", Path: "/Media/Test", Name: "Test", ExternalID: "tmdb:42", Files: []store.ArrFile{
				{Path: "/Media/Test/one.mkv", Size: 12}, {Path: "/Media/Test/two.mkv", Size: 20},
			}}
			event := store.ArrEvent{Type: "downloadFolderImported", Date: at, TitleID: 1, TitleKey: title.Key, HistoryID: 1, Payload: []byte(`{"data":{"importedPath":"/Media/Test/one.mkv"}}`)}
			require.NoError(t, f.db.SaveArrPoll(ctx, f.source, at, []store.ArrEvent{event}, []store.ArrTitle{title}, false))
			pending, err := f.db.PendingRefreshFolder(ctx, title.Path)
			require.NoError(t, err)
			rows, err := f.db.RefreshTargets(ctx, f.server, title.Path, pending)
			require.NoError(t, err)
			require.Len(t, rows, 1)
			rows[0].State, rows[0].FinishedAt = store.ConfirmationMismatch, at.Add(time.Second)
			rows[0].Seen = []store.ArrFile{{Path: title.Files[0].Path, Size: tc.seen}, title.Files[1]}
			require.NoError(t, f.db.RecordRefreshSent(ctx, f.server, rows, at, false))
			require.NoError(t, f.db.CompleteRefresh(ctx, pending, []store.Connection{f.server}))
			original, err := f.db.RefreshConfirmations(ctx)
			require.NoError(t, err)
			service := dispatch.New(f.db, time.Hour, zerolog.Nop(), nil, dispatch.WithClock(func() time.Time { return at }))
			retry := func() error { return service.RefreshNow(ctx, f.server.ID, store.UIRefreshTitleID(rows[0])) }
			historical := "Unknown"
			if tc.seen > 0 {
				historical = "Mismatch"
			}
			check := func(state string) {
				t.Helper()
				var list activity
				f.get(t, "/ui/activity", &list)
				require.Len(t, list.Items, 1)
				require.Equal(t, state, list.Items[0].State)
				var issues struct{ Items []struct{ Detail string } }
				f.get(t, "/mismatches", &issues)
				require.Equal(t, state == "Mismatch", len(issues.Items) == 1)
				var detail struct{ Rows, Events []struct{ State, ID string } }
				f.get(t, "/titles/movie/42/refresh", &detail)
				require.Len(t, detail.Rows, 1)
				require.Equal(t, state, detail.Rows[0].State)
				require.Equal(t, historical, detail.Events[0].State)
				f.get(t, "/activity/"+list.Items[0].ID+"/events", &detail)
				require.Equal(t, historical, detail.Events[0].State)
				got, err := f.db.RefreshConfirmations(ctx)
				require.NoError(t, err)
				require.Equal(t, original, got)
				if state != "Mismatch" {
					require.ErrorIs(t, retry(), store.ErrNotMismatch)
				}
			}
			check(historical)
			source := store.CompareSource{Connection: f.source, Before: []store.ArrTitle{title}, Titles: []store.ArrTitle{title}}
			first := store.LibraryFile{LibraryID: "library", Path: title.Files[0].Path}
			second := store.LibraryFile{LibraryID: "library", Path: title.Files[1].Path, Size: 20}
			miss := store.RefreshConfirmation{Origin: "compare", ServerID: f.server.ID, ServerRevision: f.server.Revision, ConnectionID: f.source.ID, TitleID: title.ID, Title: title, Folder: title.Path, Expected: title.Files[1:], Difference: store.ProvenMissing, State: store.ConfirmationMismatch}
			save := func(when time.Time, obs []store.RefreshConfirmation, files ...store.LibraryFile) {
				t.Helper()
				source.Results, err = f.db.DispatchedResults(ctx, f.server.ID, f.source.ID)
				require.NoError(t, err)
				require.NoError(t, f.db.SaveLibraryCompare(ctx, f.server, []store.CompareSource{source}, files, obs, false, when, "", nil, ""))
			}
			save(at.Add(-time.Hour), []store.RefreshConfirmation{miss}, first)
			check(historical)
			save(at.Add(time.Minute), []store.RefreshConfirmation{miss}, first)
			check("Mismatch")
			if tc.retry {
				require.NoError(t, retry())
				held, err := f.db.HeldRefreshes(ctx)
				require.NoError(t, err)
				require.Len(t, held, 1)
				return
			}
			save(at.Add(2*time.Minute), nil, first, second)
			check(historical)
			first.Size = 12
			fresh := title
			fresh.Files = []store.ArrFile{{Path: "/Media/Test//one.mkv", Size: 12}, title.Files[1]}
			source.Titles = []store.ArrTitle{fresh}
			if tc.seen > 0 {
				first.Size = 0
			}
			save(at.Add(3*time.Minute), nil, first, second)
			first.Size = 12
			if tc.seen == 0 {
				check("Confirmed")
				source.Before = source.Titles
				ambiguous := fresh
				ambiguous.Files = append(ambiguous.Files, store.ArrFile{Path: first.Path, Size: 14})
				source.Titles = []store.ArrTitle{ambiguous}
				save(at.Add(4*time.Minute), nil, first, second)
				check("Unknown")
			} else {
				check("Mismatch")

				// Another server already saved the replacement. Its old
				// mismatch stays in history, never on the current retry list.
				fresh.Files = []store.ArrFile{title.Files[0], {Path: title.Files[1].Path, Size: 21}}
				source.Before, source.Titles = source.Titles, []store.ArrTitle{fresh}
				save(at.Add(4*time.Minute), nil, first, second)
				source.Before = source.Titles
				miss.Title, miss.Expected = fresh, fresh.Files[1:]
				save(at.Add(5*time.Minute), []store.RefreshConfirmation{miss}, first)
				check("Waiting")
				// A rejection consumes the pending row without accepting a
				// refresh. Returning to the earlier files cannot reactivate
				// the retired receipt or make its bookmark valid again.
				pending, err = f.db.PendingRefreshFolder(ctx, title.Path)
				require.NoError(t, err)
				require.NotEmpty(t, pending)
				require.NoError(t, f.db.CompleteRefresh(ctx, pending, []store.Connection{f.server}))
				check("Unknown")
				source.Titles = []store.ArrTitle{title}
				save(at.Add(6*time.Minute), nil, first, second)
				check("Unknown")
			}
		})
	}
}
