// SPDX-License-Identifier: GPL-2.0-or-later

package store

import (
	"context"
	"database/sql"
	"errors"

	"github.com/curatebrr/curatebrr/internal/groups"
)

// HouseholdSource identifies the lookup instance independently of destination rules.
type HouseholdSource struct {
	ConnectionID string `json:"connectionId"`
	Generation   int64  `json:"arrGeneration"`
}

// HouseholdSources preserves stale selections so a removed server cannot silently redirect requests.
func (s *Store) HouseholdSources(ctx context.Context) (map[string]HouseholdSource, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT kind,connection_id,arr_generation FROM household_sources")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make(map[string]HouseholdSource)
	for rows.Next() {
		var kind string
		var source HouseholdSource
		if err := rows.Scan(&kind, &source.ConnectionID, &source.Generation); err != nil {
			return nil, err
		}
		result[kind] = source
	}
	return result, rows.Err()
}

// SaveHouseholdSource validates the exact instance selected by the owner, or clears the selection.
func (s *Store) SaveHouseholdSource(ctx context.Context, kind string, source HouseholdSource) error {
	if kind != "movie" && kind != "tv" {
		return ErrRuleDestinationChanged
	}
	rt, err := s.Runtime(ctx)
	if err != nil {
		return err
	}
	if !rt.Option(groups.Requests, groups.Household) || source.ConnectionID != "" && !rt.Allows(groups.Requests, source.ConnectionID) {
		return ErrRuleDestinationChanged
	}
	if source.ConnectionID == "" {
		_, err := s.db.ExecContext(ctx, "DELETE FROM household_sources WHERE kind=?", kind)
		return err
	}
	result, err := s.db.ExecContext(ctx, `INSERT INTO household_sources(kind,connection_id,arr_generation)
 SELECT ?,id,arr_generation FROM connections WHERE id=? AND arr_generation=?
 AND kind=CASE WHEN ?='movie' THEN 'radarr' ELSE 'sonarr' END
 ON CONFLICT(kind) DO UPDATE SET connection_id=excluded.connection_id,arr_generation=excluded.arr_generation`,
		kind, source.ConnectionID, source.Generation, kind)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err == nil && n != 1 {
		return ErrRuleDestinationChanged
	}
	return err
}

// HouseholdSource resolves an explicit default or the only configured instance of this kind.
func (s *Store) HouseholdSource(ctx context.Context, kind string) (HouseholdSource, error) {
	var source HouseholdSource
	rt, err := s.Runtime(ctx)
	if err != nil {
		return source, err
	}
	if !rt.Option(groups.Requests, groups.Household) {
		return source, ErrRuleDestinationChanged
	}
	err = s.db.QueryRowContext(ctx, `SELECT MIN(c.id),MIN(c.arr_generation) FROM connections c
 LEFT JOIN household_sources h ON h.kind=?
 WHERE ((?='movie' AND c.kind='radarr') OR (?='tv' AND c.kind='sonarr'))
 AND (NOT ? OR (c.use_requests AND NOT c.paused))
 AND (h.kind IS NULL OR (h.connection_id=c.id AND h.arr_generation=c.arr_generation))
 HAVING count(*)=1`, kind, kind, kind, rt.Chosen).Scan(&source.ConnectionID, &source.Generation)
	if errors.Is(err, sql.ErrNoRows) {
		return source, ErrRuleDestinationChanged
	}
	return source, err
}

const automaticPolicy = `EXISTS (SELECT 1 FROM users WHERE id=? AND role='requester'
 AND requester_enabled AND permission_revision=?
 AND ((?='movie' AND request_movies AND auto_movies) OR (?='tv' AND request_tv AND auto_tv)))`

// AutomaticApprover identifies the owner whose policy can approve a new request.
func (s *Store) AutomaticApprover(ctx context.Context, a Approval) (string, error) {
	var owner string
	err := s.db.QueryRowContext(ctx, "SELECT id FROM users WHERE role='owner' AND "+automaticPolicy,
		a.RequesterID, a.Scope.PermissionRevision, a.Kind, a.Kind).Scan(&owner)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return owner, err
}

func checkAutomaticPolicy(ctx context.Context, tx *sql.Tx, a Approval) error {
	var allowed bool
	err := tx.QueryRowContext(ctx, "SELECT "+automaticPolicy,
		a.RequesterID, a.Scope.PermissionRevision, a.Kind, a.Kind).Scan(&allowed)
	if err != nil {
		return err
	}
	if !allowed || !a.Scope.Household || a.SubmissionID == "" || a.Destination.NeedsReview {
		return ErrRequestDenied
	}
	return nil
}
