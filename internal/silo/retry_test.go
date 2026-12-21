// SPDX-License-Identifier: GPL-2.0-or-later

package silo_test

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"testing"
	"testing/synctest"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/silo"
)

func TestRateLimitRetryIsOptIn(t *testing.T) {
	for _, retry := range []bool{false, true} {
		t.Run(fmt.Sprintf("retry=%t", retry), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var options []silo.Option
				if retry {
					options = append(options, silo.WithRateLimitRetry())
				}
				calls := 0
				client, err := silo.New(connection(), "secret", time.Second, zerolog.Nop(), transportFunc(func(*http.Request) (*http.Response, error) {
					calls++
					if calls == 1 {
						return &http.Response{StatusCode: 429, Header: http.Header{"Retry-After": {"1"}}, Body: http.NoBody}, nil
					}
					return response(200, `{"versions":[]}`), nil
				}), options...)
				require.NoError(t, err)
				start := time.Now()
				_, err = client.Files(t.Context(), "known")
				if retry {
					require.NoError(t, err)
					require.Equal(t, 2, calls)
					require.Equal(t, time.Second, time.Since(start))
				} else {
					var failure *silo.Error
					require.ErrorAs(t, err, &failure)
					require.Equal(t, 429, failure.StatusCode)
					require.Equal(t, 1, calls)
					require.Zero(t, time.Since(start))
				}
			})
		})
	}
}

func TestRateLimitBackoffPreservesRefreshIdentityAndClosesBodies(t *testing.T) {
	for _, header := range []string{"", "invalid", "-1", "0", "Sat, 01 Jan 2000 00:00:00 GMT"} {
		t.Run(header, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var starts []time.Time
				var bodies []*trackedBody
				var logs bytes.Buffer
				client, err := silo.New(connection(), "secret", time.Second, zerolog.New(&logs), transportFunc(func(r *http.Request) (*http.Response, error) {
					require.Equal(t, "Bearer secret", r.Header.Get("Authorization"))
					require.Equal(t, connection().ProfileID, r.Header.Get("X-Profile-Id"))
					require.Equal(t, http.MethodPost, r.Method)
					require.Equal(t, "/api/v2/scan", r.URL.Path)
					body, readErr := io.ReadAll(r.Body)
					require.NoError(t, readErr)
					require.JSONEq(t, `{"path":"/server/library/Movies/One"}`, string(body))
					for _, previous := range bodies {
						require.True(t, previous.closed, "close the rejected body before retrying")
					}
					starts = append(starts, time.Now())
					if len(starts) <= 3 {
						body := &trackedBody{}
						bodies = append(bodies, body)
						return &http.Response{StatusCode: 429, Header: http.Header{"Retry-After": {header}}, Body: body}, nil
					}
					return response(202, ""), nil
				}), silo.WithRateLimitRetry())
				require.NoError(t, err)
				require.NoError(t, client.Refresh(t.Context(), "/server/library/Movies/One"))
				require.Len(t, starts, 4)
				require.Equal(t, time.Second, starts[1].Sub(starts[0]))
				require.Equal(t, 2*time.Second, starts[2].Sub(starts[1]))
				require.Equal(t, 4*time.Second, starts[3].Sub(starts[2]))
				require.NotContains(t, logs.String(), "secret")
			})
		})
	}
}

type trackedBody struct{ closed bool }

func (*trackedBody) Read([]byte) (int, error) { return 0, io.EOF }
func (b *trackedBody) Close() error           { b.closed = true; return nil }

func TestRetryAfterCanExceedRequestTimeoutAndStillCancel(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		calls := 0
		client, err := silo.New(connection(), "secret", time.Second, zerolog.Nop(), transportFunc(func(*http.Request) (*http.Response, error) {
			calls++
			if calls == 1 {
				return &http.Response{StatusCode: 429, Header: http.Header{"Retry-After": {"20"}}, Body: http.NoBody}, nil
			}
			return response(200, `{"versions":[]}`), nil
		}), silo.WithRateLimitRetry())
		require.NoError(t, err)
		start := time.Now()
		_, err = client.Files(t.Context(), "known")
		require.NoError(t, err)
		require.Equal(t, 20*time.Second, time.Since(start))
		require.Equal(t, 2, calls)

		calls = 0
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		defer cancel()
		start = time.Now()
		_, err = client.Files(ctx, "known")
		require.ErrorIs(t, err, context.DeadlineExceeded)
		var failure *silo.Error
		require.ErrorAs(t, err, &failure)
		require.Equal(t, 429, failure.StatusCode)
		require.Equal(t, 3*time.Second, time.Since(start))
		require.Equal(t, 1, calls)
	})
}

func TestRateLimitWaitsAreCappedAtOneMinute(t *testing.T) {
	for _, tc := range []struct {
		name, header string
		waits        []time.Duration
	}{
		{"backoff", "", []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, 16 * time.Second, 32 * time.Second, time.Minute, time.Minute, time.Minute}},
		{"seconds", "7200", []time.Duration{time.Minute}},
		{"large seconds", "9223372036854775807", []time.Duration{time.Minute}},
		{"http-date", "http-date", []time.Duration{time.Minute}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				header := tc.header
				if header == "http-date" {
					header = time.Now().Add(2 * time.Hour).UTC().Format(http.TimeFormat)
				}
				var starts []time.Time
				client, err := silo.New(connection(), "secret", time.Second, zerolog.Nop(), transportFunc(func(*http.Request) (*http.Response, error) {
					starts = append(starts, time.Now())
					if len(starts) <= len(tc.waits) {
						return &http.Response{StatusCode: 429, Header: http.Header{"Retry-After": {header}}, Body: http.NoBody}, nil
					}
					return response(200, `{"versions":[]}`), nil
				}), silo.WithRateLimitRetry())
				require.NoError(t, err)
				_, err = client.Files(t.Context(), "known")
				require.NoError(t, err)
				require.Len(t, starts, len(tc.waits)+1)
				for i, wait := range tc.waits {
					require.Equal(t, wait, starts[i+1].Sub(starts[i]), "wait %d", i+1)
				}
			})
		})
	}
}
