// SPDX-License-Identifier: GPL-2.0-or-later

package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"time"
)

// HeldRefresh is owed to one media server, independently of other deliveries.
// Folder stays in the arr's path space so mapping and selection are rechecked.
type HeldRefresh struct {
	ServerID    string
	Folder      string
	ActivityAt  time.Time
	Revision    string
	Retry       bool
	CompareOnly bool
	// Captured for a shared delivery only. Never persisted with the hold.
	Receipt      *RefreshReceipt `json:"-"`
	MappedFolder string          `json:"-"`
	RetryReceipt time.Time       `json:"-"`
}

// CoversRetry distinguishes an accepted automatic retry awaiting a pass from
// one that still needs delivery. A zero timestamp is never proof of acceptance.
func (h HeldRefresh) CoversRetry(at time.Time) bool {
	return !at.IsZero() && !h.RetryReceipt.Before(at)
}

// HoldRefresh queues a held folder refresh without requiring pending activity.
func (s *Store) HoldRefresh(ctx context.Context, c Connection, folder string, activity time.Time) (err error) {
	defer func() {
		if err == nil {
			s.NotifyUI()
		}
	}()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer rollbackConnection(tx, &err)
	if err := currentConnection(ctx, tx, c); err != nil {
		return err
	}
	if err := mergeHeldRefresh(ctx, tx, c.ID, folder, activity); err != nil {
		return err
	}
	return tx.Commit()
}

// HoldPendingRefresh merges an observed folder only while its pending activity
// is still current. A late failure cannot revive work a newer request completed.
func (s *Store) HoldPendingRefresh(ctx context.Context, c Connection, pending []PendingRefresh) (err error) {
	defer func() {
		if err == nil {
			s.NotifyUI()
		}
	}()
	if len(pending) == 0 {
		return nil
	}
	folder, activity := pending[0].Folder, pending[0].ActivityAt
	for _, row := range pending {
		if row.Folder != folder {
			return errors.New("held activity must share one folder")
		}
		if row.ActivityAt.After(activity) {
			activity = row.ActivityAt
		}
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer rollbackConnection(tx, &err)
	if err := currentConnection(ctx, tx, c); err != nil {
		return err
	}
	matches, err := s.matchesPending(ctx, tx, folder, pending)
	if err != nil || !matches {
		return err
	}
	var ordinaryHold int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM refresh_held WHERE server_id = ? AND folder = ? AND compare_only = FALSE`, c.ID, folder).Scan(&ordinaryHold); err != nil {
		return err
	}
	if err := mergeHeldRefresh(ctx, tx, c.ID, folder, activity); err != nil {
		return err
	}
	compareOnly := ordinaryHold == 0
	for _, row := range pending {
		compareOnly = compareOnly && row.CompareOnly
	}
	if compareOnly {
		if _, err := tx.ExecContext(ctx, `UPDATE refresh_held SET compare_only = TRUE WHERE server_id = ? AND folder = ?`, c.ID, folder); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func mergeHeldRefresh(ctx context.Context, tx *sql.Tx, serverID, folder string, activity time.Time) error {
	var previous string
	err := tx.QueryRowContext(ctx, "SELECT activity_at FROM refresh_held WHERE server_id = ? AND folder = ?", serverID, folder).Scan(&previous)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if previous != "" {
		date, err := time.Parse(time.RFC3339Nano, previous)
		if err != nil {
			return err
		}
		if date.After(activity) {
			activity = date
		}
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM refresh_held WHERE server_id = ? AND folder = ?", serverID, folder); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO refresh_held (server_id, folder, activity_at, revision) VALUES (?, ?, ?, ?)",
		serverID, folder, activity.UTC().Format(time.RFC3339Nano), rand.Text()); err != nil {
		return err
	}
	return nil
}

// HeldRefreshes lists durable folder deliveries still owed to media servers.
func (s *Store) HeldRefreshes(ctx context.Context) ([]HeldRefresh, error) {
	return s.heldRefreshes(ctx, "")
}

func (s *Store) heldRefreshes(ctx context.Context, where string, args ...any) ([]HeldRefresh, error) {
	query := "SELECT server_id, folder, activity_at, revision, retry, compare_only FROM refresh_held" + where + " ORDER BY folder, server_id" //nolint:gosec // QueueScope binds all values.
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	all := make([]HeldRefresh, 0)
	for rows.Next() {
		var h HeldRefresh
		var date string
		if err := rows.Scan(&h.ServerID, &h.Folder, &date, &h.Revision, &h.Retry, &h.CompareOnly); err != nil {
			return nil, err
		}
		h.ActivityAt, err = time.Parse(time.RFC3339Nano, date)
		if err != nil {
			return nil, err
		}
		all = append(all, h)
	}
	return all, rows.Err()
}

// HeldRefresh reads a single delivery without walking other held folders.
func (s *Store) HeldRefresh(ctx context.Context, serverID, folder string) (*HeldRefresh, error) {
	h := HeldRefresh{ServerID: serverID, Folder: folder}
	var date string
	err := s.db.QueryRowContext(ctx, "SELECT activity_at, revision, retry, compare_only FROM refresh_held WHERE server_id = ? AND folder = ?", serverID, folder).
		Scan(&date, &h.Revision, &h.Retry, &h.CompareOnly)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	h.ActivityAt, err = time.Parse(time.RFC3339Nano, date)
	return &h, err
}

// CompleteHeldRefresh consumes only the claimed hold while both captured
// connection revisions are current in the same transaction.
func (s *Store) CompleteHeldRefresh(ctx context.Context, c Connection, h HeldRefresh) (err error) {
	defer func() {
		if err == nil {
			s.NotifyUI()
		}
	}()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer rollbackConnection(tx, &err)
	if err := currentConnection(ctx, tx, c); err != nil {
		return err
	}
	if err := retireHold(ctx, tx, h); err != nil {
		return err
	}
	return tx.Commit()
}

// ClaimHeldRefresh fences an old observation against newer folder activity and
// another dispatch path consuming the hold. The claimed revision stays durable
// until its HTTP attempt completes, so interruption still survives restart.
func (s *Store) ClaimHeldRefresh(ctx context.Context, h HeldRefresh) (_ *HeldRefresh, err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer rollbackConnection(tx, &err)
	var revision string
	var sent sql.NullString
	var gone sql.NullBool
	err = tx.QueryRowContext(ctx, `SELECT h.revision, r.sent_at, r.gone FROM refresh_held h
        JOIN connections c ON c.id = h.server_id
        LEFT JOIN held_delivery_receipts r ON r.server_id = h.server_id AND r.folder = h.folder AND r.server_revision = c.revision
        WHERE h.server_id = ? AND h.folder = ?`, h.ServerID, h.Folder).Scan(&revision, &sent, &gone)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if revision != h.Revision {
		return nil, nil
	}
	if h.Retry {
		var active int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM refresh_confirmations r
		 JOIN refresh_targets t ON t.connection_id = r.connection_id AND t.folder = r.folder AND t.title_id = r.title_id AND t.revision = r.target_revision
		 JOIN connections c ON c.id = r.server_id AND c.revision = r.server_revision
		 WHERE r.server_id = ? AND r.folder = ? AND r.state = 'retry'`, h.ServerID, h.Folder).Scan(&active); err != nil {
			return nil, err
		}
		if active == 0 {
			if err := retireHold(ctx, tx, h); err != nil {
				return nil, err
			}
			return nil, tx.Commit()
		}
	}
	var pending int
	if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM refresh_pending WHERE folder = ?", h.Folder).Scan(&pending); err != nil {
		return nil, err
	}
	if pending != 0 {
		return nil, nil
	}
	// A claim rotates the fence in place. Only replacement work deletes the
	// row and its receipt, so a second interruption can resume settlement too.
	h.Receipt = nil
	if sent.Valid {
		at, err := time.Parse(time.RFC3339Nano, sent.String)
		if err != nil {
			return nil, err
		}
		h.Receipt = &RefreshReceipt{SentAt: at, Gone: gone.Bool}
	}
	h.Revision = rand.Text()
	if _, err := tx.ExecContext(ctx, "UPDATE refresh_held SET revision = ? WHERE server_id = ? AND folder = ? AND revision = ?", h.Revision, h.ServerID, h.Folder, revision); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return &h, nil
}

func retireHold(ctx context.Context, tx *sql.Tx, h HeldRefresh) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM refresh_files
        WHERE server_id = ? AND folder = ?
        AND NOT EXISTS (SELECT 1 FROM refresh_pending p
            WHERE p.folder = refresh_files.folder AND p.connection_id = refresh_files.connection_id)
        AND EXISTS (SELECT 1 FROM refresh_held h
            WHERE h.server_id = refresh_files.server_id AND h.folder = refresh_files.folder AND h.revision = ?)`, h.ServerID, h.Folder, h.Revision); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, "DELETE FROM refresh_held WHERE server_id = ? AND folder = ? AND revision = ?", h.ServerID, h.Folder, h.Revision)
	return err
}
