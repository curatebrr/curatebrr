// SPDX-License-Identifier: GPL-2.0-or-later

package dispatch_test

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"testing/synctest"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/dispatch"
	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
)

// Activity committed after a folder is scheduled and before its scan is sent
// owns a new quiet deadline, whether it lands before the send or during a
// rate-limited wait.
func TestActivityCommittedBeforeSendWaitsForItsOwnDeadline(t *testing.T) {
	changes := map[string]func(*testing.T, *passFixture){
		"newer revision": func(t *testing.T, f *passFixture) {
			require.NoError(t, f.db.SaveArrPoll(t.Context(), f.source, f.now, []store.ArrEvent{{HistoryID: 2, TitleID: 7, TitleKey: f.title().Key,
				Type: "downloadFolderImported", Date: f.now, Payload: json.RawMessage(`{"data":{"importedPath":"/Movies/Test {tmdb-7}/movie.mkv"}}`)}}, []store.ArrTitle{f.title()}, false))
		},
		"new source": func(t *testing.T, f *passFixture) {
			other, err := f.db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Refreshes: true}, Kind: "radarr", URL: "http://radarr-4k.invalid"}, "arr-token")
			require.NoError(t, err)
			require.NoError(t, f.db.SaveArrPoll(t.Context(), other, f.now, []store.ArrEvent{{HistoryID: 1, TitleID: 7, TitleKey: f.title().Key,
				Type: "downloadFolderImported", Date: f.now, Payload: json.RawMessage(`{"data":{"importedPath":"/Movies/Test {tmdb-7}/movie.mkv"}}`)}}, []store.ArrTitle{f.title()}, false))
		},
		"removed": func(t *testing.T, f *passFixture) {
			require.NoError(t, f.db.DeleteConnection(t.Context(), f.source.ID))
		},
	}
	for _, point := range []string{"before send", "rate-limit wait"} {
		for name, change := range changes {
			t.Run(point+"/"+name, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					f := newPassFixture(t)
					f.importTitle(t)
					commit := func() {
						f.now = f.now.Add(time.Minute)
						change(t, f)
					}
					posts := 0
					transport := dispatchTransport(func(_ *http.Request) (*http.Response, error) {
						posts++
						if point == "rate-limit wait" && posts == 1 {
							commit()
							return &http.Response{StatusCode: http.StatusTooManyRequests, Header: http.Header{"Retry-After": {"2"}}, Body: http.NoBody}, nil
						}
						return &http.Response{StatusCode: http.StatusAccepted, Body: http.NoBody}, nil
					})
					var db dispatch.Store = f.db
					if point == "before send" {
						db = &commitBeforeTargetCaptureStore{Store: f.db, change: commit}
					}
					f.service = dispatch.New(db, 2*time.Minute, zerolog.Nop(), transport,
						dispatch.WithAvailability(manualAvailable{}), dispatch.WithClock(func() time.Time { return f.now }))
					f.now = f.now.Add(2 * time.Minute)
					_ = f.service.Dispatch(t.Context(), f.now) // A deferred rate-limited retry reports an error.
					rejected := 0
					if point == "rate-limit wait" {
						rejected = 1
					}
					require.Equal(t, rejected, posts, "the changed folder is not sent on its old deadline")
					deadline := f.now.Add(2 * time.Minute)
					require.NoError(t, f.service.Dispatch(t.Context(), deadline.Add(-time.Nanosecond)))
					require.Equal(t, rejected, posts, "nothing is sent before the committed activity's deadline")
					want := rejected + 1
					if name == "removed" {
						want = rejected
					}
					f.now = deadline
					require.NoError(t, f.service.Dispatch(t.Context(), deadline))
					require.Equal(t, want, posts)
				})
			})
		}
	}
}

type commitBeforeTargetCaptureStore struct {
	*store.Store
	change func()
}

func (s *commitBeforeTargetCaptureStore) RefreshTargets(ctx context.Context, server store.Connection, folder string, observed []store.PendingRefresh) ([]store.RefreshConfirmation, error) {
	if s.change != nil {
		s.change()
		s.change = nil
	}
	return s.Store.RefreshTargets(ctx, server, folder, observed)
}
