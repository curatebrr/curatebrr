// SPDX-License-Identifier: GPL-2.0-or-later

package compare

import (
	"errors"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
	"github.com/curatebrr/curatebrr/internal/store/storetest"
)

func TestInterruptedCompareFailureRetainsRetryAcrossRestart(t *testing.T) {
	ctx := t.Context()
	name := filepath.Join(t.TempDir(), "compare.db")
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
	require.NoError(t, db.SaveLibraryCompare(ctx, server, nil, nil, nil, true, now, "2030-01-02", nil, ""))
	now = now.Add(time.Minute)
	require.NoError(t, db.RecordLibraryCompareAttempt(ctx, server, now))
	_, err = db.UpdateConnection(ctx, server, new("rotated"))
	require.NoError(t, err)
	now = now.Add(time.Minute)
	calls := 0
	failed := true
	transport := clockTransport(func(*http.Request) (*http.Response, error) {
		calls++
		if failed {
			return nil, errors.New("catalog unavailable")
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"items":[],"page":{"has_more":false}}`)), Header: http.Header{}}, nil
	})
	service := New(db, schedule, zerolog.Nop(), transport)
	service.now = func() time.Time { return now }
	require.Error(t, service.Tick(ctx))
	require.Equal(t, 1, calls, "the interrupted compare retries promptly")
	require.NoError(t, db.Close())
	db, err = storetest.Open(ctx, name)
	require.NoError(t, err)
	service = New(db, schedule, zerolog.Nop(), transport)
	service.now = func() time.Time { return now }
	for range 59 {
		now = now.Add(time.Minute)
		require.NoError(t, service.Tick(ctx))
	}
	require.Equal(t, 1, calls, "ordinary failures retain hourly backoff after restart")
	now = now.Add(time.Minute)
	failed = false
	require.NoError(t, service.Tick(ctx))
	require.Equal(t, 2, calls, "failed interrupted work must remain eligible at the hour boundary")
	now = now.Add(time.Hour)
	require.NoError(t, service.Tick(ctx))
	require.Equal(t, 2, calls, "success clears retry intent")
}
