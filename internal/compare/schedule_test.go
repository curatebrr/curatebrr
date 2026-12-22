// SPDX-License-Identifier: GPL-2.0-or-later

package compare

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
	"github.com/curatebrr/curatebrr/internal/store/storetest"
)

type clockTransport func(*http.Request) (*http.Response, error)

func (f clockTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Host == "radarr.invalid" && r.URL.Path == "/api/v3/movie" {
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("[]")), Header: http.Header{}}, nil
	}
	return f(r)
}

func TestSchedulerNeverFiresDuringScanWindow(t *testing.T) {
	// The first protected instant in New York on a fall-back day (02:00 EST,
	// after 01:00-01:59 repeats), a spring-forward day (03:00 EDT, since 02:00
	// does not exist) and an ordinary summer day (02:00 EDT).
	for _, start := range []time.Time{
		time.Date(2026, 11, 1, 7, 0, 0, 0, time.UTC),
		time.Date(2027, 3, 14, 7, 0, 0, 0, time.UTC),
		time.Date(2027, 6, 1, 6, 0, 0, 0, time.UTC),
	} {
		t.Run(start.Format(time.DateOnly), func(t *testing.T) {
			db, err := storetest.Open(t.Context(), filepath.Join(t.TempDir(), "compare.db"))
			require.NoError(t, err)
			defer func() { require.NoError(t, db.Close()) }()
			addCompareSource(t, db)
			_, err = db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Refreshes: true}, Kind: "silo", Name: "Silo", URL: "http://silo", Libraries: []store.Library{{ID: "movies", Type: "movies", Paths: []string{"/movies"}}}, SelectedLibraries: []string{"movies"}}, "secret")
			require.NoError(t, err)
			// A 05:00 daily compare shows that the window ends exactly at 05:00.
			schedule, err := ParseSchedule("05:00", "America/New_York")
			require.NoError(t, err)
			local := func(days, hour, minute int) time.Time {
				return time.Date(start.Year(), start.Month(), start.Day()+days, hour, minute, 0, 0, schedule.Location)
			}
			var now time.Time
			calls := 0
			service := New(db, schedule, zerolog.Nop(), clockTransport(func(*http.Request) (*http.Response, error) {
				calls++
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"items":[],"page":{"has_more":false}}`)), Header: http.Header{}}, nil
			}))
			service.now = func() time.Time { return now }
			tick := func(at time.Time, want int) {
				t.Helper()
				now = at
				require.NoError(t, service.Tick(t.Context()))
				require.Equal(t, want, calls, "catalog reads after %s", at)
			}
			tick(start.Add(-time.Minute), 1) // The first compare runs at startup, one minute before the window.
			for _, at := range []time.Time{start, local(0, 3, 30), local(0, 4, 59)} {
				now = at
				require.ErrorIs(t, service.RequestNow(), ErrScanWindow, "manual request at %s", at)
				tick(at, 1)
			}
			tick(local(0, 5, 0), 2)
			tick(local(1, 1, 59), 2) // The next day does not replay completed work.
		})
	}
}

func TestConfiguredWindowAndCheckNowAreRejected(t *testing.T) {
	for _, clock := range []string{"02:00", "02:59", "03:00", "04:59"} {
		if _, err := ParseSchedule(clock, "UTC"); !errors.Is(err, ErrScanWindow) {
			t.Fatalf("%s: %v", clock, err)
		}
	}
	for _, clock := range []string{"01:59", "05:00", "06:00", "23:59"} {
		if _, err := ParseSchedule(clock, "UTC"); err != nil {
			t.Fatal(err)
		}
	}
	schedule, _ := ParseSchedule("06:00", "UTC")
	service := New(nil, schedule, zerolog.Nop(), nil)
	for _, hour := range []int{1, 2, 3, 4, 5} {
		service.now = func() time.Time { return time.Date(2027, 1, 1, hour, 0, 0, 0, time.UTC) }
		recorder := httptest.NewRecorder()
		service.CheckNow(recorder, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/compare", nil))
		wanted := http.StatusAccepted
		if hour >= 2 && hour < 5 {
			wanted = http.StatusConflict
		}
		if recorder.Code != wanted {
			t.Fatalf("hour %d status %d want %d", hour, recorder.Code, wanted)
		}
	}
}

func TestCompareStopsWhenClockEntersScanWindow(t *testing.T) {
	ctx := context.Background()
	db, err := storetest.Open(ctx, filepath.Join(t.TempDir(), "compare.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	addCompareSource(t, db)
	server, err := db.CreateConnection(ctx, store.Connection{Uses: &groups.Uses{Refreshes: true}, Kind: "silo", Name: "Silo", URL: "http://silo", Libraries: []store.Library{{ID: "movies", Type: "movies", Paths: []string{"/movies"}}}, SelectedLibraries: []string{"movies"}}, "secret")
	if err != nil {
		t.Fatal(err)
	}
	schedule, _ := ParseSchedule("06:00", "UTC")
	now := time.Date(2027, 1, 1, 1, 59, 59, 0, time.UTC)
	calls := 0
	transport := clockTransport(func(_ *http.Request) (*http.Response, error) {
		calls++
		now = now.Add(time.Second)
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"items":[{"content_id":"movie-tmdb-1"}],"page":{"has_more":false}}`)), Header: http.Header{}}, nil
	})
	service := New(db, schedule, zerolog.Nop(), transport)
	service.now = func() time.Time { return now }
	if err := service.Server(ctx, server.ID); err == nil {
		t.Fatal("cross-window compare succeeded")
	}
	if calls != 1 {
		t.Fatalf("started %d requests, want 1", calls)
	}
	progress, err := db.LibraryCompare(ctx, server.ID)
	if err != nil || progress != nil {
		t.Fatalf("partial compare committed: %#v %v", progress, err)
	}
}

func TestInFlightReadCancelsAtSpringForwardWindow(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		db, err := storetest.Open(ctx, filepath.Join(t.TempDir(), "compare.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = db.Close() }()
		addCompareSource(t, db)
		server, err := db.CreateConnection(ctx, store.Connection{Uses: &groups.Uses{Refreshes: true}, Kind: "silo", Name: "Silo", URL: "http://silo", Libraries: []store.Library{{ID: "movies", Type: "movies", Paths: []string{"/movies"}}}, SelectedLibraries: []string{"movies"}}, "secret")
		if err != nil {
			t.Fatal(err)
		}
		schedule, err := ParseSchedule("06:00", "America/New_York")
		if err != nil {
			t.Fatal(err)
		}
		now := time.Date(2027, 3, 14, 1, 59, 59, 990000000, schedule.Location)
		next := schedule.nextWindow(now)
		if next.Hour() != 3 || next.Sub(now) != 10*time.Millisecond {
			t.Fatalf("next window %s, delay %s", next, next.Sub(now))
		}
		calls := 0
		transport := clockTransport(func(r *http.Request) (*http.Response, error) {
			calls++
			<-r.Context().Done()
			return nil, r.Context().Err()
		})
		service := New(db, schedule, zerolog.Nop(), transport)
		service.now = func() time.Time { return now }
		if err := service.Server(ctx, server.ID); err == nil {
			t.Fatal("in-flight read was not cancelled")
		}
		if calls != 1 {
			t.Fatalf("got %d calls", calls)
		}
		progress, err := db.LibraryCompare(ctx, server.ID)
		if err != nil || progress != nil {
			t.Fatalf("partial compare committed: %#v %v", progress, err)
		}
	})
}

func TestNestedUnselectedNonVideoLibraryExcludesArrFiles(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newCompareFixture(t, []store.ArrTitle{compareMovie(1, "/arr/Movies/Private/One", "one.mkv", 123)}, nil, nil, nil)
		f.server.Libraries = []store.Library{
			{ID: "movies", Type: "movies", Paths: []string{"/media/Movies"}},
			{ID: "private", Type: "music", Paths: []string{"/media/Movies/Private"}},
		}
		f.server.SelectedLibraries = []string{"movies"}
		var err error
		f.server, err = f.db.UpdateConnection(t.Context(), f.server, nil)
		require.NoError(t, err)
		require.NoError(t, f.service().Tick(t.Context()))
		records, err := f.db.RefreshConfirmations(t.Context())
		require.NoError(t, err)
		require.Empty(t, records, "a file under an unselected nested library is not compared")
	})
}

func TestSchedulerBacksOffFailedComparesAcrossRestart(t *testing.T) {
	for _, first := range []bool{true, false} {
		t.Run(map[bool]string{true: "first", false: "scheduled"}[first], func(t *testing.T) {
			ctx := t.Context()
			name := filepath.Join(t.TempDir(), "backoff.db")
			db, err := storetest.Open(ctx, name)
			require.NoError(t, err)
			defer func() { require.NoError(t, db.Close()) }()
			addCompareSource(t, db)
			server, err := db.CreateConnection(ctx, store.Connection{Uses: &groups.Uses{Refreshes: true}, Kind: "silo", URL: "http://silo",
				Libraries: []store.Library{{ID: "movies", Type: "movies", Paths: []string{"/movies"}}}, SelectedLibraries: []string{"movies"}}, "secret")
			require.NoError(t, err)
			schedule, err := ParseSchedule("06:00", "America/New_York")
			require.NoError(t, err)
			now := time.Date(2030, 1, 2, 6, 0, 0, 0, schedule.Location)
			if !first {
				require.NoError(t, db.SaveLibraryCompare(ctx, server, nil, nil, nil, true, now.Add(-24*time.Hour), "2030-01-01", nil, ""))
			}
			calls := 0
			failed := true
			transport := clockTransport(func(_ *http.Request) (*http.Response, error) {
				require.False(t, schedule.blocked(now), "no reads in protected window")
				calls++
				if failed {
					return nil, errors.New("catalog unavailable")
				}
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"items":[],"page":{"has_more":false}}`)), Header: http.Header{}}, nil
			})
			service := New(db, schedule, zerolog.Nop(), transport)
			service.now = func() time.Time { return now }
			require.Error(t, service.Tick(ctx))
			require.Equal(t, 1, calls)
			// Reopen the store, replacing both process-local scheduler and SQLite connection.
			require.NoError(t, db.Close())
			db, err = storetest.Open(ctx, name)
			require.NoError(t, err)
			service = New(db, schedule, zerolog.Nop(), transport)
			service.now = func() time.Time { return now }
			for range 59 {
				now = now.Add(time.Minute)
				require.NoError(t, service.Tick(ctx))
			}
			require.Equal(t, 1, calls, "minute ticks and restart must not reread catalogs")
			now = now.Add(time.Minute)
			require.Error(t, service.Tick(ctx))
			require.Equal(t, 2, calls, "one retry at the hour boundary")
			failed = false
			now = now.Add(time.Hour)
			require.NoError(t, service.Tick(ctx))
			require.Equal(t, 3, calls)
			require.NoError(t, service.Tick(ctx))
			require.Equal(t, 3, calls, "successful completion consumes today's schedule")
		})
	}
}

func TestFailedFirstCompareRetriesOnlyAfterScanWindow(t *testing.T) {
	db, err := storetest.Open(t.Context(), filepath.Join(t.TempDir(), "backoff.db"))
	require.NoError(t, err)
	defer func() { require.NoError(t, db.Close()) }()
	addCompareSource(t, db)
	_, err = db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Refreshes: true}, Kind: "silo", URL: "http://silo",
		Libraries: []store.Library{{ID: "movies", Type: "movies", Paths: []string{"/movies"}}}, SelectedLibraries: []string{"movies"}}, "secret")
	require.NoError(t, err)
	schedule, err := ParseSchedule("06:00", "America/New_York")
	require.NoError(t, err)
	now := time.Date(2030, 1, 2, 1, 59, 0, 0, schedule.Location)
	calls := 0
	transport := clockTransport(func(_ *http.Request) (*http.Response, error) {
		calls++
		return nil, errors.New("catalog unavailable")
	})
	service := New(db, schedule, zerolog.Nop(), transport)
	service.now = func() time.Time { return now }
	require.Error(t, service.Tick(t.Context()))
	for range 180 {
		now = now.Add(time.Minute)
		require.NoError(t, service.Tick(t.Context()))
	}
	require.Equal(t, 1, calls)
	now = now.Add(time.Minute)
	require.Error(t, service.Tick(t.Context()))
	require.Equal(t, 2, calls, "retry at 05:00 even though the daily time is 06:00")
	// An intentional check-now remains available during automatic backoff.
	require.NoError(t, service.RequestNow())
	require.Error(t, service.Tick(t.Context()))
	require.Equal(t, 3, calls)
}

func addCompareSource(t *testing.T, db *store.Store) {
	t.Helper()
	source, err := db.CreateConnection(t.Context(), store.Connection{Kind: "radarr", URL: "http://radarr.invalid", Uses: &groups.Uses{Requests: true, Refreshes: true}}, "key")
	require.NoError(t, err)
	require.NoError(t, db.SaveArrPoll(t.Context(), source, time.Now(), nil, nil, true))
}
