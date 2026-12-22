// SPDX-License-Identifier: GPL-2.0-or-later

package webui_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/store"
)

func TestHistoricalPlexReceipts(t *testing.T) {
	for _, tc := range []struct {
		name             string
		state            store.ConfirmationState
		size, seen       int64
		missing, partial bool
		display          string
		mismatches       int
	}{
		{name: "two zeros", state: store.ConfirmationConfirmed, display: "Unknown"},
		{name: "one zero", state: store.ConfirmationMismatch, size: 12, display: "Unknown"},
		{name: "legacy comparison omitted matching sibling", state: store.ConfirmationMismatch, size: 12, partial: true, display: "Unknown"},
		{name: "path missing", state: store.ConfirmationMismatch, missing: true, display: "Mismatch", mismatches: 1},
		{name: "positive difference", state: store.ConfirmationMismatch, size: 12, seen: 14, display: "Mismatch", mismatches: 1},
		{name: "positive match", state: store.ConfirmationConfirmed, size: 12, seen: 12, display: "Confirmed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			f := setup(t, "radarr")
			const name = "/Media/Test/file.mkv"
			title := store.ArrTitle{ID: 1, Key: "/Media/Test", Path: "/Media/Test", Name: "Test", ExternalID: "tmdb:42", Files: []store.ArrFile{{Path: name, Size: tc.size}}}
			if tc.partial {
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
		})
	}
}
