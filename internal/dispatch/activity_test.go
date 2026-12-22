// SPDX-License-Identifier: GPL-2.0-or-later

package dispatch_test

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
)

func TestInterruptedRefreshRemainsPending(t *testing.T) {
	fixture := newDispatchFixture(t, nil)
	fixture.importEpisode(t, 1, "/arr/library/TV/Show/Season 01/first.mkv")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	transport := dispatchTransport(func(_ *http.Request) (*http.Response, error) {
		cancel()
		return nil, context.Canceled
	})
	interrupted := newDispatcher(t, fixture.db, 2*time.Minute, zerolog.Nop(), transport)
	require.ErrorIs(t, interrupted.Dispatch(ctx, fixture.now.Add(2*time.Minute)), context.Canceled)
	resumed := newDispatcher(t, fixture.db, 2*time.Minute, zerolog.Nop(), nil)
	require.NoError(t, resumed.Dispatch(t.Context(), fixture.now.Add(2*time.Minute)))
	require.NoError(t, resumed.Dispatch(t.Context(), fixture.now.Add(3*time.Minute)))
	attempted, _ := fixture.calls()
	require.Equal(t, []string{"/server/library/TV/Show/Season 01"}, attempted)
}

func TestActivityDuringRefreshSurvivesOlderCompletion(t *testing.T) {
	fixture := newDispatchFixture(t, nil)
	fixture.importEpisode(t, 1, "/arr/library/TV/Show/Season 01/first.mkv")
	first := true
	transport := dispatchTransport(func(request *http.Request) (*http.Response, error) {
		if first {
			first = false
			fixture.now = fixture.now.Add(2 * time.Minute)
			fixture.importEpisode(t, 2, "/arr/library/TV/Show/Season 01/second.mkv")
		}
		return http.DefaultTransport.RoundTrip(request)
	})
	service := newDispatcher(t, fixture.db, 2*time.Minute, zerolog.Nop(), transport)
	require.NoError(t, service.Dispatch(t.Context(), fixture.now.Add(2*time.Minute)))
	require.NoError(t, service.Dispatch(t.Context(), fixture.now.Add(2*time.Minute-time.Nanosecond)))
	attempted, _ := fixture.calls()
	require.Len(t, attempted, 1)
	require.NoError(t, service.Dispatch(t.Context(), fixture.now.Add(2*time.Minute)))
	attempted, accepted := fixture.calls()
	require.Equal(t, []string{"/server/library/TV/Show/Season 01", "/server/library/TV/Show/Season 01"}, attempted)
	require.Equal(t, attempted, accepted)
}

func TestActivityForAnotherFolderKeepsItsQuietPeriod(t *testing.T) {
	fixture := newDispatchFixture(t, nil)
	fixture.importEpisode(t, 1, "/arr/library/TV/A/first.mkv")
	first := true
	transport := dispatchTransport(func(request *http.Request) (*http.Response, error) {
		if first {
			first = false
			fixture.now = fixture.now.Add(2 * time.Minute)
			fixture.importEpisode(t, 2, "/arr/library/TV/B/first.mkv")
		}
		return http.DefaultTransport.RoundTrip(request)
	})
	service := newDispatcher(t, fixture.db, 2*time.Minute, zerolog.Nop(), transport)
	require.NoError(t, service.Dispatch(t.Context(), fixture.now.Add(2*time.Minute)))
	attempted, _ := fixture.calls()
	require.Equal(t, []string{"/server/library/TV/A"}, attempted, "activity arriving during another folder's HTTP request must receive its own quiet period")
	require.NoError(t, service.Dispatch(t.Context(), fixture.now.Add(2*time.Minute)))
	attempted, _ = fixture.calls()
	require.Equal(t, []string{"/server/library/TV/A", "/server/library/TV/B"}, attempted)
}

func TestSourcesSharingFolderShareTrailingQuietPeriod(t *testing.T) {
	fixture := newDispatchFixture(t, nil)
	fixture.importEpisode(t, 1, "/arr/library/TV/Show/Season 01/first.mkv")
	other, err := fixture.db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Refreshes: true}, Kind: "sonarr", URL: "http://other-sonarr.invalid"}, "other-key")
	require.NoError(t, err)
	fixture.now = fixture.now.Add(time.Minute)
	event := store.ArrEvent{HistoryID: 1, Type: "downloadFolderImported", Date: fixture.now,
		Payload: json.RawMessage(`{"data":{"importedPath":"/arr/library/TV/Show/Season 01/second.mkv"}}`)}
	require.NoError(t, fixture.db.SaveArrPoll(t.Context(), other, fixture.now, []store.ArrEvent{event}, nil, false))
	service := newDispatcher(t, fixture.db, 2*time.Minute, zerolog.Nop(), nil)
	require.NoError(t, service.Dispatch(t.Context(), fixture.now.Add(time.Minute)))
	attempted, _ := fixture.calls()
	require.Empty(t, attempted)
	require.NoError(t, service.Dispatch(t.Context(), fixture.now.Add(2*time.Minute)))
	require.NoError(t, service.Dispatch(t.Context(), fixture.now.Add(3*time.Minute)))
	attempted, _ = fixture.calls()
	require.Equal(t, []string{"/server/library/TV/Show/Season 01"}, attempted, "two sources create one folder refresh")
}

func TestSourceReplacementOrDeletionDoesNotReplayOldIntents(t *testing.T) {
	for _, change := range []string{"replace", "delete"} {
		t.Run(change, func(t *testing.T) {
			fixture := newDispatchFixture(t, nil)
			fixture.importEpisode(t, 1, "/arr/library/TV/Show/Season 01/first.mkv")
			old := fixture.source
			if change == "delete" {
				require.NoError(t, fixture.db.DeleteConnection(t.Context(), old.ID))
			} else {
				updated := old
				updated.URL = "http://replacement-sonarr.invalid"
				key := "replacement-key"
				_, err := fixture.db.UpdateConnection(t.Context(), updated, &key)
				require.NoError(t, err)
			}
			service := newDispatcher(t, fixture.db, 2*time.Minute, zerolog.Nop(), nil)
			require.NoError(t, service.Dispatch(t.Context(), fixture.now.Add(2*time.Minute)))
			attempted, _ := fixture.calls()
			require.Empty(t, attempted)
			events, err := fixture.db.ArrEvents(t.Context(), old.ID)
			require.NoError(t, err)
			require.Len(t, events, 1, "the durable event log survives, without becoming a fresh intent")
			fixture.now = fixture.now.Add(3 * time.Minute)
			if change == "delete" {
				fixture.source, err = fixture.db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Refreshes: true}, Kind: "sonarr", URL: "http://new-sonarr.invalid"}, "new-key")
			} else {
				fixture.source, err = fixture.db.Connection(t.Context(), old.ID)
			}
			require.NoError(t, err)
			fixture.importEpisode(t, 1, "/arr/library/TV/Show/Season 01/new.mkv")
			require.NoError(t, service.Dispatch(t.Context(), fixture.now.Add(2*time.Minute)))
			attempted, _ = fixture.calls()
			require.Equal(t, []string{"/server/library/TV/Show/Season 01"}, attempted)
		})
	}
}
