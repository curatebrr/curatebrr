// SPDX-License-Identifier: GPL-2.0-or-later

package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

func holdDatabase(t *testing.T, path, begin string) (release func()) {
	t.Helper()
	other, err := sql.Open("sqlite", path)
	require.NoError(t, err)
	other.SetMaxOpenConns(1)
	t.Cleanup(func() { require.NoError(t, other.Close()) })
	for _, statement := range []string{"CREATE TABLE IF NOT EXISTS outside (id INTEGER)", begin, "SELECT * FROM outside"} {
		_, err = other.ExecContext(t.Context(), statement)
		require.NoError(t, err)
	}
	return func() {
		_, err := other.ExecContext(t.Context(), "ROLLBACK")
		require.NoError(t, err)
	}
}

func addRadarr(ctx context.Context, s *Store) error {
	_, err := s.CreateConnection(ctx, Connection{Kind: "radarr", URL: "http://radarr.invalid"}, "fixture")
	return err
}

func requireConnections(t *testing.T, s *Store, count int) {
	t.Helper()
	saved, err := s.Connections(t.Context())
	require.NoError(t, err)
	require.Len(t, saved, count)
}

func requireBusy(t *testing.T, err error) {
	t.Helper()
	var failure *sqlite.Error
	require.ErrorAs(t, err, &failure)
	require.Equal(t, sqlite3.SQLITE_BUSY, failure.Code())
}

func TestWriteWhileAnotherProgramReads(t *testing.T) {
	succeeded := func(t *testing.T, err error, waited time.Duration) {
		require.NoError(t, err)
		require.Less(t, waited, time.Second)
	}
	for _, test := range []struct {
		name    string
		prepare func(*testing.T, *Store)
		act     func(release, cancel func())
		check   func(*testing.T, error, time.Duration)
		saved   int
	}{
		{
			name:  "succeeds once the reader finishes",
			act:   func(release, _ func()) { release() },
			check: succeeded,
			saved: 1,
		},
		{
			name: "succeeds on a replacement connection",
			prepare: func(t *testing.T, s *Store) {
				conn, err := s.db.Conn(t.Context())
				require.NoError(t, err)
				_, err = conn.ExecContext(t.Context(), "PRAGMA busy_timeout = 0")
				require.NoError(t, err)
				require.ErrorIs(t, conn.Raw(func(any) error { return driver.ErrBadConn }), driver.ErrBadConn)
			},
			act:   func(release, _ func()) { release() },
			check: succeeded,
			saved: 1,
		},
		{
			name: "reports busy when the reader outlasts the wait",
			act:  func(_, _ func()) {},
			check: func(t *testing.T, err error, waited time.Duration) {
				requireBusy(t, err)
				require.Equal(t, time.Second, waited)
			},
		},
		{
			name: "stops waiting when canceled",
			act:  func(_, cancel func()) { cancel() },
			check: func(t *testing.T, err error, waited time.Duration) {
				require.ErrorIs(t, err, context.Canceled)
				require.Zero(t, waited)
			},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				path := filepath.Join(t.TempDir(), "curatebrr.db")
				s, err := openTestStore(t.Context(), path)
				require.NoError(t, err)
				t.Cleanup(func() { require.NoError(t, s.Close()) })
				if test.prepare != nil {
					test.prepare(t, s)
				}
				release := holdDatabase(t, path, "BEGIN")
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				start := time.Now()
				result := make(chan error, 1)
				go func() { result <- addRadarr(ctx, s) }()
				synctest.Wait()
				test.act(release, cancel)
				test.check(t, <-result, time.Since(start))
				requireConnections(t, s, test.saved)
			})
		})
	}
}

func TestOpenWhileAnotherProgramReads(t *testing.T) {
	for _, test := range []struct {
		name  string
		act   func(release, cancel func())
		check func(*testing.T, error)
	}{
		{"migrates once the reader finishes", func(release, _ func()) { release() }, func(t *testing.T, err error) { require.NoError(t, err) }},
		{"reports busy when the reader outlasts the wait", func(_, _ func()) {}, requireBusy},
		{"stops waiting when canceled", func(_, cancel func()) { cancel() }, func(t *testing.T, err error) { require.ErrorIs(t, err, context.Canceled) }},
	} {
		t.Run(test.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				path := filepath.Join(t.TempDir(), "curatebrr.db")
				release := holdDatabase(t, path, "BEGIN")
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				result := make(chan error, 1)
				go func() {
					s, err := openTestStore(ctx, path)
					if err == nil {
						err = s.Close()
					}
					result <- err
				}()
				synctest.Wait()
				test.act(release, cancel)
				err := <-result
				test.check(t, err)
				if err != nil {
					release()
				}
				s, err := openTestStore(t.Context(), path)
				require.NoError(t, err)
				t.Cleanup(func() { require.NoError(t, s.Close()) })
				require.NoError(t, addRadarr(t.Context(), s))
			})
		})
	}
}

func TestWriteAfterReadWhileAnotherProgramWrites(t *testing.T) {
	path := filepath.Join(t.TempDir(), "curatebrr.db")
	s, err := openTestStore(t.Context(), path)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, s.Close()) })
	release := holdDatabase(t, path, "BEGIN IMMEDIATE")
	requireBusy(t, addRadarr(t.Context(), s))
	requireConnections(t, s, 0)
	release()
	require.NoError(t, addRadarr(t.Context(), s))
	requireConnections(t, s, 1)
}
