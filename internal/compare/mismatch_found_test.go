// SPDX-License-Identifier: GPL-2.0-or-later

package compare

import (
	"net/http"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/store"
)

func TestComparisonClearsEachFoundSeason(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		show := store.ArrTitle{ID: 9, Name: "Show", Path: "/arr/TV/Show", Key: "/arr/TV/Show", Files: []store.ArrFile{
			{Path: "/arr/TV/Show/Season 1/1.mkv", Size: 10}, {Path: "/arr/TV/Show/Season 1/2.mkv", Size: 20}, {Path: "/arr/TV/Show/Season 2/1.mkv", Size: 30}}}
		f := &siloOutage{compareFixture: newCompareFixture(t, nil, []store.ArrTitle{show}, nil, nil)}
		events := make([]store.ArrEvent, 0, len(show.Files))
		for i, file := range show.Files {
			events = append(events, store.ArrEvent{Type: "downloadFolderImported", Date: f.now, TitleID: 9, TitleKey: show.Key, HistoryID: int64(i + 1), Payload: []byte(`{"data":{"importedPath":"` + file.Path + `"}}`)})
		}
		require.NoError(t, f.db.SaveArrPoll(ctx, f.sonarr, f.now, events, []store.ArrTitle{show}, false))
		for _, folder := range []string{"/arr/TV/Show/Season 1", "/arr/TV/Show/Season 2"} {
			pending, err := f.db.PendingRefreshFolder(ctx, folder)
			require.NoError(t, err)
			targets, err := f.db.RefreshTargets(ctx, f.server, folder, pending)
			require.NoError(t, err)
			require.Len(t, targets, 1)
			targets[0].State, targets[0].Difference, targets[0].FinishedAt = store.ConfirmationMismatch, store.ProvenMissing, f.now.UTC()
			require.NoError(t, f.db.RecordRefreshSent(ctx, f.server, targets, f.now, false))
			require.NoError(t, f.db.CompleteRefresh(ctx, pending, []store.Connection{f.server}))
		}
		service := f.service()
		service.transport = f
		check := func(first, second store.ConfirmationState, fails bool) {
			t.Helper()
			f.now = f.now.Add(time.Hour)
			err := service.Server(ctx, f.server.ID)
			require.Equal(t, fails, err != nil, "%v", err)
			rows, err := f.db.RefreshConfirmations(ctx)
			require.NoError(t, err)
			states := map[string]store.ConfirmationState{}
			for _, row := range rows {
				states[row.Folder] = row.State
			}
			require.Equal(t, map[string]store.ConfirmationState{"/arr/TV/Show/Season 1": first, "/arr/TV/Show/Season 2": second}, states)
			pending, err := f.db.PendingRefreshes(ctx)
			require.NoError(t, err)
			require.Empty(t, pending)
			held, err := f.db.HeldRefreshes(ctx)
			require.NoError(t, err)
			require.Empty(t, held)
			require.Zero(t, f.refreshes)
		}
		const missed, found = store.ConfirmationMismatch, store.ConfirmationConfirmed
		one, two, three := store.ArrFile{Path: "/media/TV/Show/Season 1/1.mkv", Size: 10}, store.ArrFile{Path: "/media/TV/Show/Season 1/2.mkv", Size: 20}, store.ArrFile{Path: "/media/TV/Show/Season 2/1.mkv", Size: 30}
		f.files = map[string]store.ArrFile{"one": one, "two": two, "three": three}

		f.cards = map[string][]string{"tv": {"one"}}
		check(missed, missed, false)
		f.cards = map[string][]string{"tv": {"one", "two", "three"}}
		f.down = true
		check(missed, missed, true)
		f.down = false
		readable := f.series
		unread := show
		unread.Files = []store.ArrFile{{Path: "relative.mkv", Size: 10}}
		f.series = []store.ArrTitle{unread}
		check(missed, missed, false)
		f.series = readable
		f.cards = map[string][]string{"tv": {"one", "two"}}
		check(found, missed, false)
		f.cards = map[string][]string{"tv": {"one", "two", "three"}}
		check(found, found, false)
	})
}

func TestComparisonKeepsMissNewerThanItsRead(t *testing.T) {
	for name, passStart := range map[string]time.Duration{"earlier pass": -time.Second, "simultaneous pass": 0, "later pass": time.Second} {
		t.Run(name, func(t *testing.T) { keepsNewerMiss(t, passStart) })
	}
}

func keepsNewerMiss(t *testing.T, passStart time.Duration) {
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		movie := compareMovie(1, "/arr/Movies/One", "one.mkv", 10)
		f := newCompareFixture(t, []store.ArrTitle{movie}, nil, map[string][]string{"movies": {"one"}}, map[string]store.ArrFile{"one": {Path: "/media/Movies/One/one.mkv", Size: 10}})
		event := store.ArrEvent{Type: "downloadFolderImported", Date: f.now, TitleID: 1, TitleKey: movie.Key, HistoryID: 1, Payload: []byte(`{"data":{"importedPath":"/arr/Movies/One/one.mkv"}}`)}
		require.NoError(t, f.db.SaveArrPoll(ctx, f.radarr, f.now, []store.ArrEvent{event}, []store.ArrTitle{movie}, false))
		pending, err := f.db.PendingRefreshFolder(ctx, movie.Path)
		require.NoError(t, err)
		targets, err := f.db.RefreshTargets(ctx, f.server, movie.Path, pending)
		require.NoError(t, err)
		require.NoError(t, f.db.RecordRefreshSent(ctx, f.server, targets, f.now, false))
		require.NoError(t, f.db.CompleteRefresh(ctx, pending, []store.Connection{f.server}))
		passes, err := f.db.PendingConfirmations(ctx)
		require.NoError(t, err)
		require.Len(t, passes, 1)

		read, missed := false, false
		service := f.service()
		service.transport = rateLimitTransport(func(r *http.Request) (*http.Response, error) {
			read = read || r.URL.Path == "/api/v2/catalog/items/one"
			if read && !missed && r.URL.Query().Get("library_id") == "tv" {
				next := passes[0]
				next.State, next.Difference, next.FinishedAt = store.ConfirmationMismatch, store.ProvenMissing, f.now.Add(passStart).UTC()
				saved, err := f.db.AdvanceConfirmation(ctx, passes[0], next)
				require.NoError(t, err)
				require.True(t, saved)
				missed = true
			}
			return f.RoundTrip(r)
		})
		for _, want := range []store.ConfirmationState{store.ConfirmationMismatch, store.ConfirmationConfirmed} {
			f.now = f.now.Add(time.Hour)
			require.NoError(t, service.Server(ctx, f.server.ID))
			require.True(t, missed)
			rows, err := f.db.RefreshConfirmations(ctx)
			require.NoError(t, err)
			require.Len(t, rows, 1)
			require.Equal(t, want, rows[0].State)
		}
	})
}
