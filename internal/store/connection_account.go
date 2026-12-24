// SPDX-License-Identifier: GPL-2.0-or-later

package store

import (
	"context"
	"database/sql"
	"errors"
)

// Account is the server profile a Jellyfin or Emby connection last signed in as.
// EveryProfile means the recorder can see other profiles' playback too.
type Account struct {
	Name          string `json:"name"`
	Administrator bool   `json:"administrator"`
	EveryProfile  bool   `json:"everyProfile"`
}

// RecordAccount saves what the current login can see when that has changed.
func (s *Store) RecordAccount(ctx context.Context, c Connection, a Account) error {
	return recordAccount(ctx, s.db, c, a)
}

func recordAccount(ctx context.Context, db interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}, c Connection, a Account) error {
	_, err := db.ExecContext(ctx, `INSERT INTO connection_accounts(connection_id,name,administrator,every_profile)
 SELECT id,?,?,? FROM connections WHERE id=? AND credential_revision=?
 ON CONFLICT(connection_id) DO UPDATE SET name=excluded.name,administrator=excluded.administrator,every_profile=excluded.every_profile
 WHERE connection_accounts.name<>excluded.name OR connection_accounts.administrator<>excluded.administrator OR connection_accounts.every_profile<>excluded.every_profile`,
		a.Name, a.Administrator, a.EveryProfile, c.ID, c.CredentialRevision)
	return err
}

func readConnectionAccount(ctx context.Context, tx *sql.Tx, c *Connection) error {
	if !c.FileRefreshServer() {
		return nil
	}
	var a Account
	err := tx.QueryRowContext(ctx, "SELECT name,administrator,every_profile FROM connection_accounts WHERE connection_id=?", c.ID).Scan(&a.Name, &a.Administrator, &a.EveryProfile)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	c.Account = &a
	return err
}
