// SPDX-License-Identifier: GPL-2.0-or-later

package dispatch

import (
	"context"
	"sync"
	"time"
)

const storageRetryDelay = time.Second

// Run resumes durable activity at startup and keeps serving independent folder
// deadlines while earlier HTTP calls wait. Storage errors leave work queued for
// a later attempt. Cancellation joins every started call and is the only exit.
func (s *Service) Run(ctx context.Context) error {
	workCtx, cancel := context.WithCancel(ctx)
	var workers sync.WaitGroup
	defer func() { cancel(); workers.Wait() }()
	completed := make(chan refreshResult)
	timer := time.NewTimer(0)
	timer.Stop()
	defer timer.Stop()
	var retryAt time.Time
	for {
		if ctx.Err() != nil {
			return nil
		}
		now := time.Now()
		deadline := retryAt
		if !now.Before(retryAt) {
			_, next, err := s.schedule(workCtx, now, completed, &workers)
			deadline = next
			if err != nil {
				if ctx.Err() != nil {
					return nil
				}
				s.log.Warn().Err(err).Msg("Refresh queue scheduling failed")
				retryAt = time.Now().Add(storageRetryDelay)
				deadline = retryAt
			} else {
				retryAt = time.Time{}
			}
		}
		var alarm <-chan time.Time
		if !deadline.IsZero() {
			timer.Reset(time.Until(deadline))
			alarm = timer.C
		}
		select {
		case <-ctx.Done():
			return nil
		case <-s.db.RefreshChanges():
			timer.Stop()
		case finished := <-completed:
			timer.Stop()
			s.finish(finished)
			if ctx.Err() != nil {
				return nil
			}
			if finished.storageErr != nil {
				s.log.Warn().Str("folder", finished.folder).Err(finished.storageErr).Msg("Refresh queue completion failed")
				// The same due rows remain queued. Even repeated wake-ups must
				// respect this delay, so persistent errors cannot spin.
				retryAt = time.Now().Add(storageRetryDelay)
			}
			if finished.requestErr != nil {
				// Reachability failures remain held; other failures are consumed.
				s.log.Warn().Str("folder", finished.folder).Err(finished.requestErr).Msg("Targeted refresh attempts failed")
			}
		case <-alarm:
		}
	}
}
