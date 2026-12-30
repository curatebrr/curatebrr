// SPDX-License-Identifier: GPL-2.0-or-later

package compare

import (
	"errors"
	"net/http"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
)

type siloOutage struct {
	*compareFixture
	down bool
}

func (f *siloOutage) RoundTrip(r *http.Request) (*http.Response, error) {
	if f.down && r.URL.Host == "silo.test" {
		return nil, errors.New("connection refused")
	}
	return f.compareFixture.RoundTrip(r)
}

func TestReportOnlyCatalogReopensAndRestoresConfirmation(t *testing.T) {
	for _, edited := range []bool{false, true} {
		t.Run(map[bool]string{false: "same libraries", true: "edited libraries"}[edited], func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx := t.Context()
				movie := compareMovie(1, "/arr/Movies/One", "one.mkv", 10)
				f := &siloOutage{compareFixture: newCompareFixture(t, []store.ArrTitle{movie}, nil, map[string][]string{"movies": {"other"}}, map[string]store.ArrFile{"other": otherFile})}
				f.movies = append(f.movies, otherMovie)
				event := store.ArrEvent{Type: "downloadFolderImported", Date: f.now, TitleID: 1, TitleKey: movie.Key, HistoryID: 1, Payload: []byte(`{"data":{"importedPath":"/arr/Movies/One/one.mkv"}}`)}
				require.NoError(t, f.db.SaveArrPoll(ctx, f.radarr, f.now, []store.ArrEvent{event}, []store.ArrTitle{movie, otherMovie}, false))
				pending, err := f.db.PendingRefreshFolder(ctx, movie.Path)
				require.NoError(t, err)
				targets, err := f.db.RefreshTargets(ctx, f.server, movie.Path, pending)
				require.NoError(t, err)
				require.Len(t, targets, 1)
				targets[0].Seen = []store.ArrFile{{Path: "/media/Movies/One/one.mkv", Size: 10}}
				targets[0].MarkConfirmed(f.now.UTC())
				require.NoError(t, f.db.RecordRefreshSent(ctx, f.server, targets, f.now, false))
				require.NoError(t, f.db.CompleteRefresh(ctx, pending, []store.Connection{f.server}))
				settings, err := f.db.GroupSettings(ctx)
				require.NoError(t, err)
				settings.Settings.Groups[groups.Refreshes].Options[groups.ReportOnly] = true
				require.NoError(t, f.db.SaveGroupSettings(ctx, settings, settings.Settings))
				if edited {
					f.server.SelectedLibraries = []string{"movies", "tv"}
					f.server, err = f.db.UpdateConnection(ctx, f.server, nil)
					require.NoError(t, err)
				}
				service := f.service()
				service.transport = f
				check := func(state store.ConfirmationState, fails bool) {
					t.Helper()
					f.now = f.now.Add(time.Hour)
					err := service.Server(ctx, f.server.ID)
					require.Equal(t, fails, err != nil, "%v", err)
					rt, err := f.db.Runtime(ctx)
					require.NoError(t, err)
					rows, err := f.db.CurrentRefreshes(ctx, rt, store.QueueScope{}, false)
					require.NoError(t, err)
					require.Len(t, rows, 1)
					require.Equal(t, state, rows[0].State)
					require.False(t, rows[0].Superseded)
					work, err := f.db.PendingRefreshes(ctx)
					require.NoError(t, err)
					require.Empty(t, work)
					held, err := f.db.HeldRefreshes(ctx)
					require.NoError(t, err)
					require.Empty(t, held)
				}
				f.files["one"] = store.ArrFile{Path: "/media/Movies/One/one.mkv", Size: 10}
				if !edited {
					f.down = true
					check(store.ConfirmationConfirmed, true)
					f.down = false
				}
				check(store.ConfirmationMismatch, false)
				f.down = true
				check(store.ConfirmationMismatch, true)
				f.down = false
				f.cards["movies"] = []string{"other", "one"}
				check(store.ConfirmationConfirmed, false)
				f.cards["movies"] = []string{"other"}
				check(store.ConfirmationMismatch, false)
			})
		})
	}
}
