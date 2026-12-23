// SPDX-License-Identifier: GPL-2.0-or-later

package auth

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
)

func TestShutdownCancelsCleanup(t *testing.T) {
	for _, phase := range []string{"backoff", "in flight"} {
		t.Run(phase, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s := &service{cleanupBackoff: []time.Duration{time.Hour}}
				s.cleanupCtx, s.cancelCleanup = context.WithCancel(t.Context())
				calls := 0
				s.cleanups.Go(func() {
					s.cleanup("silo", "withdraw", "fixture", func(ctx context.Context) error {
						calls++
						if phase == "in flight" {
							<-ctx.Done()
							return ctx.Err()
						}
						return errors.New("unavailable")
					})
				})
				synctest.Wait()
				start := time.Now()
				s.CancelCleanup()
				s.WaitForCleanup()
				require.Equal(t, 1, calls)
				require.Zero(t, time.Since(start))
			})
		})
	}
}
