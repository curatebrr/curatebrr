// SPDX-License-Identifier: GPL-2.0-or-later

package dispatch_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
)

func TestAcceptanceRetryCannotDiscardConcurrentOrdinaryHold(t *testing.T) {
	f := newAcceptanceFixture(t, "silo", time.Hour)
	remote := &retryRecoveryTransport{}
	wrapped := &retryMergeStore{Store: f.db}
	f.service = newRecoveryService(f, wrapped, remote)
	payload := map[string]any{"data": map[string]string{"importedPath": f.title().Files[0].Path}}
	f.save(t, 1, "downloadFolderImported", f.title(), payload)
	f.dispatch(t)
	first := f.records(t)[0]
	second, err := f.db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Refreshes: true}, Kind: "radarr", URL: "http://second-arr.invalid"}, "second-token")
	require.NoError(t, err)
	f.now = f.now.Add(time.Hour)
	wrapped.beforeRetry = func() {
		f.source = second
		f.save(t, 1, "downloadFolderImported", f.title(), payload)
		f.now = f.now.Add(2 * time.Minute)
		remote.fail = true
		require.Error(t, f.service.Dispatch(t.Context(), f.now))
		remote.fail = false
		require.Equal(t, 1, remote.accepted, "the second source's refresh failed before acceptance")
		pending, err := f.db.PendingRefreshFolder(t.Context(), first.Folder)
		require.NoError(t, err)
		require.Empty(t, pending)
		held, err := f.db.HeldRefresh(t.Context(), first.ServerID, first.Folder)
		require.NoError(t, err)
		require.NotNil(t, held)
		require.False(t, held.Retry)
	}
	wrapped.afterRetry = func() {
		server, err := f.db.Connection(t.Context(), first.ServerID)
		require.NoError(t, err)
		server.URL = "http://edited-media.invalid"
		_, err = f.db.UpdateConnection(t.Context(), server, nil)
		require.NoError(t, err)
	}

	require.NoError(t, f.service.Pass(t.Context(), f.now))

	pending, err := f.db.PendingRefreshFolder(t.Context(), first.Folder)
	require.NoError(t, err)
	held, err := f.db.HeldRefresh(t.Context(), first.ServerID, first.Folder)
	require.NoError(t, err)
	require.True(t, remote.accepted > 1 || len(pending) > 0 || held != nil,
		"the second source's activity was never accepted by Silo and vanished from both durable queues")
}

type retryMergeStore struct {
	*store.Store
	beforeRetry func()
	afterRetry  func()
}

func (s *retryMergeStore) AdvanceConfirmation(ctx context.Context, previous, next store.RefreshConfirmation) (bool, error) {
	retry := previous.State == store.ConfirmationPending && next.State == store.ConfirmationRetry
	if retry {
		s.beforeRetry()
	}
	changed, err := s.Store.AdvanceConfirmation(ctx, previous, next)
	if err == nil && changed && retry {
		s.afterRetry()
	}
	return changed, err
}
