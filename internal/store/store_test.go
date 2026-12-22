// SPDX-License-Identifier: GPL-2.0-or-later

package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/groups"
)

// migrationsBefore returns the embedded migrations older than version: the
// schema of a database written before that version shipped.
func migrationsBefore(t *testing.T, version int) fstest.MapFS {
	t.Helper()
	names, err := fs.Glob(migrations, "migrations/*.sql")
	require.NoError(t, err)
	old := fstest.MapFS{}
	for _, name := range names {
		prefix, _, _ := strings.Cut(path.Base(name), "_")
		v, err := strconv.Atoi(prefix)
		require.NoError(t, err)
		if v >= version {
			continue
		}
		data, err := migrations.ReadFile(name)
		require.NoError(t, err)
		old[name] = &fstest.MapFile{Data: data}
	}
	return old
}

// tableRows renders every row a query returns, to compare a table across a migration.
func tableRows(t *testing.T, s *Store, query string) string {
	t.Helper()
	rows, err := s.db.QueryContext(t.Context(), query)
	require.NoError(t, err)
	defer func() { require.NoError(t, rows.Close()) }()
	cols, err := rows.Columns()
	require.NoError(t, err)
	var result strings.Builder
	for rows.Next() {
		values := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range values {
			ptrs[i] = &values[i]
		}
		require.NoError(t, rows.Scan(ptrs...))
		_, _ = fmt.Fprint(&result, values)
	}
	require.NoError(t, rows.Err())
	return result.String()
}

func TestOpenRejectsInvalidDatabase(t *testing.T) {
	path := filepath.Join(t.TempDir(), "curatebrr.db")
	require.NoError(t, os.WriteFile(path, []byte("not a database"), 0o600))
	_, err := openTestStore(t.Context(), path)
	require.Error(t, err)
	data, err := os.ReadFile(path) //nolint:gosec // The test reads its own temporary database file.
	require.NoError(t, err)
	require.Equal(t, "not a database", string(data))
	_, err = os.Stat(path + ".key")
	require.ErrorIs(t, err, os.ErrNotExist)
}

func TestFreshDatabaseAppliesMigrationsInNumericOrder(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	require.NoError(t, err)
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	// Name order would run 0002 before 001 and 10 before both.
	source := fstest.MapFS{
		"migrations/0002_second.sql": {Data: []byte("INSERT INTO applied (version) VALUES (2);")},
		"migrations/10_third.sql":    {Data: []byte("INSERT INTO applied (version) VALUES (10);")},
		"migrations/001_first.sql":   {Data: []byte("CREATE TABLE applied (sequence INTEGER PRIMARY KEY AUTOINCREMENT, version INTEGER NOT NULL); INSERT INTO applied (version) VALUES (1);")},
	}
	s := &Store{db: db}
	require.NoError(t, s.migrate(t.Context(), source))
	rows, err := db.QueryContext(t.Context(), "SELECT version FROM applied ORDER BY sequence")
	require.NoError(t, err)
	defer func() { require.NoError(t, rows.Close()) }()
	var versions []int
	for rows.Next() {
		var version int
		require.NoError(t, rows.Scan(&version))
		versions = append(versions, version)
	}
	require.NoError(t, rows.Err())
	require.Equal(t, []int{1, 2, 10}, versions)
}

func TestMigrationsRejectDuplicateVersionsBeforeApplyingScripts(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	s := &Store{db: db}
	source := fstest.MapFS{
		"migrations/001_first.sql": {Data: []byte("CREATE TABLE first (id INTEGER);")},
		"migrations/0001_copy.sql": {Data: []byte("CREATE TABLE second (id INTEGER);")},
	}
	require.Error(t, s.migrate(t.Context(), source))
	var count int
	require.NoError(t, db.QueryRowContext(t.Context(), "SELECT COUNT(*) FROM schema_migrations").Scan(&count))
	require.Zero(t, count)
	require.NoError(t, db.QueryRowContext(t.Context(), "SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name IN ('first', 'second')").Scan(&count))
	require.Zero(t, count)
}

func openTestStore(ctx context.Context, path string, options ...Option) (*Store, error) {
	providers := groups.Providers{TMDB: true, Fanart: true}
	db, err := Open(ctx, path, append([]Option{WithGroupActivation(providers)}, options...)...)
	if err != nil || !db.FreshSchema() {
		return db, err
	}
	snap, err := db.GroupSettings(ctx, providers)
	if err == nil {
		err = db.SaveGroupSettings(ctx, snap, groups.Existing(providers))
	}
	if err != nil {
		return nil, errors.Join(err, db.Close())
	}
	return db, nil
}
