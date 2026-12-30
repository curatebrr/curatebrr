// SPDX-License-Identifier: GPL-2.0-or-later

package webui_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/store"
)

// missed leaves a title that was refreshed and still differs after its last pass.
func missed(t *testing.T, kind string) *confirmedTitle {
	t.Helper()
	f := delivered(t, kind, func(r *store.RefreshConfirmation, at time.Time) {
		r.State, r.FinishedAt, r.Difference = store.ConfirmationMismatch, at, store.ProvenMissing
	})
	f.shows(t, "Mismatch")
	return f
}

func TestComparisonFindsMissedFile(t *testing.T) {
	for _, kind := range []string{"silo", "plex"} {
		for _, reportOnly := range []bool{false, true} {
			t.Run(kind+map[bool]string{false: " normal", true: " report only"}[reportOnly], func(t *testing.T) {
				f := missed(t, kind)
				f.reportOnly(t, reportOnly)
				f.compare(t, time.Hour, confirmedOne)
				f.shows(t, "Mismatch")
				f.idle(t)
				f.compare(t, 2*time.Hour, confirmedOne, confirmedTwo)
				f.shows(t, "Confirmed")
				f.idle(t)
				f.compare(t, 3*time.Hour, confirmedOne, confirmedTwo)
				f.shows(t, "Confirmed")
				f.idle(t)
				var list activity
				f.get(t, "/ui/activity", &list)
				for _, route := range []string{"/activity/" + list.Items[0].ID + "/events", "/titles/movie/42/refresh"} {
					var log struct {
						Events []struct {
							State      string
							OccurredAt time.Time
						}
					}
					f.get(t, route, &log)
					at := map[string]time.Time{}
					for _, event := range log.Events {
						at[event.State] = event.OccurredAt
					}
					require.True(t, at["Refresh sent"].Equal(f.at), route)
					require.True(t, at["Mismatch"].Equal(f.at.Add(time.Minute)), "%s lost the miss: %v", route, log.Events)
					require.True(t, at["Confirmed"].Equal(f.at.Add(2*time.Hour)), route)
				}
			})
		}
	}
}

func TestFoundMissStaysWaitingForNewImport(t *testing.T) {
	f := missed(t, "silo")
	at := f.at.Add(2 * time.Minute)
	event := store.ArrEvent{Type: "downloadFolderImported", Date: at, TitleID: 1, TitleKey: f.title.Key, HistoryID: 2, Payload: []byte(`{"data":{"importedPath":"/Media/Test/one.mkv"}}`)}
	require.NoError(t, f.db.SaveArrPoll(t.Context(), f.source, at, []store.ArrEvent{event}, []store.ArrTitle{f.title}, false))
	pending, err := f.db.PendingRefreshes(t.Context())
	require.NoError(t, err)
	require.Len(t, pending, 1)
	f.compare(t, time.Hour, confirmedOne, confirmedTwo)
	after, err := f.db.PendingRefreshes(t.Context())
	require.NoError(t, err)
	require.Equal(t, pending, after)
	var list activity
	f.get(t, "/ui/activity", &list)
	require.NotEmpty(t, list.Items)
	require.Equal(t, "Waiting", list.Items[0].State)
	var issues struct{ Items []struct{ Title string } }
	f.get(t, "/mismatches", &issues)
	require.Empty(t, issues.Items)
}

func TestFoundMissThatDisappearsAgain(t *testing.T) {
	for _, kind := range []string{"silo", "plex"} {
		for _, reportOnly := range []bool{false, true} {
			t.Run(kind+map[bool]string{false: " normal", true: " report only"}[reportOnly], func(t *testing.T) {
				f := missed(t, kind)
				f.reportOnly(t, reportOnly)
				f.compare(t, time.Hour, confirmedOne, confirmedTwo)
				f.shows(t, "Confirmed")
				f.compare(t, 2*time.Hour, confirmedOne)
				if !reportOnly {
					f.shows(t, "Waiting")
					return
				}
				f.shows(t, "Mismatch")
				f.idle(t)
				f.compare(t, 3*time.Hour, confirmedOne, confirmedTwo)
				f.shows(t, "Confirmed")
				f.idle(t)
			})
		}
	}
}

func TestFoundMissCannotBeRetried(t *testing.T) {
	f := missed(t, "silo")
	rows, err := f.db.RefreshConfirmations(t.Context())
	require.NoError(t, err)
	id := store.UIRefreshTitleID(rows[0])
	f.compare(t, time.Hour, confirmedOne, confirmedTwo)
	_, err = f.db.ManualRefreshTarget(t.Context(), f.server.ID, id)
	require.ErrorIs(t, err, store.ErrNotMismatch)
	f.idle(t)
}
