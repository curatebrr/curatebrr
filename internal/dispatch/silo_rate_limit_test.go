// SPDX-License-Identifier: GPL-2.0-or-later

package dispatch_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/dispatch"
	"github.com/curatebrr/curatebrr/internal/health"
	"github.com/curatebrr/curatebrr/internal/store"
)

type rateLimitAvailability struct{ available bool }

func (g *rateLimitAvailability) Available(context.Context, store.Connection) (bool, error) {
	return g.available, nil
}

func (*rateLimitAvailability) RecordRefresh(context.Context, store.Connection, error) error {
	return nil
}

func TestSilo429RefreshRechecksQuietPeriodAndAvailability(t *testing.T) {
	for _, change := range []string{"activity", "availability"} {
		t.Run(change, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := newPassFixture(t)
				f.importTitle(t)
				gate := &rateLimitAvailability{available: true}
				calls := 0
				transport := dispatchTransport(func(r *http.Request) (*http.Response, error) {
					calls++
					if calls == 1 {
						if change == "activity" {
							f.now = f.now.Add(time.Minute)
							require.NoError(t, f.db.SaveArrPoll(t.Context(), f.source, f.now, []store.ArrEvent{{HistoryID: 2, TitleID: 7, TitleKey: f.title().Key,
								Type: "downloadFolderImported", Date: f.now, Payload: json.RawMessage(`{"data":{"importedPath":"/Movies/Test {tmdb-7}/movie.mkv"}}`)}}, []store.ArrTitle{f.title()}, false))
						} else {
							gate.available = false
						}
						return &http.Response{StatusCode: 429, Header: http.Header{"Retry-After": {"2"}}, Body: http.NoBody}, nil
					}
					return &http.Response{StatusCode: 202, Body: http.NoBody}, nil
				})
				f.service = dispatch.New(f.db, 2*time.Minute, zerolog.Nop(), transport,
					dispatch.WithAvailability(gate), dispatch.WithClock(func() time.Time { return f.now }))
				f.now = f.now.Add(2 * time.Minute)
				require.Error(t, f.service.Dispatch(t.Context(), f.now))
				require.Equal(t, 1, calls, "a rejected scan cannot bypass changed eligibility after its wait")
				require.NoError(t, f.service.Dispatch(t.Context(), f.now))
				require.Equal(t, 1, calls, "fresh activity owns its quiet deadline; unavailable storage retains the hold")
				gate.available = true
				f.now = f.now.Add(2 * time.Minute)
				require.NoError(t, f.service.Dispatch(t.Context(), f.now))
				require.Equal(t, 2, calls)
			})
		})
	}
}

func TestSilo429HeldRefreshSurvivesInterruptedWait(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newPassFixture(t)
		f.importTitle(t)
		calls := 0
		transport := dispatchTransport(func(r *http.Request) (*http.Response, error) {
			calls++
			if calls == 1 {
				return &http.Response{StatusCode: 503, Body: http.NoBody}, nil
			}
			return &http.Response{StatusCode: 429, Header: http.Header{"Retry-After": {"3600"}}, Body: http.NoBody}, nil
		})
		f.service = dispatch.New(f.db, 2*time.Minute, zerolog.Nop(), transport,
			dispatch.WithAvailability(manualAvailable{}), dispatch.WithClock(func() time.Time { return f.now }))
		f.now = f.now.Add(2 * time.Minute)
		require.Error(t, f.service.Dispatch(t.Context(), f.now))
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		require.Error(t, f.service.Dispatch(ctx, f.now))
		require.Equal(t, 2, calls, "do not retry early when Retry-After exceeds the caller deadline")
		held, err := f.db.HeldRefreshes(t.Context())
		require.NoError(t, err)
		require.Len(t, held, 1, "interruption cannot retire a rate-limited delivery")
		// A replacement dispatcher must still discover and complete the hold.
		f.service = dispatch.New(f.db, 2*time.Minute, zerolog.Nop(), dispatchTransport(func(r *http.Request) (*http.Response, error) {
			calls++
			return &http.Response{StatusCode: 202, Body: http.NoBody}, nil
		}), dispatch.WithAvailability(manualAvailable{}), dispatch.WithClock(func() time.Time { return f.now }))
		require.NoError(t, f.service.Dispatch(t.Context(), f.now))
		held, err = f.db.HeldRefreshes(t.Context())
		require.NoError(t, err)
		require.Empty(t, held)
		require.Equal(t, 3, calls)
	})
}

func TestSilo429HeldRefreshAndConfirmationComplete(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newPassFixture(t)
		f.importTitle(t)
		posts, reads := 0, 0
		var limitedAt time.Time
		transport := dispatchTransport(func(r *http.Request) (*http.Response, error) {
			require.Equal(t, "Bearer silo-token", r.Header.Get("Authorization"))
			require.Equal(t, "admin", r.Header.Get("X-Profile-Id"))
			if r.Method == http.MethodPost {
				posts++
				if posts == 1 {
					return &http.Response{StatusCode: 503, Body: http.NoBody}, nil
				}
				if posts == 2 {
					held, err := f.db.HeldRefreshes(t.Context())
					require.NoError(t, err)
					require.Len(t, held, 1, "a rate-limited attempt must retain the held delivery")
					limitedAt = time.Now()
					return &http.Response{StatusCode: 429, Header: http.Header{"Retry-After": {"2"}}, Body: http.NoBody}, nil
				}
				require.GreaterOrEqual(t, time.Since(limitedAt), 2*time.Second)
				return &http.Response{StatusCode: 202, Body: http.NoBody}, nil
			}
			reads++
			if reads == 1 {
				limitedAt = time.Now()
				return &http.Response{StatusCode: 429, Header: http.Header{"Retry-After": {"2"}}, Body: http.NoBody}, nil
			}
			require.GreaterOrEqual(t, time.Since(limitedAt), 2*time.Second)
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"versions":[{"file_path":"/Movies/Test {tmdb-7}/movie.mkv","file_size":123}]}`))}, nil
		})
		f.service = dispatch.New(f.db, 2*time.Minute, zerolog.Nop(), transport,
			dispatch.WithAvailability(manualAvailable{}), dispatch.WithClock(func() time.Time { return f.now }))
		f.now = f.now.Add(2 * time.Minute)
		require.Error(t, f.service.Dispatch(t.Context(), f.now))
		held, err := f.db.HeldRefreshes(t.Context())
		require.NoError(t, err)
		require.Len(t, held, 1)
		require.NoError(t, f.service.Dispatch(t.Context(), f.now))
		held, err = f.db.HeldRefreshes(t.Context())
		require.NoError(t, err)
		require.Empty(t, held)
		require.NoError(t, f.service.Pass(t.Context(), f.now.Add(time.Hour)))
		rows, err := f.db.RefreshConfirmations(t.Context())
		require.NoError(t, err)
		require.Len(t, rows, 1)
		require.Equal(t, store.ConfirmationConfirmed, rows[0].State)
		require.Zero(t, rows[0].RetryAt)
		require.Equal(t, 3, posts)
		require.Equal(t, 2, reads)
	})
}

func TestSilo429LongWaitPreservesConfirmationGraceFromSuccessfulDelivery(t *testing.T) {
	for _, phase := range []string{"initial", "held", "confirmation retry", "confirmation read direct", "confirmation read health"} {
		t.Run(phase, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := newPassFixture(t)
				f.importTitle(t)
				base, started := f.now, time.Now()
				clock := func() time.Time { return base.Add(time.Since(started)) }
				posts, reads := 0, 0
				readPhase := strings.HasPrefix(phase, "confirmation read")
				confirmationPhase := strings.HasPrefix(phase, "confirmation")
				var acceptedAt time.Time
				transport := dispatchTransport(func(r *http.Request) (*http.Response, error) {
					if r.Method == http.MethodGet {
						reads++
						if readPhase && reads == 1 {
							return &http.Response{StatusCode: 429, Header: http.Header{"Retry-After": {"7200"}}, Body: http.NoBody}, nil
						}
						return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"versions":[]}`))}, nil
					}
					posts++
					if phase == "held" && posts == 1 {
						return &http.Response{StatusCode: 503, Body: http.NoBody}, nil
					}
					limitedAttempt := 1
					if phase != "initial" {
						limitedAttempt = 2
					}
					if !readPhase && posts == limitedAttempt {
						return &http.Response{StatusCode: 429, Header: http.Header{"Retry-After": {"7200"}}, Body: http.NoBody}, nil
					}
					acceptedAt = clock()
					return &http.Response{StatusCode: 202, Body: http.NoBody}, nil
				})
				var gate dispatch.Availability = manualAvailable{}
				if phase == "confirmation read health" {
					gate = health.New(f.db, "/anchor", zerolog.Nop(), transport,
						health.WithStat(func(string) (os.FileInfo, error) { return nil, nil }))
				}
				f.service = dispatch.New(f.db, 2*time.Minute, zerolog.Nop(), transport,
					dispatch.WithAvailability(gate), dispatch.WithClock(clock))
				time.Sleep(2 * time.Minute)
				if phase == "held" {
					require.Error(t, f.service.Dispatch(t.Context(), clock()))
				}
				require.NoError(t, f.service.Dispatch(t.Context(), clock()))
				if confirmationPhase {
					time.Sleep(time.Hour)
					require.NoError(t, f.service.Pass(t.Context(), clock()))
				}
				recoveredAt, before := acceptedAt, reads
				expected := base.Add(2*time.Minute + time.Minute)
				if confirmationPhase {
					expected = expected.Add(time.Hour)
				}
				require.Equal(t, expected, recoveredAt)
				rows, err := f.db.RefreshConfirmations(t.Context())
				require.NoError(t, err)
				require.Len(t, rows, 1)
				if confirmationPhase {
					require.Equal(t, recoveredAt, rows[0].RetryAt)
				} else {
					require.Equal(t, recoveredAt, rows[0].FirstSentAt)
				}
				require.NoError(t, f.service.Pass(t.Context(), clock()))
				time.Sleep(time.Hour - time.Nanosecond)
				require.NoError(t, f.service.Pass(t.Context(), clock()))
				require.Equal(t, before, reads, "the rejected attempt's wait must not consume confirmation grace")
				time.Sleep(time.Nanosecond)
				require.NoError(t, f.service.Pass(t.Context(), clock()))
				if !confirmationPhase {
					rows, err = f.db.RefreshConfirmations(t.Context())
					require.NoError(t, err)
					require.Equal(t, store.ConfirmationRetry, rows[0].State)
					time.Sleep(time.Hour - time.Nanosecond)
					require.NoError(t, f.service.Pass(t.Context(), clock()))
					require.Equal(t, before+1, reads, "a confirmation retry still gets its normal hour")
					time.Sleep(time.Nanosecond)
					require.NoError(t, f.service.Pass(t.Context(), clock()))
				}
				rows, err = f.db.RefreshConfirmations(t.Context())
				require.NoError(t, err)
				require.Equal(t, store.ConfirmationMismatch, rows[0].State)
			})
		})
	}
}
