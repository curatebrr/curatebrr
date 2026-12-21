// SPDX-License-Identifier: GPL-2.0-or-later

package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
)

// RoleRequester identifies a local account with explicit video permissions.
const RoleRequester UserRole = "requester"

// ErrRequestDenied reports a missing role or grant.
var ErrRequestDenied = errors.New("request permission is disabled")

// ErrUsernameTaken means another local account already has the requested name.
var ErrUsernameTaken = errors.New("username already taken")

// RequestPermissions controls account access and each kind of video independently.
type RequestPermissions struct {
	Enabled    bool `json:"enabled"`
	Movies     bool `json:"movies"`
	TV         bool `json:"tv"`
	AutoMovies bool `json:"autoMovies"`
	AutoTV     bool `json:"autoTV"`
}

// Requester is the owner-visible account and its current request policy.
type Requester struct {
	ID                 string `json:"id"`
	Username           string `json:"username"`
	PermissionRevision int64  `json:"-"`
	RequestPermissions
}

const selectRequester = `SELECT id, username, permission_revision, requester_enabled, request_movies, request_tv,
	auto_movies, auto_tv FROM users WHERE role = ?`

func readRequester(row requestRow) (Requester, error) {
	var account Requester
	err := row.Scan(&account.ID, &account.Username, &account.PermissionRevision, &account.Enabled,
		&account.Movies, &account.TV, &account.AutoMovies, &account.AutoTV)
	if errors.Is(err, sql.ErrNoRows) {
		return Requester{}, ErrUserNotFound
	}
	return account, err
}

// Requester returns a requester even when the account is disabled.
func (s *Store) Requester(ctx context.Context, id string) (Requester, error) {
	return readRequester(s.db.QueryRowContext(ctx, selectRequester+" AND id = ?", RoleRequester, id))
}

// Requesters lists household accounts without their credentials.
func (s *Store) Requesters(ctx context.Context) ([]Requester, error) {
	rows, err := s.db.QueryContext(ctx, selectRequester+" ORDER BY username", RoleRequester)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	accounts := []Requester{}
	for rows.Next() {
		account, err := readRequester(rows)
		if err != nil {
			return nil, err
		}
		accounts = append(accounts, account)
	}
	return accounts, rows.Err()
}

// CreateRequester stores a local requester with a precomputed password hash.
func (s *Store) CreateRequester(ctx context.Context, username, hash string, p RequestPermissions) (string, error) {
	id := rand.Text()
	result, err := s.db.ExecContext(ctx, `INSERT INTO users
		(id, username, password_hash, role, created_at, requester_enabled, request_movies, request_tv, auto_movies, auto_tv)
		VALUES (?,?,?,?,?,?,?,?,?,?) ON CONFLICT(username) DO NOTHING`,
		id, username, hash, RoleRequester, s.now().UTC(), p.Enabled, p.Movies, p.TV, p.AutoMovies, p.AutoTV)
	if err != nil {
		return "", err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return "", err
	}
	if n == 0 {
		return "", ErrUsernameTaken
	}
	return id, nil
}

// SetRequestPermissions changes a requester’s grants without affecting the owner.
func (s *Store) SetRequestPermissions(ctx context.Context, id string, p RequestPermissions) error {
	result, err := s.db.ExecContext(ctx, `UPDATE users SET
		requester_epoch = requester_epoch + CASE WHEN requester_enabled AND NOT ? THEN 1 ELSE 0 END,
		permission_revision = permission_revision + CASE WHEN
			(requester_enabled, request_movies, request_tv, auto_movies, auto_tv) <> (?,?,?,?,?) THEN 1 ELSE 0 END,
		requester_enabled=?, request_movies=?, request_tv=?, auto_movies=?, auto_tv=?
		WHERE id=? AND role=?`, p.Enabled,
		p.Enabled, p.Movies, p.TV, p.AutoMovies, p.AutoTV,
		p.Enabled, p.Movies, p.TV, p.AutoMovies, p.AutoTV, id, RoleRequester)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err == nil && n == 0 {
		return ErrUserNotFound
	}
	return err
}

const requesterGrant = `EXISTS (SELECT 1 FROM users WHERE id=? AND role='requester' AND requester_enabled AND ((?='movie' AND request_movies) OR (?='tv' AND request_tv)))`

// CheckRequestPermission checks current access for one video kind.
func (s *Store) CheckRequestPermission(ctx context.Context, id, kind string) error {
	var allowed bool
	if err := s.db.QueryRowContext(ctx, "SELECT "+requesterGrant, id, kind, kind).Scan(&allowed); err != nil {
		return err
	}
	if !allowed {
		return ErrRequestDenied
	}
	return nil
}
