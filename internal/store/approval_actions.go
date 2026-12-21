// SPDX-License-Identifier: GPL-2.0-or-later

package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/curatebrr/curatebrr/internal/groups"
)

// ErrActionUncertain means a prior dispatch still needs upstream evidence.
var ErrActionUncertain = errors.New("waiting for confirmation of an earlier request action")

const actionKey = "connection_id=? AND arr_generation=? AND kind=? AND external_id=? AND action=?"

// ReservedAdd records the seasons included in an add, before any future seasons appeared.
type ReservedAdd struct {
	ConnectionID string
	Generation   int64
	Seasons      []int
}

// ApprovalAdd finds an overlapping add for this title on the reviewed server.
func (s *Store) ApprovalAdd(ctx context.Context, a Approval) (*ReservedAdd, error) {
	d := a.Destination
	var seasons []byte
	err := s.db.QueryRowContext(ctx, "SELECT add_seasons FROM approval_actions WHERE "+actionKey+`
  AND NOT EXISTS (SELECT 1 FROM request_approvals prior
    WHERE prior.id=approval_actions.approval_id AND prior.state='approved' AND prior.updated_at < ?)`,
		d.ConnectionID, d.Generation, a.Kind, a.ExternalID, "add", a.CreatedAt.UTC()).Scan(&seasons)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	add := &ReservedAdd{ConnectionID: d.ConnectionID, Generation: d.Generation}
	if err := json.Unmarshal(seasons, &add.Seasons); err != nil {
		return nil, err
	}
	return add, nil
}

// ReserveApprovalActions reserves every effect of a single upstream write together.
func (s *Store) ReserveApprovalActions(ctx context.Context, a Approval, actions []string, seasons []int) (_ bool, err error) {
	if len(actions) == 0 {
		return false, ErrRequestDenied
	}
	snapshot, err := json.Marshal(seasons)
	if err != nil {
		return false, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer rollbackConnection(tx, &err)
	rt, err := s.runtime(ctx, tx)
	if err != nil {
		return false, err
	}
	if !rt.Option(groups.Requests, groups.Household) || !rt.Allows(groups.Requests, a.Destination.ConnectionID) {
		return false, ErrRequestDenied
	}
	if a.Automatic {
		if err := checkAutomaticPolicy(ctx, tx, a); err != nil {
			return false, err
		}
	}
	if err := checkOtherDispatches(ctx, tx, a, actions); err != nil {
		return false, err
	}
	for _, action := range actions {
		send, err := reserveApprovalAction(ctx, tx, a, action, string(snapshot))
		if err != nil || !send {
			return false, err
		}
	}
	return true, tx.Commit()
}

func checkOtherDispatches(ctx context.Context, tx *sql.Tx, a Approval, actions []string) error {
	rows, err := tx.QueryContext(ctx, `SELECT prior.id, prior.scope, act.action
		FROM approval_actions act JOIN request_approvals prior ON prior.id=act.approval_id
		WHERE act.connection_id=? AND act.arr_generation=? AND act.kind=? AND act.external_id=?
		AND prior.id<>? AND prior.state IN ('approving','reconfirm')`,
		a.Destination.ConnectionID, a.Destination.Generation, a.Kind, a.ExternalID, a.ID)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id, action string
		var data []byte
		if err := rows.Scan(&id, &data, &action); err != nil {
			return err
		}
		var scope ApprovalScope
		if err := json.Unmarshal(data, &scope); err != nil {
			return err
		}
		if a.Kind == "movie" || scope.overlaps(a.Scope) || slices.Contains(actions, a.ID+strings.TrimPrefix(action, id)) {
			return ErrActionUncertain
		}
	}
	return rows.Err()
}

func reserveApprovalAction(ctx context.Context, tx *sql.Tx, a Approval, action, snapshot string) (bool, error) {
	d := a.Destination
	result, err := tx.ExecContext(ctx, `INSERT INTO approval_actions(connection_id,arr_generation,kind,external_id,action,approval_id,add_seasons)
 SELECT ?,?,kind,external_id,?,id,? FROM request_approvals
 WHERE id=? AND state='approving' AND revision=? AND `+requesterGrant+`
 AND EXISTS (SELECT 1 FROM users WHERE id=decided_by AND role='owner')
 AND EXISTS (SELECT 1 FROM connections WHERE id=? AND arr_generation=?)
 ON CONFLICT(connection_id,arr_generation,kind,external_id,action)
 DO UPDATE SET previous_add_id=approval_actions.approval_id, previous_add_seasons=approval_actions.add_seasons,
  approval_id=excluded.approval_id, add_seasons=excluded.add_seasons, completed=FALSE
 WHERE excluded.action='add' AND EXISTS (
  SELECT 1 FROM request_approvals prior JOIN request_approvals incoming ON incoming.id=excluded.approval_id
  WHERE prior.id=approval_actions.approval_id AND prior.state='approved' AND prior.updated_at < incoming.created_at
 )`, d.ConnectionID, d.Generation, action, snapshot, a.ID, a.Revision, a.RequesterID, a.Kind, a.Kind, d.ConnectionID, d.Generation)
	if err != nil {
		return false, err
	}
	n, err := result.RowsAffected()
	if err != nil || n == 1 {
		return n == 1, err
	}
	var done bool
	err = tx.QueryRowContext(ctx, "SELECT completed FROM approval_actions WHERE "+actionKey, d.ConnectionID, d.Generation, a.Kind, a.ExternalID, action).Scan(&done)
	if errors.Is(err, sql.ErrNoRows) {
		return false, ErrRequestDenied
	}
	if err != nil {
		return false, err
	}
	if !done || action == "add" {
		return false, ErrActionUncertain
	}
	return false, nil
}

// CompletedApprovalActions returns confirmed writes for this approval on its original destination.
func (s *Store) CompletedApprovalActions(ctx context.Context, a Approval) (map[string]bool, error) {
	d := a.Destination
	rows, err := s.db.QueryContext(ctx, `SELECT action FROM approval_actions
 WHERE connection_id=? AND arr_generation=? AND kind=? AND external_id=? AND approval_id=? AND completed`,
		d.ConnectionID, d.Generation, a.Kind, a.ExternalID, a.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	done := make(map[string]bool)
	for rows.Next() {
		var action string
		if err := rows.Scan(&action); err != nil {
			return nil, err
		}
		done[action] = true
	}
	return done, rows.Err()
}

// ApprovalActionStarted includes dispatches whose response was lost.
func (s *Store) ApprovalActionStarted(ctx context.Context, a Approval, action string) (bool, error) {
	return approvalActionStarted(ctx, s.db, a, action)
}

func approvalActionStarted(ctx context.Context, q requestQueryer, a Approval, action string) (bool, error) {
	d := a.Destination
	var started bool
	err := q.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM approval_actions WHERE "+actionKey+" AND approval_id=?)",
		d.ConnectionID, d.Generation, a.Kind, a.ExternalID, action, a.ID).Scan(&started)
	return started, err
}

// RecordApprovalActions records success or releases a definitively rejected write.
func (s *Store) RecordApprovalActions(ctx context.Context, a Approval, actions []string, rejected bool) (err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer rollbackConnection(tx, &err)
	for _, action := range actions {
		if err := recordApprovalAction(ctx, tx, a, action, rejected); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func recordApprovalAction(ctx context.Context, tx *sql.Tx, a Approval, action string, rejected bool) error {
	args := []any{a.Destination.ConnectionID, a.Destination.Generation, a.Kind, a.ExternalID, action, a.ID}
	const match = actionKey + " AND approval_id=?"
	query := "UPDATE approval_actions SET completed=TRUE,previous_add_id=NULL,previous_add_seasons=NULL WHERE " + match
	if rejected {
		if action == "add" {
			_, err := tx.ExecContext(ctx, "UPDATE approval_actions SET approval_id=previous_add_id,add_seasons=previous_add_seasons,previous_add_id=NULL,previous_add_seasons=NULL,completed=TRUE WHERE "+match+" AND previous_add_id IS NOT NULL", args...)
			if err != nil {
				return err
			}
		}
		query = "DELETE FROM approval_actions WHERE " + match + " AND previous_add_id IS NULL"
	}
	_, err := tx.ExecContext(ctx, query, args...)
	return err
}

// ReleaseUnsentApproval returns a failed claim to review only when no action could have taken effect.
func (s *Store) ReleaseUnsentApproval(ctx context.Context, a Approval) (Approval, error) {
	updated, err := readApproval(s.db.QueryRowContext(ctx, `UPDATE request_approvals SET state='pending', decided_by=NULL, automatic=FALSE, reason='', revision=revision+1,updated_at=?
 WHERE id=? AND revision=? AND state='approving' AND NOT EXISTS (SELECT 1 FROM approval_actions WHERE approval_id=?)
 RETURNING `+approvalColumns, s.now().UTC(), a.ID, a.Revision, a.ID))
	if errors.Is(err, sql.ErrNoRows) {
		return a, nil
	}
	return updated, err
}
