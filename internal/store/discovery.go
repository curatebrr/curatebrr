// SPDX-License-Identifier: GPL-2.0-or-later

package store

import (
	"context"
	"database/sql"
	"errors"
)

// SaveTMDBKey provisions the application credential outside the browser UI.
func (s *Store) SaveTMDBKey(ctx context.Context, key string) error {
	value := s.credentials.Seal(nil, nil, []byte(key), []byte("application:tmdb")) //nolint:gosec // NewGCMWithRandomNonce generates the nonce internally.
	_, err := s.db.ExecContext(ctx, `INSERT INTO application_secrets(name,value) VALUES ('tmdb',?) ON CONFLICT(name) DO UPDATE SET value=excluded.value`, value)
	return err
}

// DeleteTMDBKey revokes the application credential when configuration removes it.
func (s *Store) DeleteTMDBKey(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM application_secrets WHERE name='tmdb'`)
	return err
}

// TMDBKey reads the encrypted application credential; it is never an API response.
func (s *Store) TMDBKey(ctx context.Context) (string, error) {
	var value []byte
	err := s.db.QueryRowContext(ctx, `SELECT value FROM application_secrets WHERE name='tmdb'`).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return s.openConnectionValue(value, "application:tmdb")
}
