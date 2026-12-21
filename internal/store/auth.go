// SPDX-License-Identifier: GPL-2.0-or-later

package store

import (
	"context"
	"database/sql"
	"errors"
	"sync/atomic"
	"time"
)

// Setup and identity lookup errors.
var (
	ErrSetupClosed  = errors.New("setup already completed")
	ErrUserNotFound = errors.New("user not found")
)

// UserRole is the permission level stored with a local account.
type UserRole string

// RoleOwner grants access to the owner API.
const RoleOwner UserRole = "owner"

// User holds the identity and current credentials used for authentication.
type User struct {
	ID             string
	Username       string
	Role           UserRole
	PasswordHash   string
	APIKeySet      bool
	RequesterEpoch int64
	Permissions    RequestPermissions
}

// IsOwner denies unknown and unset roles.
func (u User) IsOwner() bool { return u.Role == RoleOwner }

// HasUsers reports whether first-run setup has closed.
func (s *Store) HasUsers(ctx context.Context) (bool, error) {
	var exists bool
	err := s.db.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM users)").Scan(&exists)
	return exists, err
}

// CreateOwner atomically creates the first user or returns ErrSetupClosed.
func (s *Store) CreateOwner(ctx context.Context, id, username, passwordHash string) (User, error) {
	result, err := s.db.ExecContext(ctx, `INSERT INTO users (id, username, password_hash, role, created_at)
		SELECT ?, ?, ?, ?, ? WHERE NOT EXISTS (SELECT 1 FROM users)`,
		id, username, passwordHash, RoleOwner, time.Now().UTC())
	if err != nil {
		return User{}, err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return User{}, err
	}
	if count == 0 {
		return User{}, ErrSetupClosed
	}
	return User{ID: id, Username: username, Role: RoleOwner, PasswordHash: passwordHash}, nil
}

const selectUser = `SELECT u.id, u.username, u.role, u.password_hash, u.api_key_hash IS NOT NULL,
	u.requester_epoch, u.requester_enabled, u.request_movies, u.request_tv, u.auto_movies, u.auto_tv FROM users u`

// UserByUsername looks up a local account for password sign-in.
func (s *Store) UserByUsername(ctx context.Context, username string) (User, error) {
	return readUser(s.db.QueryRowContext(ctx, selectUser+" WHERE u.username = ?", username))
}

// UserByID resolves the account stored in a session.
func (s *Store) UserByID(ctx context.Context, id string) (User, error) {
	return readUser(s.db.QueryRowContext(ctx, selectUser+" WHERE u.id = ?", id))
}

// UserByAPIKeyHash resolves an integration key to its current account.
func (s *Store) UserByAPIKeyHash(ctx context.Context, hash string) (User, error) {
	return readUser(s.db.QueryRowContext(ctx, selectUser+" WHERE u.api_key_hash = ?", hash))
}

func readUser(row *sql.Row) (User, error) {
	var user User
	err := row.Scan(&user.ID, &user.Username, &user.Role, &user.PasswordHash, &user.APIKeySet,
		&user.RequesterEpoch, &user.Permissions.Enabled, &user.Permissions.Movies, &user.Permissions.TV,
		&user.Permissions.AutoMovies, &user.Permissions.AutoTV)
	if errors.Is(err, sql.ErrNoRows) {
		return User{}, ErrUserNotFound
	}
	return user, err
}

// RotateAPIKey replaces the account's previous key hash.
func (s *Store) RotateAPIKey(ctx context.Context, userID, hash string) error {
	result, err := s.db.ExecContext(ctx, "UPDATE users SET api_key_hash = ? WHERE id = ?", hash, userID)
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if count == 0 {
		return ErrUserNotFound
	}
	return nil
}

// Delete implements scs.Store.
func (s *Store) Delete(token string) error {
	return s.DeleteCtx(context.Background(), token)
}

// DeleteCtx invalidates a session.
func (s *Store) DeleteCtx(ctx context.Context, token string) error {
	_, err := s.db.ExecContext(ctx, "DELETE FROM sessions WHERE token = ?", token)
	return err
}

type loadedSessionKey struct{}

// TrackSession lets scs update the session it loaded, but prevents a late
// response from inserting it again after a concurrent logout or token renewal.
func TrackSession(ctx context.Context) context.Context {
	return context.WithValue(ctx, loadedSessionKey{}, new(atomic.Pointer[string]))
}

// Find implements scs.Store.
func (s *Store) Find(token string) ([]byte, bool, error) {
	return s.FindCtx(context.Background(), token)
}

// FindCtx returns session data only for an unexpired token.
func (s *Store) FindCtx(ctx context.Context, token string) ([]byte, bool, error) {
	if loaded, ok := ctx.Value(loadedSessionKey{}).(*atomic.Pointer[string]); ok {
		loaded.CompareAndSwap(nil, &token)
	}
	var data []byte
	err := s.db.QueryRowContext(ctx, "SELECT data FROM sessions WHERE token = ? AND expires_at > ?", token, time.Now().Unix()).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	return data, err == nil, err
}

// Commit implements scs.Store.
func (s *Store) Commit(token string, data []byte, expiry time.Time) error {
	return s.CommitCtx(context.Background(), token, data, expiry)
}

// CommitCtx saves the session and prunes expired sessions in one transaction.
func (s *Store) CommitCtx(ctx context.Context, token string, data []byte, expiry time.Time) (err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() {
		if rollbackErr := tx.Rollback(); rollbackErr != nil && !errors.Is(rollbackErr, sql.ErrTxDone) {
			err = errors.Join(err, rollbackErr)
		}
	}()
	if _, err := tx.ExecContext(ctx, "DELETE FROM sessions WHERE expires_at <= ?", time.Now().Unix()); err != nil {
		return err
	}
	result, err := tx.ExecContext(ctx, "UPDATE sessions SET data = ?, expires_at = ? WHERE token = ?", data, expiry.UTC().Unix(), token)
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if count == 0 {
		if loaded, ok := ctx.Value(loadedSessionKey{}).(*atomic.Pointer[string]); ok {
			if original := loaded.Load(); original != nil && *original == token {
				return errors.New("session no longer active")
			}
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO sessions (token, data, expires_at) VALUES (?, ?, ?)", token, data, expiry.UTC().Unix()); err != nil {
			return err
		}
	}
	return tx.Commit()
}
