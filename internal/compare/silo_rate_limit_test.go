// SPDX-License-Identifier: GPL-2.0-or-later

package compare

import (
	"net/http"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/store"
)

type rateLimitTransport func(*http.Request) (*http.Response, error)

func (f rateLimitTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestSilo429CompareContinuesAfterRetryAfter(t *testing.T) {
	for _, header := range []string{"seconds", "http-date"} {
		t.Run(header, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := newCompareFixture(t, []store.ArrTitle{compareMovie(1, "/arr/Movies/One", "one.mkv", 123)}, nil,
					map[string][]string{"movies": {"one"}}, map[string]store.ArrFile{"one": {Path: "/media/Movies/One/one.mkv", Size: 123}})
				s := f.service()
				attempts := 0
				var limitedAt time.Time
				s.transport = rateLimitTransport(func(r *http.Request) (*http.Response, error) {
					if r.URL.Path == "/api/v2/catalog/items/one" {
						require.Equal(t, "Bearer silo-key", r.Header.Get("Authorization"))
						require.Equal(t, "admin", r.Header.Get("X-Profile-Id"))
						attempts++
						if attempts == 1 {
							limitedAt = time.Now()
							retryAfter := "2"
							if header == "http-date" {
								retryAfter = limitedAt.Add(3 * time.Second).UTC().Format(http.TimeFormat)
							}
							return &http.Response{StatusCode: 429, Header: http.Header{"Retry-After": {retryAfter}}, Body: http.NoBody}, nil
						}
						require.GreaterOrEqual(t, time.Since(limitedAt), 2*time.Second)
					}
					return f.RoundTrip(r)
				})
				require.NoError(t, s.Tick(t.Context()))
				require.Equal(t, 2, attempts)
				files, err := f.db.LibraryFiles(t.Context(), f.server.ID)
				require.NoError(t, err)
				require.Len(t, files, 1)
				require.Zero(t, f.refreshes)
				require.Contains(t, f.summaries[0], "Agreeing: 1")
			})
		})
	}
}

func TestSiloCompareUsesFixedReadInterval(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newCompareFixture(t, nil, nil, map[string][]string{}, map[string]store.ArrFile{})
		s := f.service()
		var starts []time.Time
		s.transport = rateLimitTransport(func(r *http.Request) (*http.Response, error) {
			if r.URL.Host == "silo.test" {
				starts = append(starts, time.Now())
			}
			return f.RoundTrip(r)
		})
		require.NoError(t, s.Tick(t.Context()))
		require.Len(t, starts, 2)
		require.Equal(t, 60*time.Millisecond, starts[1].Sub(starts[0]))
	})
}
