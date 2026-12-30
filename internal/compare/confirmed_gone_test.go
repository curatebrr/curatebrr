// SPDX-License-Identifier: GPL-2.0-or-later

package compare

import (
	"net/http"
	"path"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/store"
)

// current returns each folder's shown state, with Unknown for replaced evidence.
func (f *compareFixture) current() map[string]store.ConfirmationState {
	f.t.Helper()
	rt, err := f.db.Runtime(f.t.Context())
	require.NoError(f.t, err)
	rows, err := f.db.CurrentRefreshes(f.t.Context(), rt, store.QueueScope{}, false)
	require.NoError(f.t, err)
	states := map[string]store.ConfirmationState{}
	for _, row := range rows {
		states[path.Base(row.Folder)] = row.State
		if row.Superseded {
			states[path.Base(row.Folder)] = "unknown"
		}
	}
	return states
}

func TestComparisonRetiresOnlySeasonsGoneFromBothSides(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		const confirmed, unknown = store.ConfirmationConfirmed, store.ConfirmationState("unknown")
		episodes := []store.ArrFile{{Path: "/arr/TV/Show/Season 1/1.mkv", Size: 10}, {Path: "/arr/TV/Show/Season 1/2.mkv", Size: 20}, {Path: "/arr/TV/Show/Season 2/1.mkv", Size: 30}}
		show := store.ArrTitle{ID: 9, Name: "Show", Path: "/arr/TV/Show", Key: "/arr/TV/Show", Files: episodes}
		f := &siloOutage{compareFixture: newCompareFixture(t, nil, []store.ArrTitle{show}, nil, nil)}
		events := make([]store.ArrEvent, 0, len(episodes))
		for i, file := range episodes {
			events = append(events, store.ArrEvent{Type: "downloadFolderImported", Date: f.now, TitleID: 9, TitleKey: show.Key, HistoryID: int64(i + 1), Payload: []byte(`{"data":{"importedPath":"` + file.Path + `"}}`)})
		}
		require.NoError(t, f.db.SaveArrPoll(ctx, f.sonarr, f.now, events, []store.ArrTitle{show}, false))
		for _, folder := range []string{"/arr/TV/Show/Season 1", "/arr/TV/Show/Season 2"} {
			pending, err := f.db.PendingRefreshFolder(ctx, folder)
			require.NoError(t, err)
			targets, err := f.db.RefreshTargets(ctx, f.server, folder, pending)
			require.NoError(t, err)
			require.Len(t, targets, 1)
			for _, file := range targets[0].Expected {
				targets[0].Seen = append(targets[0].Seen, store.ArrFile{Path: f.server.Mapping.Apply(file.Path), Size: file.Size})
			}
			targets[0].MarkConfirmed(f.now.UTC())
			require.NoError(t, f.db.RecordRefreshSent(ctx, f.server, targets, f.now, false))
			require.NoError(t, f.db.CompleteRefresh(ctx, pending, []store.Connection{f.server}))
		}
		service := f.service()
		service.transport = f
		f.files = map[string]store.ArrFile{}
		for id, file := range map[string]store.ArrFile{"one": episodes[0], "two": episodes[1], "three": episodes[2]} {
			f.files[id] = store.ArrFile{Path: f.server.Mapping.Apply(file.Path), Size: file.Size}
		}
		for _, step := range []struct {
			name string
			arr  []store.ArrFile
			silo []string
			down bool
			one  store.ConfirmationState
			two  store.ConfirmationState
		}{
			{name: "all present", arr: episodes, silo: []string{"one", "two", "three"}, one: confirmed, two: confirmed},
			{name: "one episode gone", arr: []store.ArrFile{episodes[0], episodes[2]}, silo: []string{"one", "three"}, one: confirmed, two: confirmed},
			{name: "Silo outage", arr: episodes[:1], silo: []string{"one"}, down: true, one: confirmed, two: confirmed},
			{name: "unreadable series", arr: []store.ArrFile{{Path: "relative.mkv", Size: 1}}, silo: []string{"one"}, one: confirmed, two: confirmed},
			{name: "Silo keeps the season", arr: episodes[:1], silo: []string{"one", "three"}, one: confirmed, two: confirmed},
			{name: "season gone", arr: episodes[:1], silo: []string{"one"}, one: confirmed, two: unknown},
			{name: "Silo listed nothing", one: confirmed, two: unknown},
			{name: "all back", arr: episodes, silo: []string{"one", "two", "three"}, one: confirmed, two: confirmed},
		} {
			f.now = f.now.Add(time.Hour)
			f.series[0].Files, f.cards, f.down = step.arr, map[string][]string{"tv": step.silo}, step.down
			require.Equal(t, step.down, service.Server(ctx, f.server.ID) != nil, step.name)
			require.Equal(t, map[string]store.ConfirmationState{"Season 1": step.one, "Season 2": step.two}, f.current(), step.name)
			require.Zero(t, f.refreshes, step.name)
		}
	})
}

// A pass can confirm a file after the comparison read both sides without it.
func TestComparisonKeepsConfirmationNewerThanItsRead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		movie := compareMovie(1, "/arr/Movies/One", "one.mkv", 10)
		f := newCompareFixture(t, []store.ArrTitle{movie}, nil, map[string][]string{"movies": {"two"}}, map[string]store.ArrFile{"two": {Path: "/media/Movies/Two/two.mkv", Size: 20}})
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
		f.movies = []store.ArrTitle{{ID: 1, Key: movie.Key, Name: movie.Name, Path: movie.Path}, compareMovie(2, "/arr/Movies/Two", "two.mkv", 20)}

		saved := false
		service := f.service()
		service.transport = rateLimitTransport(func(r *http.Request) (*http.Response, error) {
			if !saved && r.URL.Query().Get("library_id") == "tv" {
				next := passes[0]
				next.Seen = []store.ArrFile{{Path: "/media/Movies/One/one.mkv", Size: 10}}
				next.MarkConfirmed(f.now.Add(-time.Second).UTC())
				saved, err = f.db.AdvanceConfirmation(ctx, passes[0], next)
				require.NoError(t, err)
				require.True(t, saved)
			}
			return f.RoundTrip(r)
		})
		for _, want := range []store.ConfirmationState{store.ConfirmationConfirmed, "unknown"} {
			f.now = f.now.Add(time.Hour)
			require.NoError(t, service.Server(ctx, f.server.ID))
			require.True(t, saved)
			require.Equal(t, map[string]store.ConfirmationState{"One": want}, f.current())
		}
	})
}
