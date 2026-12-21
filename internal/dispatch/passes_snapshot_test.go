// SPDX-License-Identifier: GPL-2.0-or-later

package dispatch_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/store"
)

func TestNewActivityBeforeTargetCaptureGetsItsOwnSendTime(t *testing.T) {
	f := newAcceptanceFixture(t, "silo", time.Hour)
	f.save(t, 1, "downloadFolderImported", f.title(), map[string]any{"data": map[string]string{"importedPath": f.title().Files[0].Path}})
	remote := &retryRecoveryTransport{}
	wrapped := &captureRaceStore{Store: f.db, change: func() {
		title := f.title()
		title.Files[0].Path = title.Path + "/replacement.mkv"
		f.save(t, 2, "downloadFolderImported", title, map[string]any{"data": map[string]string{"importedPath": title.Files[0].Path}})
	}}
	f.service = newRecoveryService(f, wrapped, remote)
	f.now = f.now.Add(2 * time.Minute)
	require.NoError(t, f.service.Dispatch(t.Context(), f.now))
	require.Zero(t, int(remote.posts.Load()), "the old vector cannot dispatch a newly captured target")
	rows, err := f.db.RefreshConfirmations(t.Context())
	require.NoError(t, err)
	require.Empty(t, rows)
	f.now = f.now.Add(2*time.Minute - time.Nanosecond)
	require.NoError(t, f.service.Dispatch(t.Context(), f.now))
	require.Zero(t, int(remote.posts.Load()))
	f.now = f.now.Add(time.Nanosecond)
	require.NoError(t, f.service.Dispatch(t.Context(), f.now))
	require.Equal(t, 1, int(remote.posts.Load()))
	require.Equal(t, f.now, f.records(t)[0].FirstSentAt)
	require.Equal(t, f.title().Path+"/replacement.mkv", f.records(t)[0].Expected[0].Path)
}

type captureRaceStore struct {
	*store.Store
	calls  int
	change func()
}

func (s *captureRaceStore) RefreshTargets(ctx context.Context, server store.Connection, folder string, observed []store.PendingRefresh) ([]store.RefreshConfirmation, error) {
	s.calls++
	if s.calls == 2 {
		s.change()
	}
	return s.Store.RefreshTargets(ctx, server, folder, observed)
}
