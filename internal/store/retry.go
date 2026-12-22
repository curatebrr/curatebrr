// SPDX-License-Identifier: GPL-2.0-or-later

package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// RetryReceipt returns the last acceptance time for this mapped folder and server revision.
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

// SaveRetryReceipt records an accepted retry before the held worker completes.
func (s *Store) SaveRetryReceipt(ctx context.Context, server Connection, folder string, sentAt time.Time) (err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer rollbackConnection(tx, &err)
	if err := currentConnection(ctx, tx, server); err != nil {
		return err
	}
	if err := saveRetryReceipt(ctx, tx, server, folder, sentAt); err != nil {
		return err
	}
	return tx.Commit()
}

func saveRetryReceipt(ctx context.Context, tx *sql.Tx, server Connection, folder string, sentAt time.Time) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO refresh_retry_receipts (server_id, folder, server_revision, sent_at)
	 VALUES (?, ?, ?, ?) ON CONFLICT(server_id, folder) DO UPDATE SET server_revision = excluded.server_revision, sent_at = excluded.sent_at`,
		server.ID, folder, server.Revision, sentAt.UTC().Format(time.RFC3339Nano))
	return err
}
