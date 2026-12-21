// SPDX-License-Identifier: GPL-2.0-or-later

package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

func (s *Store) RetryReceipt(ctx context.Context, server Connection, folder string) (time.Time, error) {
	var date string
	err := s.db.QueryRowContext(ctx, "SELECT sent_at FROM refresh_retry_receipts WHERE server_id = ? AND folder = ? AND server_revision = ?", server.ID, folder, server.Revision).Scan(&date)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, nil
	}
	if err != nil {
		return time.Time{}, err
	}
	return time.Parse(time.RFC3339Nano, date)
}

func (s *Store) SaveRetryReceipt(ctx context.Context, server Connection, folder string, sentAt time.Time) (err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer rollbackConnection(tx, &err)
	if err := currentConnection(ctx, tx, server); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM refresh_retry_receipts WHERE server_id = ? AND folder = ?", server.ID, folder); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO refresh_retry_receipts (server_id, folder, server_revision, sent_at) VALUES (?, ?, ?, ?)", server.ID, folder, server.Revision, sentAt.UTC().Format(time.RFC3339Nano)); err != nil {
		return err
	}
	return tx.Commit()
}
