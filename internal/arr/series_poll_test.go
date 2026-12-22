// SPDX-License-Identifier: GPL-2.0-or-later

package arr_test

import (
	"context"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/arr"
	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/requests"
	"github.com/curatebrr/curatebrr/internal/store"
	"github.com/curatebrr/curatebrr/internal/store/storetest"
)

func TestMissingSeriesDoesNotFailSonarrHistoryPoll(t *testing.T) {
	ctx := t.Context()
	db, err := storetest.Open(ctx, filepath.Join(t.TempDir(), "poll.db"))
	require.NoError(t, err)
	defer func() { require.NoError(t, db.Close()) }()
	_, err = db.CreateOwner(ctx, "owner", "owner", "fixture")
	require.NoError(t, err)
	c, err := db.CreateConnection(ctx, store.Connection{
		Kind: "sonarr", Name: "TV", URL: "http://sonarr.test", Uses: &groups.Uses{Requests: true},
	}, "fixture")
	require.NoError(t, err)
	require.NoError(t, db.SaveArrPoll(ctx, c, time.Now().UTC(), nil, nil, true))
	record, err := db.BeginSeriesRequest(ctx, store.SeriesRequest{
		OwnerID: "owner", ConnectionID: c.ID, ArrGeneration: c.ArrGeneration, TVDBID: 9,
	})
	require.NoError(t, err)
	record.Series = []byte(`{"id":42,"tvdbId":9}`)
	record.Seasons = []int{1}
	record.Accepted = true
	record.State = "accepted"
	_, err = db.SaveSeriesRequest(ctx, record)
	require.NoError(t, err)

	const history = "/api/v3/history/since"
	const series = "/api/v3/series/42"
	var reads []string
	var requestChanges <-chan struct{}
	var historyStatus, runs int
	remote := reviewTransport(func(r *http.Request) (*http.Response, error) {
		require.Equal(t, http.MethodGet, r.Method)
		reads = append(reads, r.URL.Path)
		status := historyStatus
		if r.URL.Path == series {
			requestChanges = db.UIChanges()
			status = http.StatusNotFound
		}
		return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader("[]"))}, nil
	})
	service := requests.New(db, zerolog.Nop(), remote)
	poller := arr.New(db, zerolog.Nop(), remote, arr.WithSeriesReconciler(func(ctx context.Context, id string) error {
		runs++
		return service.Reconcile(ctx, id)
	}))

	for _, status := range []int{http.StatusOK, http.StatusServiceUnavailable, http.StatusOK} {
		reads, runs, historyStatus = nil, 0, status
		pollErr := poller.Poll(ctx, c.ID)
		saved, err := db.SeriesRequest(ctx, record.ID, record.OwnerID)
		require.NoError(t, err)
		require.Contains(t, saved.Problem, "404")
		connection, err := db.Connection(ctx, c.ID)
		require.NoError(t, err)
		require.NotNil(t, connection.Health)
		if status == http.StatusServiceUnavailable {
			require.Equal(t, []string{history}, reads)
			require.Zero(t, runs)
			require.ErrorIs(t, pollErr, arr.ErrUnreachable)
			require.True(t, connection.Health.Unhealthy)
			require.Contains(t, connection.Health.LastError, "503")
		} else {
			require.Equal(t, []string{history, series}, reads)
			select {
			case <-requestChanges:
			default:
				t.Fatal("no UI notification after the missing series was saved")
			}
			require.Equal(t, 1, runs)
			require.NoError(t, pollErr)
			require.False(t, connection.Health.Unhealthy)
			require.Empty(t, connection.Health.LastError)
		}
	}
}

func TestSonarrUsesCurrentRequestSelectionAfterHistory(t *testing.T) {
	ctx := t.Context()
	db, err := storetest.Open(ctx, filepath.Join(t.TempDir(), "uses.db"))
	require.NoError(t, err)
	defer func() { require.NoError(t, db.Close()) }()
	storetest.RefreshTarget(t, db)
	c, err := db.CreateConnection(ctx, store.Connection{
		Kind: "sonarr", Name: "TV", URL: "http://sonarr.test", Uses: &groups.Uses{Refreshes: true, Requests: true},
	}, "fixture")
	require.NoError(t, err)
	require.NoError(t, db.SaveArrPoll(ctx, c, time.Now().UTC(), nil, nil, true))

	for _, enabled := range []bool{false, true} {
		remote := reviewTransport(func(r *http.Request) (*http.Response, error) {
			require.Equal(t, "/api/v3/history/since", r.URL.Path)
			snap, err := db.GroupSettings(ctx)
			require.NoError(t, err)
			snap.Settings.Connections[c.ID] = groups.Uses{Refreshes: true, Requests: enabled}
			require.NoError(t, db.SaveGroupSettings(ctx, snap, snap.Settings))
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("[]"))}, nil
		})
		var reconciled []string
		poller := arr.New(db, zerolog.Nop(), remote, arr.WithSeriesReconciler(func(_ context.Context, id string) error {
			reconciled = append(reconciled, id)
			return nil
		}))
		require.NoError(t, poller.Poll(ctx, c.ID))
		if enabled {
			require.Equal(t, []string{c.ID}, reconciled)
		} else {
			require.Empty(t, reconciled)
		}
	}
}
