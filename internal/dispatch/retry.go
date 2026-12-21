// SPDX-License-Identifier: GPL-2.0-or-later

package dispatch

import (
	"context"
	"errors"
	"time"

	"github.com/curatebrr/curatebrr/internal/connections"
	"github.com/curatebrr/curatebrr/internal/silo"
	"github.com/curatebrr/curatebrr/internal/store"
)

var errRetryUnavailable = errors.New("retry delivery unavailable")

type retryStorageError struct{ error }
type retryLock struct {
	gate  chan struct{}
	users int
}

func (s *delivery) retryFallback(ctx context.Context, c store.Connection, credential string, h store.HeldRefresh, scheduledAt time.Time, pathErr error) (map[string]store.RetryDelivery, error) {
	rows, err := s.db.RetryConfirmations(ctx, c, h.Folder)
	if err != nil {
		return nil, &retryStorageError{err}
	}
	seen := map[string]bool{h.Folder: true}
	deliveries := make(map[string]store.RetryDelivery)
	err = pathErr
	for _, row := range rows {
		if row.RetryFolder == "" || seen[row.RetryFolder] {
			continue
		}
		seen[row.RetryFolder] = true
		mapped, eligible := connections.EligiblePath(c, row.RetryFolder)
		if !eligible {
			continue
		}
		var sentAt time.Time
		sentAt, err = s.retryRefresh(ctx, c, credential, row.RetryFolder, mapped, h.ActivityAt, scheduledAt)
		if s.blocked.Load() {
			return deliveries, errRetryUnavailable
		}
		if err != nil && !errors.Is(err, silo.ErrPathNotFound) {
			return deliveries, err
		}
		deliveries[row.RetryFolder] = store.RetryDelivery{SentAt: sentAt, Gone: errors.Is(err, silo.ErrPathNotFound)}
	}
	return deliveries, err
}

// retryRefresh shares an accepted delivery between a rename's new-folder retry
// and its old-folder fallback, even if one completed before the other began.
// The receipt is scoped to this endpoint revision and must postdate reservation.
// No successful receipt means the existing held delivery still owns recovery.
// Use the scheduling pass/dispatch time so API and storage latency cannot defer
// retry judgment past the next hourly pass. Recovery uses its own dispatch time.
// A 429 wait uses the successful retry attempt's time instead; no rejected
// request can consume the confirmation grace of its eventual delivery.
func (s *delivery) retryRefresh(ctx context.Context, c store.Connection, credential, folder, mapped string, since, scheduledAt time.Time) (time.Time, error) {
	key := c.ID + ":" + mapped
	unlock, err := s.lockDelivery(ctx, key)
	if err != nil {
		return time.Time{}, err
	}
	defer unlock()
	receipt, err := s.db.RetryReceipt(ctx, c, mapped)
	if err != nil {
		return time.Time{}, &retryStorageError{err}
	}
	if !receipt.IsZero() && !receipt.Before(since) {
		return receipt, nil
	}
	// A fallback is still this folder's refresh. Fresh activity owns its
	// quiet deadline even when the retry originated in a different folder.
	pending, err := s.db.PendingRefreshFolder(ctx, folder)
	if err != nil {
		return time.Time{}, &retryStorageError{err}
	}
	if len(pending) > 0 {
		return time.Time{}, errRetryUnavailable
	}
	available, err := s.gate.Available(ctx, c)
	if err != nil {
		return time.Time{}, &retryStorageError{err}
	}
	if !available {
		return time.Time{}, errRetryUnavailable
	}
	retriedAt, err := s.refresh(ctx, c, credential, mapped, s.refreshRetryGuard(c, folder, nil))
	if !retriedAt.IsZero() {
		scheduledAt = retriedAt
	}
	if err != nil {
		return scheduledAt, err
	}
	if err := s.db.SaveRetryReceipt(ctx, c, mapped, scheduledAt); err != nil {
		return scheduledAt, &retryStorageError{err}
	}
	return scheduledAt, nil
}

func (s *Service) lockDelivery(ctx context.Context, key string) (func(), error) {
	s.mu.Lock()
	lock := s.retryLocks[key]
	if lock == nil {
		lock = &retryLock{gate: make(chan struct{}, 1)}
		s.retryLocks[key] = lock
	}
	lock.users++
	s.mu.Unlock()
	release := func() {
		s.mu.Lock()
		lock.users--
		if lock.users == 0 {
			delete(s.retryLocks, key)
		}
		s.mu.Unlock()
	}
	select {
	case lock.gate <- struct{}{}:
		return func() { <-lock.gate; release() }, nil
	case <-ctx.Done():
		release()
		return nil, ctx.Err()
	}
}
