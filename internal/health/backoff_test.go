// SPDX-License-Identifier: GPL-2.0-or-later

package health_test

import (
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/health"
	"github.com/curatebrr/curatebrr/internal/store"
	"github.com/curatebrr/curatebrr/internal/store/storetest"
)

func TestSQLiteRecoveredRetriesBackOffAcrossRestart(t *testing.T) {
	for _, failure := range []string{"503", "transport", "429-seconds", "429-date", "429-long"} {
		t.Run(failure, func(t *testing.T) {
			file := filepath.Join(t.TempDir(), "health.db")
			db, err := storetest.Open(t.Context(), file)
			require.NoError(t, err)
			defer func() { require.NoError(t, db.Close()) }()
			_, err = db.CreateConnection(t.Context(), store.Connection{Kind: "radarr", Uses: &groups.Uses{Refreshes: true}}, "key")
			require.NoError(t, err)
			c, err := db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Refreshes: true}, Kind: "plex", Libraries: []store.Library{{ID: "movies", Paths: []string{"/movies"}}}, SelectedLibraries: []string{"movies"}, URL: "http://media.invalid"}, "")
			require.NoError(t, err)
			_, err = db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Refreshes: true}, Kind: "discord", URL: "http://discord.invalid/webhook"}, "")
			require.NoError(t, err)
			clock := newClock()
			start := clock.Now().Add(2 * time.Minute)
			missing := true
			var attempts []time.Duration
			post := transport(func(r *http.Request) (*http.Response, error) {
				body, readErr := io.ReadAll(r.Body)
				if readErr != nil {
					return nil, readErr
				}
				if !strings.Contains(string(body), "recovered") {
					return &http.Response{StatusCode: 204, Body: http.NoBody}, nil
				}
				attempts = append(attempts, clock.Now().Sub(start))
				if len(attempts) >= 3 {
					return &http.Response{StatusCode: 204, Body: http.NoBody}, nil
				}
				if failure == "transport" {
					return nil, errors.New("response lost")
				}
				response := &http.Response{StatusCode: 503, Body: http.NoBody, Header: make(http.Header)}
				if failure == "429-seconds" {
					response.StatusCode = 429
					response.Header.Set("Retry-After", "75.5")
				}
				if failure == "429-date" {
					response.StatusCode = 429
					response.Header.Set("Retry-After", start.Add(75*time.Second).Format(http.TimeFormat))
				}
				if failure == "429-long" {
					response.StatusCode = 429
					response.Header.Set("Retry-After", "1200")
				}
				return response, nil
			})
			makeService := func() *health.Service {
				return health.New(db, "/anchor", zerolog.Nop(), post, health.WithClock(clock), health.WithStat(func(string) (os.FileInfo, error) {
					if missing {
						return nil, os.ErrNotExist
					}
					return nil, nil
				}))
			}
			s := makeService()
			report := func() {
				available, reportErr := s.Available(t.Context(), c)
				require.NoError(t, reportErr)
				require.Equal(t, !missing, available, "delivery backoff cannot hold refreshes")
			}
			reopen := func() {
				require.NoError(t, db.Close())
				db, err = storetest.Open(t.Context(), file)
				require.NoError(t, err)
				s = makeService()
			}
			report()
			missing = false
			report()
			clock.advance(2 * time.Minute)
			ticks := 7
			if failure == "429-long" {
				ticks = 81
			}
			for tick := range ticks {
				if tick > 0 {
					clock.advance(30 * time.Second)
				}
				if tick == 2 {
					reopen()
				}
				report()
				if tick == 0 {
					require.Len(t, attempts, 1)
				}
				if tick == 2 {
					want := 2
					if strings.HasPrefix(failure, "429") {
						want = 1
					}
					require.Len(t, attempts, want, "restart before the deadline cannot resend Recovered")
				}
			}
			want := []time.Duration{0, 30 * time.Second, 90 * time.Second}
			if failure == "429-seconds" {
				want = []time.Duration{0, 90 * time.Second, 180 * time.Second}
			}
			if failure == "429-date" {
				want = []time.Duration{0, 90 * time.Second, 150 * time.Second}
			}
			if failure == "429-long" {
				want = []time.Duration{0, 20 * time.Minute, 40 * time.Minute}
			}
			require.Equal(t, want, attempts)
			reopen()
			clock.advance(20 * time.Minute)
			report()
			require.Equal(t, want, attempts, "acknowledged Recovered cannot repeat after restart")
		})
	}
}

func TestSQLiteDownRetriesBackOffAcrossRestart(t *testing.T) {
	for _, failure := range []string{"503", "transport", "429-seconds", "429-date"} {
		t.Run(failure, func(t *testing.T) {
			file := filepath.Join(t.TempDir(), "health.db")
			db, err := storetest.Open(t.Context(), file)
			require.NoError(t, err)
			defer func() { require.NoError(t, db.Close()) }()
			_, err = db.CreateConnection(t.Context(), store.Connection{Kind: "radarr", Uses: &groups.Uses{Refreshes: true}}, "key")
			require.NoError(t, err)
			c, err := db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Refreshes: true}, Kind: "plex", Libraries: []store.Library{{ID: "movies", Paths: []string{"/movies"}}}, SelectedLibraries: []string{"movies"}, URL: "http://media.invalid"}, "")
			require.NoError(t, err)
			_, err = db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Refreshes: true}, Kind: "discord", URL: "http://discord.invalid/webhook"}, "")
			require.NoError(t, err)
			clock := newClock()
			start := clock.Now()
			var attempts []time.Duration
			post := transport(func(_ *http.Request) (*http.Response, error) {
				attempts = append(attempts, clock.Now().Sub(start))
				if failure == "transport" {
					return nil, errors.New("response lost")
				}
				response := &http.Response{StatusCode: 503, Body: http.NoBody, Header: make(http.Header)}
				if failure == "429-seconds" {
					response.StatusCode = 429
					response.Header.Set("Retry-After", "75.5")
				}
				if failure == "429-date" {
					response.StatusCode = 429
					response.Header.Set("Retry-After", start.Add(75*time.Second).Format(http.TimeFormat))
				}
				return response, nil
			})
			makeService := func() *health.Service {
				return health.New(db, "/anchor", zerolog.Nop(), post, health.WithClock(clock), health.WithStat(func(string) (os.FileInfo, error) {
					return nil, os.ErrNotExist
				}))
			}
			s := makeService()
			for tick := range 11 {
				if tick > 0 {
					clock.advance(30 * time.Second)
				}
				if tick == 2 {
					require.NoError(t, db.Close())
					db, err = storetest.Open(t.Context(), file)
					require.NoError(t, err)
					s = makeService()
				}
				require.NoError(t, s.Check(t.Context()))
				// Start the outage on the first check, without manufacturing a
				// held refresh merely to keep subsequent health checks eligible.
				if tick == 0 {
					_, err = s.Available(t.Context(), c)
					require.NoError(t, err)
				}
			}
			want := []time.Duration{0, 30 * time.Second, 90 * time.Second, 210 * time.Second}
			if failure == "429-seconds" {
				want = []time.Duration{0, 90 * time.Second, 180 * time.Second, 300 * time.Second}
			}
			if failure == "429-date" {
				want = []time.Duration{0, 90 * time.Second, 150 * time.Second, 270 * time.Second}
			}
			require.Equal(t, want, attempts, "eleven health checks must honor increasing retry gaps across SQLite reopen")
		})
	}
}

func TestDownRetryDelayCapsAtFifteenMinutes(t *testing.T) {
	for _, failure := range []string{"503", "429-long"} {
		t.Run(failure, func(t *testing.T) {
			db, c := newStore()
			db.connections = append(db.connections, store.Connection{ID: "discord", Kind: "discord", URL: "http://discord.invalid/webhook"})
			clock := newClock()
			start := clock.Now()
			var attempts []time.Duration
			post := transport(func(*http.Request) (*http.Response, error) {
				attempts = append(attempts, clock.Now().Sub(start))
				response := &http.Response{StatusCode: 503, Body: http.NoBody, Header: make(http.Header)}
				if failure == "429-long" {
					response.StatusCode = 429
					response.Header.Set("Retry-After", "1200")
				}
				return response, nil
			})
			s := health.New(db, "/anchor", zerolog.Nop(), post, health.WithClock(clock), health.WithStat(func(string) (os.FileInfo, error) {
				return nil, os.ErrNotExist
			}))
			for tick := range 152 {
				if tick > 0 {
					clock.advance(30 * time.Second)
				}
				available, err := s.Available(t.Context(), c)
				require.NoError(t, err)
				require.False(t, available)
			}
			want := []time.Duration{0, 30 * time.Second, 90 * time.Second, 210 * time.Second, 450 * time.Second, 930 * time.Second,
				1830 * time.Second, 2730 * time.Second, 3630 * time.Second, 4530 * time.Second}
			if failure == "429-long" {
				want = []time.Duration{0, 20 * time.Minute, 40 * time.Minute, 60 * time.Minute}
			}
			require.Equal(t, want, attempts, "ordinary gaps cap at fifteen minutes; a longer Retry-After still wins")
		})
	}
}

func TestSQLiteRetryDelayResetsBetweenOutageEvents(t *testing.T) {
	db, err := storetest.Open(t.Context(), filepath.Join(t.TempDir(), "health.db"))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	_, err = db.CreateConnection(t.Context(), store.Connection{Kind: "radarr", Uses: &groups.Uses{Refreshes: true}}, "key")
	require.NoError(t, err)
	c, err := db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Refreshes: true}, Kind: "plex", Libraries: []store.Library{{ID: "movies", Paths: []string{"/movies"}}}, SelectedLibraries: []string{"movies"}, URL: "http://media.invalid"}, "")
	require.NoError(t, err)
	_, err = db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Refreshes: true}, Kind: "discord", URL: "http://discord.invalid/webhook"}, "")
	require.NoError(t, err)
	clock := newClock()
	start := clock.Now()
	missing := true
	var down, recovered []time.Duration
	post := transport(func(r *http.Request) (*http.Response, error) {
		body, readErr := io.ReadAll(r.Body)
		if readErr != nil {
			return nil, readErr
		}
		attempts := &down
		if strings.Contains(string(body), "recovered") {
			attempts = &recovered
		}
		*attempts = append(*attempts, clock.Now().Sub(start))
		status := 503
		if len(*attempts)%3 == 0 {
			status = 204
		}
		return &http.Response{StatusCode: status, Body: http.NoBody}, nil
	})
	s := health.New(db, "/anchor", zerolog.Nop(), post, health.WithClock(clock), health.WithStat(func(string) (os.FileInfo, error) {
		if missing {
			return nil, os.ErrNotExist
		}
		return nil, nil
	}))
	report := func() {
		available, reportErr := s.Available(t.Context(), c)
		require.NoError(t, reportErr)
		require.Equal(t, !missing, available)
	}
	report()
	clock.advance(30 * time.Second)
	report()
	clock.advance(time.Minute)
	report()
	missing = false
	report()
	clock.advance(2 * time.Minute)
	report()
	for range 3 {
		clock.advance(30 * time.Second)
		report()
	}
	require.Equal(t, []time.Duration{210 * time.Second, 240 * time.Second, 300 * time.Second}, recovered,
		"Recovered starts at thirty seconds instead of inheriting the Down retry delay")
	missing = true
	report()
	for range 3 {
		clock.advance(30 * time.Second)
		report()
	}
	require.Equal(t, []time.Duration{0, 30 * time.Second, 90 * time.Second, 300 * time.Second, 330 * time.Second, 390 * time.Second}, down,
		"a later outage on the same destination starts with fresh backoff")
}

func TestSQLiteRecoveredBackoffPreservesOldestFirst(t *testing.T) {
	db, err := storetest.Open(t.Context(), filepath.Join(t.TempDir(), "health.db"))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	_, err = db.CreateConnection(t.Context(), store.Connection{Kind: "radarr", Uses: &groups.Uses{Refreshes: true}}, "key")
	require.NoError(t, err)
	c, err := db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Refreshes: true}, Kind: "plex", Libraries: []store.Library{{ID: "movies", Paths: []string{"/movies"}}}, SelectedLibraries: []string{"movies"}, URL: "http://media.invalid"}, "")
	require.NoError(t, err)
	_, err = db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Refreshes: true}, Kind: "discord", URL: "http://discord.invalid/webhook"}, "")
	require.NoError(t, err)
	clock := newClock()
	missing := true
	var messages []string
	post := transport(func(r *http.Request) (*http.Response, error) {
		body, readErr := io.ReadAll(r.Body)
		if readErr != nil {
			return nil, readErr
		}
		messages = append(messages, string(body))
		response := &http.Response{StatusCode: 204, Body: http.NoBody, Header: make(http.Header)}
		if len(messages) == 2 {
			response.StatusCode = 429
			response.Header.Set("Retry-After", "1200")
		}
		return response, nil
	})
	s := health.New(db, "/anchor", zerolog.Nop(), post, health.WithClock(clock), health.WithStat(func(string) (os.FileInfo, error) {
		if missing {
			return nil, os.ErrNotExist
		}
		return nil, nil
	}))
	report := func() {
		available, reportErr := s.Available(t.Context(), c)
		require.NoError(t, reportErr)
		require.Equal(t, !missing, available)
	}
	report()
	missing = false
	report()
	clock.advance(2 * time.Minute)
	report()
	require.Len(t, messages, 2)
	require.Contains(t, messages[1], "recovered")
	missing = true
	report()
	require.Len(t, messages, 3, "a deferred Recovered cannot prevent the newer Down")
	require.Contains(t, messages[2], "down")
	missing = false
	report()
	clock.advance(2 * time.Minute)
	report()
	require.Len(t, messages, 3, "the newer Recovered must wait behind the oldest retained Recovered")
	clock.advance(18 * time.Minute)
	report()
	report()
	report()
	require.Len(t, messages, 5, "each retained Recovered is acknowledged once its predecessor clears")
	require.Contains(t, messages[3], "recovered")
	require.Contains(t, messages[4], "recovered")
}
