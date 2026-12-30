// SPDX-License-Identifier: GPL-2.0-or-later

// Package store owns database access and embedded migrations.
package store

import (
	"cmp"
	"context"
	"crypto/cipher"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/curatebrr/curatebrr/internal/groups"

	_ "modernc.org/sqlite" // Register the pure-Go SQLite driver.
)

const busyWait = time.Second

//go:embed migrations/*.sql
var migrations embed.FS

// Store owns the application database and encrypted connection credentials.
type Store struct {
	providers   groups.Providers
	db          *sql.DB
	freshSchema bool
	credentials cipher.AEAD
	now         func() time.Time
	location    *time.Location
	refreshWake chan struct{}
	uiMu        sync.Mutex
	uiChange    chan struct{}
}

// Option configures a store before migrations and credential loading.
type Option func(*Store)

// WithClock supplies the receipt clock for folder activity. Event log dates
// remain the dates reported by the arr, independently of scheduling.
func WithClock(now func() time.Time) Option {
	return func(s *Store) { s.now = now }
}

// WithLocation uses the compare schedule's time zone for daily scan boundaries.
func WithLocation(location *time.Location) Option {
	return func(s *Store) { s.location = location }
}

// Open applies pending migrations before returning a usable store.
func Open(ctx context.Context, path string, options ...Option) (*Store, error) {
	// Driver configuration applies on every physical connection, including a
	// replacement after cancellation or an idle connection being closed.
	address := url.URL{Scheme: "file", Path: path}
	query := address.Query()
	query.Set("_busy_timeout", strconv.FormatInt(busyWait.Milliseconds(), 10))
	query.Set("_pragma", "foreign_keys(1)")
	address.RawQuery = query.Encode()
	db, err := sql.Open("sqlite", address.String())
	if err != nil {
		return nil, fmt.Errorf("open database: %w", err)
	}
	// SQLite has a single writer. Keep migrations and subsequent work on one connection.
	db.SetMaxOpenConns(1)
	s := &Store{db: db, now: time.Now, location: time.Local, refreshWake: make(chan struct{}, 1)}
	for _, option := range options {
		option(s)
	}
	if err := s.migrate(ctx, migrations); err != nil {
		return nil, errors.Join(err, db.Close())
	}
	if err := s.listMissingTitles(ctx); err != nil {
		return nil, errors.Join(err, db.Close())
	}
	if err := s.syncPlayTimes(ctx); err != nil {
		return nil, errors.Join(err, db.Close())
	}
	var count int
	if err := db.QueryRowContext(ctx, "SELECT (SELECT COUNT(*) FROM connections) + (SELECT COUNT(*) FROM application_secrets)").Scan(&count); err != nil {
		return nil, errors.Join(err, db.Close())
	}
	s.credentials, err = credentialCipher(path, count > 0)
	if err != nil {
		return nil, errors.Join(err, db.Close())
	}
	if !s.freshSchema {
		if err := s.upgradeGroups(ctx); err != nil {
			return nil, errors.Join(err, db.Close())
		}
	}
	return s, nil
}

// Close releases the database connection.
func (s *Store) Close() error { return s.db.Close() }

type migration struct {
	name    string
	version int
}

func (s *Store) migrate(ctx context.Context, source fs.FS) (err error) {
	_, err = s.db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (
		version INTEGER PRIMARY KEY,
		name VARCHAR(255) NOT NULL,
		applied_at TIMESTAMP NOT NULL
	)`)
	if err != nil {
		return fmt.Errorf("create migration ledger: %w", err)
	}
	names, err := fs.Glob(source, "migrations/*.sql")
	if err != nil {
		return fmt.Errorf("list migrations: %w", err)
	}
	pending := make([]migration, 0, len(names))
	versions := make(map[int]string, len(names))
	for _, name := range names {
		prefix, _, _ := strings.Cut(strings.TrimPrefix(name, "migrations/"), "_")
		version, err := strconv.Atoi(prefix)
		if err != nil {
			return fmt.Errorf("read migration version %s: %w", name, err)
		}
		if previous, exists := versions[version]; exists {
			return fmt.Errorf("duplicate migration version %d: %s and %s", version, previous, name)
		}
		versions[version] = name
		pending = append(pending, migration{name: name, version: version})
	}
	slices.SortFunc(pending, func(a, b migration) int {
		return cmp.Compare(a.version, b.version)
	})
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer rollbackConnection(tx, &err)
	if err := tx.QueryRowContext(ctx, "SELECT NOT EXISTS (SELECT 1 FROM schema_migrations)").Scan(&s.freshSchema); err != nil {
		return fmt.Errorf("read migration ledger: %w", err)
	}
	for _, m := range pending {
		if err := s.applyMigration(ctx, tx, source, m); err != nil {
			return fmt.Errorf("apply migration %s: %w", m.name, err)
		}
	}
	return tx.Commit()
}

func (s *Store) applyMigration(ctx context.Context, tx *sql.Tx, source fs.FS, m migration) error {
	var count int
	if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM schema_migrations WHERE version = ?", m.version).Scan(&count); err != nil {
		return err
	}
	if count != 0 {
		return nil
	}
	script, err := fs.ReadFile(source, m.name)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, string(script)); err != nil {
		return err
	}
	if m.version == 55 {
		if err := backfillLibraryIdentities(ctx, tx); err != nil {
			return err
		}
	}
	if m.version == 54 && s.freshSchema {
		if err := s.writeGroups(ctx, tx, GroupSnapshot{}, groups.Defaults(), true); err != nil {
			return err
		}
	}
	if m.version == 52 {
		origin := "existing"
		if s.freshSchema {
			origin = "fresh"
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO install_origin (singleton, origin) VALUES (1, ?)", origin); err != nil {
			return err
		}
	}
	if m.version == 25 {
		if err := migrateLidarrAlbumEvents(ctx, tx); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO schema_migrations (version, name, applied_at) VALUES (?, ?, ?)", m.version, m.name, time.Now().UTC()); err != nil {
		return err
	}
	return nil
}
