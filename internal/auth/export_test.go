// SPDX-License-Identifier: GPL-2.0-or-later

package auth

import "time"

// WithClock replaces the service's clock in tests.
func WithClock(now func() time.Time) Option {
	return func(s *service) { s.now = now }
}

// WithQuickCleanup makes background cleanup retries immediate.
func WithQuickCleanup() Option {
	return func(s *service) { s.cleanupBackoff = []time.Duration{0, 0, 0} }
}
