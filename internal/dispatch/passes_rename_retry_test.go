// SPDX-License-Identifier: GPL-2.0-or-later

package dispatch_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/silo"
	"github.com/curatebrr/curatebrr/internal/store"
	"github.com/curatebrr/curatebrr/internal/store/storetest"
)

const (
	renameOldFolder = "/arr/Movies/Old {tmdb-7}"
	renameNewFolder = "/arr/Movies/New {tmdb-7}"
	renameNewMapped = "/media/Movies/New {tmdb-7}"
)

func TestAcceptanceRenameRetry400RefreshesNewFolderWhenAlreadyPresent(t *testing.T) {
	f, remote := newRenameRetryFixture(t, true)
	f.now = f.now.Add(time.Hour)
	require.NoError(t, f.service.Pass(t.Context(), f.now))
	require.Equal(t, 2, remote.count("/media/Movies/Old {tmdb-7}"))
	require.Equal(t, 2, remote.count(renameNewMapped), "the old-folder 400 requires one new-folder retry even when its file is already present")
	for _, row := range f.records(t) {
		want := store.ConfirmationConfirmed
		if row.Folder == renameOldFolder {
			want = store.ConfirmationRetry
		}
		require.Equal(t, want, row.State)
	}
}

func TestAcceptanceMixedHoldRenameFallback(t *testing.T) {
	for _, entry := range []string{"refreshHeld", "refreshServer"} {
		t.Run(entry, func(t *testing.T) {
			f, remote, retry := mixedRenameHold(t, entry, true)
			remote.clearOldAfterFallback = true
			dispatchErr := f.service.Dispatch(t.Context(), f.now)
			require.Equal(t, 2, remote.count(renameNewMapped), "ordinary delivery covering a retry must refresh the new folder after the old-folder 400")
			require.NoError(t, dispatchErr)
			server, err := f.db.Connection(t.Context(), retry.ServerID)
			require.NoError(t, err)
			receipt, err := f.db.RetryReceipt(t.Context(), server, renameNewMapped)
			require.NoError(t, err)
			require.Equal(t, f.now, receipt)
			for _, row := range f.records(t) {
				if row.Folder == renameOldFolder && row.ConnectionID == retry.ConnectionID {
					require.Equal(t, receipt, row.RetryAt)
				}
			}
			held, err := f.db.HeldRefresh(t.Context(), retry.ServerID, renameOldFolder)
			require.NoError(t, err)
			require.Nil(t, held)
			f.now = f.now.Add(time.Hour)
			require.NoError(t, f.service.Pass(t.Context(), f.now))
			for _, row := range f.records(t) {
				if row.Folder == renameOldFolder && row.ConnectionID == retry.ConnectionID {
					require.Equal(t, store.ConfirmationConfirmed, row.State, "the renamed-away path must not become a false mismatch")
				}
			}
			require.Equal(t, 2, remote.count(renameNewMapped), "confirmation must not repeat the accepted fallback")
		})
	}
}

func TestAcceptanceOrdinaryHoldPathNotFoundWithoutRetry(t *testing.T) {
	for _, entry := range []string{"refreshHeld", "refreshServer"} {
		t.Run(entry, func(t *testing.T) {
			f, remote, original := mixedRenameHold(t, entry, false)
			dispatchErr := f.service.Dispatch(t.Context(), f.now)
			require.Error(t, dispatchErr, "ordinary sends still report the old-folder 400")
			var pathErr *silo.Error
			require.ErrorAs(t, dispatchErr, &pathErr)
			require.Equal(t, http.StatusBadRequest, pathErr.StatusCode)
			require.Equal(t, 2, remote.count("/media/Movies/Old {tmdb-7}"))
			require.Equal(t, 1, remote.count(renameNewMapped), "an ordinary hold alone must not trigger a retry fallback")
			held, err := f.db.HeldRefresh(t.Context(), original.ServerID, renameOldFolder)
			require.NoError(t, err)
			require.Nil(t, held)
			pending, err := f.db.PendingRefreshFolder(t.Context(), renameOldFolder)
			require.NoError(t, err)
			require.Empty(t, pending)
		})
	}
}

func TestAcceptanceMixedHoldFallbackReusesReceipt(t *testing.T) {
	for _, entry := range []string{"refreshHeld", "refreshServer"} {
		t.Run(entry, func(t *testing.T) {
			f, remote, retry := mixedRenameHold(t, entry, true)
			server, err := f.db.Connection(t.Context(), retry.ServerID)
			require.NoError(t, err)
			acceptedAt := f.now.Add(-time.Second)
			require.NoError(t, f.db.SaveRetryReceipt(t.Context(), server, renameNewMapped, acceptedAt))
			require.NoError(t, f.service.Dispatch(t.Context(), f.now))
			require.Equal(t, 1, remote.count(renameNewMapped), "an accepted retry receipt prevents a duplicate fallback")
			for _, row := range f.records(t) {
				if row.Folder == renameOldFolder && row.ConnectionID == retry.ConnectionID {
					require.Equal(t, acceptedAt, row.RetryAt)
				} else if row.Folder == renameOldFolder {
					require.Equal(t, f.now, row.FirstSentAt, "the ordinary send keeps its own confirmation grace")
					require.True(t, row.DailyScanAfter.After(f.now), "the ordinary removal keeps its original path-not-found deferral")
				}
			}
		})
	}
}

func TestAcceptanceMixedHoldFallbackWaitsForNewFolder(t *testing.T) {
	for _, entry := range []string{"refreshHeld", "refreshServer"} {
		t.Run(entry, func(t *testing.T) {
			f, remote, retry := mixedRenameHold(t, entry, true)
			title := f.title()
			title.ID = 9
			title.Key, title.Path = renameNewFolder, renameNewFolder
			title.Files[0].Path = renameNewFolder + "/other.mkv"
			f.save(t, 2, "downloadFolderImported", title, map[string]any{"data": map[string]string{"importedPath": title.Files[0].Path}})
			require.NoError(t, f.service.Dispatch(t.Context(), f.now))
			require.Equal(t, 1, remote.count(renameNewMapped), "fresh new-folder activity keeps its quiet period")
			held, err := f.db.HeldRefresh(t.Context(), retry.ServerID, renameOldFolder)
			require.NoError(t, err)
			require.NotNil(t, held, "the unsent fallback must remain owed")
			pending, err := f.db.PendingRefreshFolder(t.Context(), renameOldFolder)
			require.NoError(t, err)
			require.Empty(t, pending, "deferred delivery must use held recovery instead of repeatedly dispatching the same due pending rows")
			for _, row := range f.records(t) {
				if row.Folder == renameOldFolder && row.ConnectionID == retry.ConnectionID {
					require.Zero(t, row.RetryAt, "a deferred fallback must not be recorded as sent")
				}
			}
			f.now = f.now.Add(3 * time.Minute)
			require.NoError(t, f.service.Dispatch(t.Context(), f.now))
			require.NoError(t, f.service.Dispatch(t.Context(), f.now))
			require.Equal(t, 2, remote.count("/media/Movies/Old {tmdb-7}"), "waiting for the new folder must preserve the old receipt")
		})
	}
}

func TestHeldFallbackHealth(t *testing.T) {
	for _, tc := range []struct {
		entry, result string
	}{
		{"refreshHeld", "outage"},
		{"refreshHeld", "recovery"},
		{"refreshServer", "outage"},
		{"refreshServer", "recovery"},
	} {
		t.Run(tc.entry+"/"+tc.result, func(t *testing.T) {
			recovering := tc.result == "recovery"
			f, remote, retry := mixedRenameHold(t, tc.entry, true)
			remote.newFolderDown = true
			for i := range 4 {
				if i == 1 {
					db, err := storetest.Open(t.Context(), f.database, store.WithClock(func() time.Time { return f.now }))
					require.NoError(t, err)
					t.Cleanup(func() { require.NoError(t, db.Close()) })
					f.service = newRecoveryService(f, db, remote)
				}
				if recovering && i == 1 {
					remote.newFolderDown = false
				}
				_ = f.service.Dispatch(t.Context(), f.now)
				health, err := f.db.ServerHealth(t.Context(), retry.ServerID)
				require.NoError(t, err)
				want := min(i+1, 3)
				if recovering && i > 0 {
					want = 0
				}
				require.Equal(t, want, health.Failures)
				require.Equal(t, want == 3, health.Unhealthy)
				f.now = f.now.Add(31 * time.Second)
			}
			require.Equal(t, 2, remote.count("/media/Movies/Old {tmdb-7}"), "the recorded 400 must not be sent again")
			expected := 4
			if recovering {
				expected = 3
			}
			require.Equal(t, expected, remote.count(renameNewMapped))
		})
	}
}

func mixedRenameHold(t *testing.T, entry string, retry bool) (*acceptanceFixture, *renameRetryTransport, store.RefreshConfirmation) {
	t.Helper()
	f, remote := newRenameRetryFixture(t, true)
	var original store.RefreshConfirmation
	for _, row := range f.records(t) {
		if row.Folder == renameOldFolder {
			original = row
		}
	}
	require.NotEmpty(t, original.ServerID)
	f.now = f.now.Add(time.Hour)
	if retry {
		next := original
		next.State = store.ConfirmationRetry
		connection, err := f.db.Connection(t.Context(), original.ServerID)
		require.NoError(t, err)
		previous := original
		previous.CredentialRevision = connection.CredentialRevision
		changed, err := f.db.AdvanceConfirmation(t.Context(), previous, next)
		require.NoError(t, err)
		require.True(t, changed)
	}
	server, err := f.db.Connection(t.Context(), original.ServerID)
	require.NoError(t, err)
	require.NoError(t, f.db.HoldRefresh(t.Context(), server, renameOldFolder, f.now))
	f.source, err = f.db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Refreshes: true}, Kind: "radarr", URL: "http://second-arr.invalid"}, "second-token")
	require.NoError(t, err)
	title := f.title()
	title.ID = 8
	title.Files = nil
	f.save(t, 1, "movieFileDeleted", title, map[string]any{"data": map[string]string{"path": renameOldFolder + "/other.mkv"}})
	if entry == "refreshHeld" {
		pending, err := f.db.PendingRefreshFolder(t.Context(), renameOldFolder)
		require.NoError(t, err)
		require.NoError(t, f.db.HoldPendingRefresh(t.Context(), server, pending))
		require.NoError(t, f.db.CompleteRefresh(t.Context(), pending, nil))
	}
	f.now = f.now.Add(2 * time.Minute)
	held, err := f.db.HeldRefresh(t.Context(), original.ServerID, renameOldFolder)
	require.NoError(t, err)
	require.NotNil(t, held)
	require.False(t, held.Retry, "ordinary work shares the hold with any active retry")
	return f, remote, original
}

func TestAcceptanceRenameRetryFallbackRespectsNewFolderActivity(t *testing.T) {
	f, remote := newRenameRetryFixture(t, true)
	first := f.now
	f.now = first.Add(time.Hour - time.Second)
	title := f.title()
	title.Path, title.Key = renameNewFolder, renameNewFolder
	title.Files[0].Path = renameNewFolder + "/another.mkv"
	f.save(t, 2, "downloadFolderImported", title, map[string]any{"data": map[string]string{"importedPath": title.Files[0].Path}})
	f.now = first.Add(time.Hour)
	require.NoError(t, f.service.Pass(t.Context(), f.now))
	require.Equal(t, 1, remote.count(renameNewMapped), "fallback must respect the new folder's fresh quiet deadline")
	held, err := f.db.HeldRefreshes(t.Context())
	require.NoError(t, err)
	require.Len(t, held, 1, "the old observation retains its retry obligation")
	f.now = first.Add(time.Hour + 2*time.Minute - time.Second - time.Nanosecond)
	require.NoError(t, f.service.Dispatch(t.Context(), f.now))
	require.Equal(t, 1, remote.count(renameNewMapped))
}

func TestAcceptanceRenameRetry400SharesNewDeliveryInEitherOrder(t *testing.T) {
	for _, first := range []string{"new", "old"} {
		t.Run(first+" retry completes first", func(t *testing.T) {
			f, remote := newRenameRetryFixture(t, false)
			receipt := make(chan struct{})
			var once sync.Once
			wrapped := &renameRetryOrderStore{Store: f.db, beforeAdvance: func(ctx context.Context, row store.RefreshConfirmation) error {
				waitFolder := renameOldFolder
				if first == "old" {
					waitFolder = renameNewFolder
				}
				if row.Folder != waitFolder {
					return nil
				}
				select {
				case <-receipt:
					return nil
				case <-ctx.Done():
					return ctx.Err()
				}
			}, afterReceipt: func(folder string) {
				if folder == renameNewMapped {
					once.Do(func() { close(receipt) })
				}
			}}
			f.service = newRecoveryService(f, wrapped, remote)
			f.now = f.now.Add(time.Hour)
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			require.NoError(t, f.service.Pass(ctx, f.now))
			require.Equal(t, 2, remote.count("/media/Movies/Old {tmdb-7}"))
			require.Equal(t, 2, remote.count(renameNewMapped), "the new-folder retry and fallback must share one accepted delivery")
			for _, row := range f.records(t) {
				require.Equal(t, store.ConfirmationRetry, row.State)
			}
		})
	}
}

func TestAcceptanceRenameRetryReceiptSurvivesRestartBeforeLocalCompletion(t *testing.T) {
	f, remote := newRenameRetryFixture(t, false)
	oldReserved, receipt := make(chan struct{}), make(chan struct{})
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	var receiptOnce sync.Once
	wrapped := &renameRetryOrderStore{Store: f.db, beforeAdvance: func(ctx context.Context, row store.RefreshConfirmation) error {
		if row.Folder != renameNewFolder {
			return nil
		}
		select {
		case <-oldReserved:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}, afterAdvance: func(ctx context.Context, row store.RefreshConfirmation) error {
		if row.Folder != renameOldFolder {
			return nil
		}
		close(oldReserved)
		select {
		case <-receipt:
			return ctx.Err()
		case <-ctx.Done():
			return ctx.Err()
		}
	}, afterReceipt: func(folder string) {
		if folder == renameNewMapped {
			receiptOnce.Do(func() { cancel(); close(receipt) })
		}
	}}
	f.service = newRecoveryService(f, wrapped, remote)
	f.now = f.now.Add(time.Hour)
	firstRetry := f.now
	require.Error(t, f.service.Pass(ctx, f.now), "cancellation interrupts local confirmation bookkeeping after the accepted retry receipt")
	require.Equal(t, 2, remote.count(renameNewMapped))
	require.Equal(t, 1, remote.count("/media/Movies/Old {tmdb-7}"))
	held, err := f.db.HeldRefreshes(t.Context())
	require.NoError(t, err)
	require.Len(t, held, 2)
	require.NoError(t, f.db.Close())
	f.db, err = storetest.Open(t.Context(), f.database, store.WithClock(func() time.Time { return f.now }))
	require.NoError(t, err)
	f.service = newRecoveryService(f, f.db, remote)
	f.now = firstRetry.Add(2 * time.Hour)
	require.NoError(t, f.service.Dispatch(t.Context(), f.now))
	require.Equal(t, 2, remote.count("/media/Movies/Old {tmdb-7}"))
	require.Equal(t, 2, remote.count(renameNewMapped), "restart must reuse the durable accepted receipt for both obligations")
	held, err = f.db.HeldRefreshes(t.Context())
	require.NoError(t, err)
	require.Empty(t, held)
	for _, row := range f.records(t) {
		require.Equal(t, firstRetry, row.RetryAt)
	}
}

func newRenameRetryFixture(t *testing.T, present bool) (*acceptanceFixture, *renameRetryTransport) {
	t.Helper()
	f := newAcceptanceFixture(t, "silo", time.Hour)
	remote := &renameRetryTransport{present: present, posts: make(map[string]int)}
	f.service = newRecoveryService(f, f.db, remote)
	title := f.title()
	oldPath := title.Files[0].Path
	title.Path, title.Key = renameNewFolder, renameNewFolder
	title.Files[0].Path = renameNewFolder + "/new.mkv"
	f.save(t, 1, "movieFileRenamed", title, map[string]any{"data": map[string]string{"sourcePath": oldPath, "path": title.Files[0].Path}})
	f.now = f.now.Add(2 * time.Minute)
	require.Error(t, f.service.Dispatch(t.Context(), f.now), "the vanished old folder initially returns 400")
	require.Equal(t, 1, remote.count("/media/Movies/Old {tmdb-7}"))
	require.Equal(t, 1, remote.count(renameNewMapped))
	return f, remote
}

type renameRetryTransport struct {
	mu                    sync.Mutex
	posts                 map[string]int
	present               bool
	clearOldAfterFallback bool
	newFolderDown         bool
}

func (r *renameRetryTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	if request.Method == http.MethodPost {
		var input struct {
			Path string `json:"path"`
		}
		if err := json.NewDecoder(request.Body).Decode(&input); err != nil {
			return nil, err
		}
		r.mu.Lock()
		r.posts[input.Path]++
		r.mu.Unlock()
		if input.Path == "/media/Movies/Old {tmdb-7}" {
			return recoveryResponse(http.StatusBadRequest, `{"detail":"Path does not exist"}`), nil
		}
		if input.Path == renameNewMapped && r.newFolderDown {
			return recoveryResponse(http.StatusServiceUnavailable, ""), nil
		}
		return recoveryResponse(http.StatusAccepted, ""), nil
	}
	var files []map[string]any
	if !r.clearOldAfterFallback || r.count(renameNewMapped) < 2 {
		files = append(files, map[string]any{"file_path": "/media/Movies/Old {tmdb-7}/movie.mkv", "file_size": 123})
	}
	if r.present {
		files = append(files, map[string]any{"file_path": renameNewMapped + "/new.mkv", "file_size": 123})
	}
	body, err := json.Marshal(map[string]any{"versions": files})
	if err != nil {
		return nil, err
	}
	return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(string(body)))}, nil
}

func (r *renameRetryTransport) count(folder string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.posts[folder]
}

type renameRetryOrderStore struct {
	*store.Store
	beforeAdvance func(context.Context, store.RefreshConfirmation) error
	afterAdvance  func(context.Context, store.RefreshConfirmation) error
	afterReceipt  func(string)
}

func (s *renameRetryOrderStore) AdvanceConfirmation(ctx context.Context, previous, next store.RefreshConfirmation) (bool, error) {
	reserving := previous.State == store.ConfirmationPending && next.State == store.ConfirmationRetry
	if reserving && s.beforeAdvance != nil {
		if err := s.beforeAdvance(ctx, next); err != nil {
			return false, err
		}
	}
	changed, err := s.Store.AdvanceConfirmation(ctx, previous, next)
	if err == nil && changed && reserving && s.afterAdvance != nil {
		err = s.afterAdvance(ctx, next)
	}
	return changed, err
}

func (s *renameRetryOrderStore) SaveRetryReceipt(ctx context.Context, server store.Connection, folder string, sentAt time.Time) error {
	if err := s.Store.SaveRetryReceipt(ctx, server, folder, sentAt); err != nil {
		return err
	}
	if s.afterReceipt != nil {
		s.afterReceipt(folder)
	}
	return nil
}
