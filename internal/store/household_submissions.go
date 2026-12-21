// SPDX-License-Identifier: GPL-2.0-or-later

package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"

	"github.com/curatebrr/curatebrr/internal/groups"
)

// ErrSubmissionConflict means the requester reused an ID for a different request.
var ErrSubmissionConflict = errors.New("submission does not match the original request")

// Submission returns the requester's private decision for a previously delivered ID.
func (s *Store) Submission(ctx context.Context, requester, id string) (Approval, error) {
	return submission(ctx, s.db, requester, id)
}

func submission(ctx context.Context, db requestQueryer, requester, id string) (Approval, error) {
	a, err := readApproval(db.QueryRowContext(ctx, "SELECT "+approvalColumns+` FROM request_approvals
		WHERE requester_id=? AND (submission_id=? OR id=(
			SELECT approval_id FROM household_submission_aliases WHERE requester_id=? AND submission_id=?))`,
		requester, id, requester, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Approval{}, nil
	}
	return a, err
}

// ReplayHousehold checks the original submitted scope, even if a broader approval covered it.
func (s *Store) ReplayHousehold(ctx context.Context, a Approval) (Approval, error) {
	return replayHousehold(ctx, s.db, a)
}

func replayHousehold(ctx context.Context, db requestQueryer, a Approval) (Approval, error) {
	prior, err := submission(ctx, db, a.RequesterID, a.SubmissionID)
	if err != nil || prior.ID == "" {
		return prior, err
	}
	scope := prior.Scope
	if prior.SubmissionID != a.SubmissionID {
		var seasons []byte
		err := db.QueryRowContext(ctx, `SELECT all_seasons,seasons FROM household_submission_aliases
			WHERE requester_id=? AND submission_id=?`, a.RequesterID, a.SubmissionID).Scan(&scope.AllSeasons, &seasons)
		if err != nil {
			return Approval{}, err
		}
		scope.Seasons = nil
		if err := json.Unmarshal(seasons, &scope.Seasons); err != nil {
			return Approval{}, err
		}
	}
	if prior.Kind != a.Kind || prior.ExternalID != a.ExternalID || scope.AllSeasons != a.Scope.AllSeasons || !slices.Equal(scope.Seasons, a.Scope.Seasons) {
		return Approval{}, ErrSubmissionConflict
	}
	return prior, nil
}

// SubmitHousehold binds the delivery ID and creates at most one decision. Only the
// creating caller may apply the automatic policy.
func (s *Store) SubmitHousehold(ctx context.Context, a Approval) (_ Approval, created bool, err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Approval{}, false, err
	}
	defer rollbackConnection(tx, &err)
	var allowed bool
	if err := tx.QueryRowContext(ctx, "SELECT "+requesterGrant, a.RequesterID, a.Kind, a.Kind).Scan(&allowed); err != nil {
		return Approval{}, false, err
	}
	if !allowed || !a.Scope.Household || a.SubmissionID == "" {
		return Approval{}, false, ErrRequestDenied
	}
	prior, err := replayHousehold(ctx, tx, a)
	if err != nil || prior.ID != "" {
		return prior, false, err
	}
	rt, err := s.runtime(ctx, tx)
	if err != nil {
		return Approval{}, false, err
	}
	if !rt.Option(groups.Requests, groups.Household) || !rt.Allows(groups.Requests, a.Scope.Source) {
		return Approval{}, false, ErrRequestDenied
	}
	match, overlap, err := overlappingApproval(ctx, tx, a)
	if err != nil {
		return Approval{}, false, err
	}
	if match.ID != "" {
		seasons, err := json.Marshal(a.Scope.Seasons)
		if err != nil {
			return Approval{}, false, err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO household_submission_aliases
			(requester_id,submission_id,approval_id,all_seasons,seasons) VALUES (?,?,?,?,?)`,
			a.RequesterID, a.SubmissionID, match.ID, a.Scope.AllSeasons, string(seasons))
		if err != nil {
			return Approval{}, false, err
		}
		return match, false, tx.Commit()
	}
	if overlap {
		a.Destination.NeedsReview = true
	}
	saved, err := s.createApproval(ctx, tx, a)
	if err != nil {
		return Approval{}, false, err
	}
	return saved, true, tx.Commit()
}

// ApprovalApplies reports whether a prior decision still covers the current destination.
func (s *Store) ApprovalApplies(ctx context.Context, prior Approval, d ApprovalDestination) (bool, error) {
	return approvalApplies(ctx, s.db, prior, d)
}

func approvalApplies(ctx context.Context, db requestQueryer, prior Approval, d ApprovalDestination) (bool, error) {
	if prior.State == "superseded" {
		return false, nil
	}
	p := prior.Destination
	if p.ConnectionID == "" {
		return true, nil
	}
	if d.ConnectionID == "" {
		if prior.State != "approved" {
			return true, nil
		}
		var current bool
		err := db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM connections WHERE id=? AND arr_generation=?)`, p.ConnectionID, p.Generation).Scan(&current)
		return current, err
	}
	return d.ConnectionID == p.ConnectionID && d.Generation == p.Generation && (prior.State != "approved" || d.Managed), nil
}

func overlappingApproval(ctx context.Context, tx *sql.Tx, a Approval) (Approval, bool, error) {
	rows, err := tx.QueryContext(ctx, "SELECT "+approvalColumns+` FROM request_approvals
		WHERE requester_id=? AND kind=? AND external_id=?
		ORDER BY created_at DESC, id`, a.RequesterID, a.Kind, a.ExternalID)
	if err != nil {
		return Approval{}, false, err
	}
	history, err := readApprovals(rows)
	if err != nil {
		return Approval{}, false, err
	}
	var covered Approval
	var overlap bool
	for _, prior := range history {
		d := a.Destination
		if !prior.UpdatedAt.Before(a.CreatedAt) {
			d.Managed = true
		}
		applies, err := approvalApplies(ctx, tx, prior, d)
		if err != nil {
			return Approval{}, false, err
		}
		want, have := a.Scope, prior.Scope
		if prior.State != "approved" && (a.Kind == "movie" || have.overlaps(want)) {
			overlap = true
		}
		if !applies {
			continue
		}
		if a.Kind == "movie" || want.AllSeasons == have.AllSeasons && slices.Equal(want.Seasons, have.Seasons) {
			return prior, true, nil
		}
		if covered.ID == "" && have.covers(want) {
			covered = prior
		}
	}
	return covered, overlap, nil
}

func (scope ApprovalScope) includesSeason(n int) bool {
	return n > 0 && scope.AllSeasons || slices.Contains(scope.Seasons, n)
}

func (scope ApprovalScope) covers(other ApprovalScope) bool {
	if other.AllSeasons && !scope.AllSeasons {
		return false
	}
	for _, n := range other.Seasons {
		if !scope.includesSeason(n) {
			return false
		}
	}
	return true
}

func (scope ApprovalScope) overlaps(other ApprovalScope) bool {
	return scope.AllSeasons && other.AllSeasons ||
		slices.ContainsFunc(scope.Seasons, other.includesSeason) ||
		slices.ContainsFunc(other.Seasons, scope.includesSeason)
}
