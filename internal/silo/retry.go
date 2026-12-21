// SPDX-License-Identifier: GPL-2.0-or-later

package silo

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

const maxRetryDelay = time.Minute

type retryObserverKey struct{}

// WithRetryObserver reports actual retries within one caller's operation,
// including reads through wrappers and nested series or title-ID requests.
func WithRetryObserver(ctx context.Context, observer func()) context.Context {
	return context.WithValue(ctx, retryObserverKey{}, observer)
}

// A 429 rejects the request before work is accepted. Retry that request only;
// transport failures, other HTTP errors and completed scans keep their policy.
// Each attempt has the existing request timeout. Waiting does not consume it.
func (c *Client) requestQuery(ctx context.Context, method, endpoint string, query url.Values, body []byte, target any) error {
	backoff := time.Second
	retrying := false
	for {
		if err := c.policy.wait(ctx); err != nil {
			return err
		}
		if retrying && c.policy.beforeRetry != nil {
			if err := c.policy.beforeRetry(ctx); err != nil {
				return err
			}
		}
		if retrying {
			if observer, _ := ctx.Value(retryObserverKey{}).(func()); observer != nil {
				observer()
			}
		}
		err := c.requestOnce(ctx, method, endpoint, query, body, target)
		var limited *Error
		if !c.policy.retryRateLimits || !errors.As(err, &limited) || limited.StatusCode != http.StatusTooManyRequests {
			return err
		}
		timer := time.NewTimer(retryDelay(limited.retryAfter, backoff))
		select {
		case <-ctx.Done():
			timer.Stop()
			return errors.Join(err, ctx.Err())
		case <-timer.C:
		}
		retrying = true
		if backoff < maxRetryDelay {
			backoff = min(backoff*2, maxRetryDelay)
		}
	}
}

func retryDelay(value string, fallback time.Duration) time.Duration {
	if seconds, err := strconv.ParseInt(value, 10, 64); err == nil && seconds > 0 {
		return time.Duration(min(seconds, int64(maxRetryDelay/time.Second))) * time.Second
	}
	if date, err := http.ParseTime(value); err == nil {
		if delay := time.Until(date); delay > 0 {
			return min(delay, maxRetryDelay)
		}
	}
	return fallback
}
