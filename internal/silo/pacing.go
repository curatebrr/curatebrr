// SPDX-License-Identifier: GPL-2.0-or-later

package silo

import (
	"context"
	"sync"
	"time"
)

type Option func(*Client)

// CompareReadInterval keeps reads under Silo's default 20/s and 1200/min limits.
const CompareReadInterval = 60 * time.Millisecond

// WithRateLimitRetry retries rejected 429 requests until success or cancellation.
func WithRateLimitRetry() Option {
	return func(c *Client) { c.policy.retryRateLimits = true }
}

// WithRequestInterval paces every request, including pages, details and retries,
// outside the per-attempt timeout. Zero leaves requests unpaced.
func WithRequestInterval(interval time.Duration) Option {
	return func(c *Client) { c.policy.interval = interval }
}

// WithRetryGuard rechecks the caller's eligibility immediately before a retry.
// Dispatch uses this to preserve quiet periods and storage availability.
func WithRetryGuard(guard func(context.Context) error) Option {
	return func(c *Client) { c.policy.beforeRetry = guard }
}

type requestPolicy struct {
	retryRateLimits bool
	interval        time.Duration
	last            time.Time
	mu              sync.Mutex
	beforeRetry     func(context.Context) error
}

func (p *requestPolicy) wait(ctx context.Context) error {
	if p.interval <= 0 {
		return ctx.Err()
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if delay := p.interval - time.Since(p.last); delay > 0 {
		timer := time.NewTimer(delay)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
		}
	}
	p.last = time.Now()
	return ctx.Err()
}
