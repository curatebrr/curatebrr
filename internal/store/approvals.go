// SPDX-License-Identifier: GPL-2.0-or-later

package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"

	"github.com/curatebrr/curatebrr/internal/groups"
)

// ErrApprovalChanged asks the owner to reload a stale revision or destination.
var ErrApprovalChanged = errors.New("request approval changed")

const approvalColumns = `id, requester_id, kind, external_id, scope, edits, destination, state, revision,
	COALESCE(decided_by, ''), reason, request_id, created_at, updated_at, COALESCE(submission_id,''), automatic`

func readApproval(row requestRow) (Approval, error) {
	var a Approval
	var scope, edits, destination []byte
	err := row.Scan(&a.ID, &a.RequesterID, &a.Kind, &a.ExternalID, &scope, &edits, &destination,
		&a.State, &a.Revision, &a.DecidedBy, &a.Reason, &a.RequestID, &a.CreatedAt, &a.UpdatedAt, &a.SubmissionID, &a.Automatic)
	if err != nil {
		return Approval{}, err
	}
	if err := json.Unmarshal(scope, &a.Scope); err != nil {
		return Approval{}, err
	}
	if err := json.Unmarshal(edits, &a.Edits); err != nil {
		return Approval{}, err
	}
	if err := json.Unmarshal(destination, &a.Destination); err != nil {
		return Approval{}, err
	}
	return a, nil
}

func approvalReviewJSON(a Approval) (string, string, error) {
	edits, err := json.Marshal(a.Edits)
	if err != nil {
		return "", "", err
	}
	destination, err := json.Marshal(a.Destination)
	return string(edits), string(destination), err
}

// CreateApproval records a pending request only while the requester has permission for its kind.
func (s *Store) CreateApproval(ctx context.Context, a Approval) (Approval, error) {
	return s.createApproval(ctx, s.db, a)
}

func (s *Store) createApproval(ctx context.Context, db requestQueryer, a Approval) (Approval, error) {
	scope, err := json.Marshal(a.Scope)
	if err != nil {
		return Approval{}, err
	}
	edits, destination, err := approvalReviewJSON(a)
	if err != nil {
		return Approval{}, err
	}
	now := s.now().UTC()
	created, err := readApproval(db.QueryRowContext(ctx, `INSERT INTO request_approvals
		(id, requester_id, kind, external_id, scope, edits, destination, state, revision, reason, request_id, created_at, updated_at, submission_id)
		SELECT ?, ?, ?, ?, ?, ?, ?, 'pending', 1, '', '', ?, ?, NULLIF(?,'') WHERE `+requesterGrant+`
		ON CONFLICT(requester_id, submission_id) DO NOTHING RETURNING `+approvalColumns, rand.Text(), a.RequesterID, a.Kind, a.ExternalID, string(scope), edits, destination,
		now, now, a.SubmissionID, a.RequesterID, a.Kind, a.Kind))
	if errors.Is(err, sql.ErrNoRows) {
		return Approval{}, ErrRequestDenied
	}
	return created, err
}

// Approval reads one request and its saved review.
func (s *Store) Approval(ctx context.Context, id string) (Approval, error) {
	return readApproval(s.db.QueryRowContext(ctx, "SELECT "+approvalColumns+" FROM request_approvals WHERE id=?", id))
}

// Approvals returns one requester's history, or the owner's open queue for an empty requester.
func (s *Store) Approvals(ctx context.Context, requester string) ([]Approval, error) {
	const base = "SELECT " + approvalColumns + " FROM request_approvals WHERE "
	const order = " ORDER BY created_at DESC, id DESC"
	var rows *sql.Rows
	var err error
	if requester == "" {
		rows, err = s.db.QueryContext(ctx, base+"state IN ('pending','approving','reconfirm')"+order)
	} else {
		rows, err = s.db.QueryContext(ctx, base+"requester_id=?"+order, requester)
	}
	if err != nil {
		return nil, err
	}
	return readApprovals(rows)
}

func readApprovals(rows *sql.Rows) ([]Approval, error) {
	defer func() { _ = rows.Close() }()
	approvals := []Approval{}
	for rows.Next() {
		a, err := readApproval(rows)
		if err != nil {
			return nil, err
		}
		approvals = append(approvals, a)
	}
	return approvals, rows.Err()
}

// ReviewApproval saves an owner's edits, keeping dispatched work on its original server.
func (s *Store) ReviewApproval(ctx context.Context, owner string, a Approval) (Approval, error) {
	return s.updatePendingApproval(ctx, owner, a, "pending", "", false)
}

// ClaimApproval reserves the reviewed revision for submission.
func (s *Store) ClaimApproval(ctx context.Context, owner string, a Approval, reason string) (Approval, error) {
	return s.updatePendingApproval(ctx, owner, a, "approving", reason, false)
}

// ClaimAutomaticApproval applies the owner's current policy only at submission.
func (s *Store) ClaimAutomaticApproval(ctx context.Context, owner string, a Approval) (Approval, error) {
	if a.Revision != 1 || a.State != "pending" || a.SubmissionID == "" || a.Destination.NeedsReview {
		return Approval{}, ErrApprovalChanged
	}
	return s.updatePendingApproval(ctx, owner, a, "approving", "Automatic approval", true)
}

// DeclineApproval closes a pending request even if its requester has since lost permission.
func (s *Store) DeclineApproval(ctx context.Context, owner string, a Approval, reason string) (Approval, error) {
	return s.updatePendingApproval(ctx, owner, a, "declined", reason, false)
}

func (s *Store) updatePendingApproval(ctx context.Context, owner string, a Approval, state, reason string, automatic bool) (_ Approval, err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Approval{}, err
	}
	defer rollbackConnection(tx, &err)
	rt, err := s.runtime(ctx, tx)
	if err != nil {
		return Approval{}, err
	}
	if !rt.Option(groups.Requests, groups.Household) || state != "declined" && !rt.Allows(groups.Requests, a.Destination.ConnectionID) {
		return Approval{}, ErrRequestDenied
	}
	var isOwner bool
	if err := tx.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM users WHERE id=? AND role=?)", owner, RoleOwner).Scan(&isOwner); err != nil {
		return Approval{}, err
	}
	if !isOwner {
		return Approval{}, ErrRequestDenied
	}

	const update = `, revision=revision+1, updated_at=? WHERE id=? AND revision=? AND state=? RETURNING ` + approvalColumns
	from := "pending"
	if state == "approving" && a.State == "reconfirm" {
		from = "reconfirm"
	}
	var row *sql.Row
	if state == "pending" {
		edits, destination, err := approvalReviewJSON(a)
		if err != nil {
			return Approval{}, err
		}
		if a.State == "approving" || a.State == "reconfirm" {
			prior, err := readApproval(tx.QueryRowContext(ctx, "SELECT "+approvalColumns+" FROM request_approvals WHERE id=?", a.ID))
			if err != nil {
				return Approval{}, err
			}
			if prior.Destination.RequestTarget != a.Destination.RequestTarget || prior.Destination.MinimumAvailability != a.Destination.MinimumAvailability {
				sent, err := approvalActionStarted(ctx, tx, prior, "add")
				if err != nil {
					return Approval{}, err
				}
				if sent {
					return Approval{}, ErrApprovalChanged
				}
			}
			row = tx.QueryRowContext(ctx, `UPDATE request_approvals SET state='reconfirm',edits=?,destination=?,revision=revision+1,updated_at=?
  WHERE id=? AND revision=? AND state=? AND EXISTS (
   SELECT 1 FROM approval_actions WHERE approval_id=? AND connection_id=? AND arr_generation=?
  ) RETURNING `+approvalColumns, edits, destination, s.now().UTC(), a.ID, a.Revision, a.State, a.ID, a.Destination.ConnectionID, a.Destination.Generation)
		} else {
			row = tx.QueryRowContext(ctx, "UPDATE request_approvals SET edits=?, destination=?"+update,
				edits, destination, s.now().UTC(), a.ID, a.Revision, from)
		}
	} else {
		row = tx.QueryRowContext(ctx, "UPDATE request_approvals SET state=?, decided_by=?, reason=?, automatic=?"+update,
			state, owner, reason, automatic, s.now().UTC(), a.ID, a.Revision, from)
	}
	updated, err := readApproval(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Approval{}, ErrApprovalChanged
	}
	if err != nil {
		return Approval{}, err
	}
	if state == "approving" {
		if err := checkApprovalClaim(ctx, tx, updated, a.Destination); err != nil {
			return Approval{}, err
		}
	}
	if err := tx.Commit(); err != nil {
		return Approval{}, err
	}
	return updated, nil
}

func checkApprovalClaim(ctx context.Context, tx *sql.Tx, saved Approval, reviewed ApprovalDestination) error {
	var allowed, current bool
	err := tx.QueryRowContext(ctx, "SELECT "+requesterGrant+`, EXISTS (
		SELECT 1 FROM connections WHERE id=? AND arr_generation=?
		AND ((?='movie' AND kind='radarr') OR (?='tv' AND kind='sonarr')))`,
		saved.RequesterID, saved.Kind, saved.Kind, saved.Destination.ConnectionID, saved.Destination.Generation, saved.Kind, saved.Kind).
		Scan(&allowed, &current)
	if err != nil {
		return err
	}
	if !allowed {
		return ErrRequestDenied
	}
	if saved.Automatic {
		if err := checkAutomaticPolicy(ctx, tx, saved); err != nil {
			return err
		}
		if err := checkOtherDispatches(ctx, tx, saved, nil); err != nil {
			return err
		}
	}
	if !current || saved.Destination.ConnectionID != reviewed.ConnectionID || saved.Destination.Generation != reviewed.Generation {
		return ErrApprovalChanged
	}
	return nil
}

// FinishMovieApproval commits a Radarr receipt with the owner's decision.
func (s *Store) FinishMovieApproval(ctx context.Context, a Approval, record MovieRequest) (Approval, error) {
	return s.finishApproval(ctx, a, record.ID, func(tx *sql.Tx, finished Approval) error {
		saved, err := s.saveMovieRequest(ctx, tx, record)
		if err != nil {
			return err
		}
		if saved.State != "accepted" || finished.Kind != "movie" || !finished.matchesRequest(saved.OwnerID, saved.TMDBID, saved.ConnectionID, saved.ArrGeneration) {
			return ErrApprovalChanged
		}
		return nil
	})
}

// FinishSeriesApproval publishes the Sonarr polling scope and its decision together.
func (s *Store) FinishSeriesApproval(ctx context.Context, a Approval, record SeriesRequest) (Approval, error) {
	return s.finishApproval(ctx, a, record.ID, func(tx *sql.Tx, finished Approval) error {
		saved, err := s.saveSeriesRequest(ctx, tx, record)
		if err != nil {
			return err
		}
		if !saved.Accepted || saved.State != "accepted" || finished.Kind != "tv" || !finished.matchesRequest(saved.OwnerID, saved.TVDBID, saved.ConnectionID, saved.ArrGeneration) {
			return ErrApprovalChanged
		}
		return nil
	})
}

func (a Approval) matchesRequest(owner string, externalID int64, connection string, generation int64) bool {
	return owner == a.RequesterID && externalID == a.ExternalID && connection == a.Destination.ConnectionID && generation == a.Destination.Generation
}

func (s *Store) finishApproval(ctx context.Context, a Approval, requestID string, save func(*sql.Tx, Approval) error) (_ Approval, err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Approval{}, err
	}
	defer rollbackConnection(tx, &err)
	finished, err := readApproval(tx.QueryRowContext(ctx, `UPDATE request_approvals
  SET state='approved', request_id=?, revision=revision+1, updated_at=?
  WHERE id=? AND revision=? AND state='approving' AND EXISTS (SELECT 1 FROM users WHERE id=decided_by AND role='owner')
  RETURNING `+approvalColumns, requestID, s.now().UTC(), a.ID, a.Revision))
	if errors.Is(err, sql.ErrNoRows) {
		return Approval{}, ErrApprovalChanged
	}
	if err != nil {
		return Approval{}, err
	}
	if err := checkApprovalClaim(ctx, tx, finished, a.Destination); err != nil {
		return Approval{}, err
	}
	if err := save(tx, finished); err != nil {
		return Approval{}, err
	}
	if err := tx.Commit(); err != nil {
		return Approval{}, err
	}
	return finished, nil
}

func (s *Store) supersedeDispatchedApprovals(ctx context.Context, tx *sql.Tx, connection string) error {
	_, err := tx.ExecContext(ctx, `UPDATE request_approvals
 SET state='superseded',revision=revision+1,updated_at=?
 WHERE state IN ('approving','reconfirm') AND id IN (
  SELECT approval_id FROM approval_actions WHERE connection_id=?
 )`, s.now().UTC(), connection)
	return err
}
