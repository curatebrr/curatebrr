// SPDX-License-Identifier: GPL-2.0-or-later

package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// RefreshWork identifies the rows observed before a single physical refresh.
// A new import can also cover an older hold for the same destination.
type RefreshWork struct {
	Pending []PendingRefresh
	Held    *HeldRefresh
}

// RefreshReceipt lets an interrupted worker finish bookkeeping without HTTP.
type RefreshReceipt struct {
	SentAt time.Time
	Gone   bool
}

func (w RefreshWork) record(ctx context.Context, tx *sql.Tx, server Connection, at time.Time, gone bool) error {
	sent := at.UTC().Format(time.RFC3339Nano)
	for _, row := range w.Pending {
		// A paused import resets the quiet deadline but carries this
		// destination's obligation. Only the same obligation earns credit.
		current, err := scanPending(tx.QueryRowContext(ctx, pendingSelect+" WHERE connection_id=? AND folder=?", row.ConnectionID, row.Folder))
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return err
		}
		rev := current.destinationRevision(server.ID)
		if rev == "" {
			continue
		}
		if rev != row.destinationRevision(server.ID) {
			if err := current.creditAlbums(ctx, tx, server.ID, row); err != nil {
				return err
			}
			continue
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO pending_delivery_receipts
            (connection_id, folder, server_id, server_revision, sent_at, gone)
            SELECT connection_id, folder, ?, ?, ?, ? FROM refresh_pending
            WHERE connection_id = ? AND folder = ? AND revision = ?
            ON CONFLICT (connection_id, folder, server_id) DO UPDATE SET
            server_revision = excluded.server_revision, sent_at = excluded.sent_at, gone = excluded.gone`,
			server.ID, server.Revision, sent, gone, row.ConnectionID, row.Folder, current.Revision); err != nil {
			return err
		}
	}
	if h := w.Held; h != nil {
		_, err := tx.ExecContext(ctx, `INSERT INTO held_delivery_receipts
            (server_id, folder, server_revision, sent_at, gone)
            SELECT server_id, folder, ?, ?, ? FROM refresh_held
            WHERE server_id = ? AND folder = ? AND revision = ?
            ON CONFLICT (server_id, folder) DO UPDATE SET
            server_revision = excluded.server_revision, sent_at = excluded.sent_at, gone = excluded.gone`,
			server.Revision, sent, gone, server.ID, h.Folder, h.Revision)
		return err
	}
	return nil
}

// PendingReceipt requires coverage of every remaining source at this destination.
func (s *Store) PendingReceipt(ctx context.Context, server Connection, pending []PendingRefresh) (*RefreshReceipt, error) {
	var receipt RefreshReceipt
	for _, row := range pending {
		var sent string
		err := s.db.QueryRowContext(ctx, `SELECT r.sent_at, r.gone FROM pending_delivery_receipts r
            JOIN refresh_pending p ON p.connection_id = r.connection_id AND p.folder = r.folder
            WHERE r.connection_id = ? AND r.folder = ? AND r.server_id = ?
            AND r.server_revision = ? AND p.revision = ?`,
			row.ConnectionID, row.Folder, server.ID, server.Revision, row.Revision).Scan(&sent, &receipt.Gone)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		receipt.SentAt, err = time.Parse(time.RFC3339Nano, sent)
		if err != nil {
			return nil, err
		}
	}
	if receipt.SentAt.IsZero() {
		return nil, nil
	}
	return &receipt, nil
}
