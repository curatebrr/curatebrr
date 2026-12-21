// SPDX-License-Identifier: GPL-2.0-or-later

package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"

	"github.com/curatebrr/curatebrr/internal/groups"
)

// RequestTag identifies an existing tag within one arr connection generation.
type RequestTag struct {
	ID    int64  `json:"id"`
	Label string `json:"label"`
}

// RequestRule keeps its destination after connection removal so a match cannot silently fall through.
type RequestRule struct {
	Tags             []RequestTag `json:"tags,omitempty"`
	Choice           string       `json:"choice,omitempty"`
	Name             string       `json:"name"`
	Kind             string       `json:"kind"`
	OriginalLanguage string       `json:"originalLanguage"`
	Anime            *bool        `json:"anime,omitempty"`
	ConnectionID     string       `json:"connectionId"`
	ArrGeneration    int64        `json:"arrGeneration"`
	RequestTarget
}

// RequestRules returns rules in first-match order.
func (s *Store) RequestRules(ctx context.Context) ([]RequestRule, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT name,choice,kind,original_language,anime,connection_id,arr_generation,quality_profile_id,root_folder_path,tags
 FROM request_rules ORDER BY position`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	rules := []RequestRule{}
	for rows.Next() {
		var r RequestRule
		var tags string
		if err := rows.Scan(&r.Name, &r.Choice, &r.Kind, &r.OriginalLanguage, &r.Anime, &r.ConnectionID, &r.ArrGeneration, &r.QualityProfileID, &r.RootFolderPath, &tags); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(tags), &r.Tags); err != nil {
			return nil, err
		}
		rules = append(rules, r)
	}
	return rules, rows.Err()
}

// ErrRuleDestinationChanged rejects a save if a destination changed during validation.
var ErrRuleDestinationChanged = errors.New("request rule destination changed")

// SaveRequestRules replaces the entire order atomically.
func (s *Store) SaveRequestRules(ctx context.Context, rules []RequestRule) (err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() {
		if rollbackErr := tx.Rollback(); rollbackErr != nil && !errors.Is(rollbackErr, sql.ErrTxDone) {
			err = errors.Join(err, rollbackErr)
		}
	}()
	rt, err := s.runtime(ctx, tx)
	if err != nil {
		return err
	}
	if !rt.Option(groups.Requests, groups.Rules) {
		return ErrPaused
	}
	if _, err = tx.ExecContext(ctx, "DELETE FROM request_rules"); err != nil {
		return err
	}
	for i, r := range rules {
		if !rt.Allows(groups.Requests, r.ConnectionID) {
			return ErrRuleDestinationChanged
		}
		tags, err := json.Marshal(r.Tags)
		if err != nil {
			return err
		}
		result, err := tx.ExecContext(ctx, `INSERT INTO request_rules
 (position,name,choice,kind,original_language,anime,connection_id,arr_generation,quality_profile_id,root_folder_path,tags)
 SELECT ?,?,?,?,?,?,id,arr_generation,?,?,? FROM connections WHERE id=? AND arr_generation=?`, i, r.Name, r.Choice, r.Kind, r.OriginalLanguage, r.Anime, r.QualityProfileID, r.RootFolderPath, string(tags), r.ConnectionID, r.ArrGeneration)
		if err != nil {
			return err
		}
		n, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if n != 1 {
			return ErrRuleDestinationChanged
		}
	}
	return tx.Commit()
}

// ManagedRequestTitles returns active external IDs in the source generation without loading file metadata.
func (s *Store) ManagedRequestTitles(ctx context.Context, source Connection, ids []string) (map[string]bool, error) {
	found := make(map[string]bool)
	if len(ids) == 0 {
		return found, nil
	}
	args := []any{source.ID, source.ArrGeneration}
	for _, id := range ids {
		args = append(args, id)
	}
	in := "?" + strings.Repeat(",?", len(ids)-1)
	query := `SELECT t.external_id FROM arr_titles t JOIN connections c ON c.id=t.connection_id WHERE t.connection_id=? AND c.arr_generation=? AND t.removed=0 AND t.external_id IN (` + in + ")" //nolint:gosec // only placeholders are joined.
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		found[id] = true
	}
	return found, rows.Err()
}

// CanRetryVideoAdd reports an accepted request or an add whose outcome is still unknown.
func (s *Store) CanRetryVideoAdd(ctx context.Context, owner string, c Connection, id int64) (bool, error) {
	query := `SELECT EXISTS(SELECT 1 FROM requests WHERE owner_id=? AND connection_id=? AND arr_generation=? AND tmdb_id=? AND (state='accepted' OR action='add'))`
	if c.Kind == "sonarr" {
		query = `SELECT EXISTS(SELECT 1 FROM series_requests WHERE owner_id=? AND connection_id=? AND arr_generation=? AND tvdb_id=? AND (accepted OR action='add'))`
	}
	var found bool
	err := s.db.QueryRowContext(ctx, query, owner, c.ID, c.ArrGeneration, id).Scan(&found)
	return found, err
}
