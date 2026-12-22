// SPDX-License-Identifier: GPL-2.0-or-later

package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

// ActivityEvidence is a current title and one revision-fenced stored observation.
// DecodeErr isolates an unreadable record without losing the other arrivals.
type ActivityEvidence struct {
	Title       ArrTitle
	Observation RefreshConfirmation
	DecodeErr   error
}

// MissingActivityMetadata returns current titles needing one-time metadata hydration
// after an upgrade. Polling performs the upstream reads, never the digest.
func (s *Store) MissingActivityMetadata(ctx context.Context, source Connection) ([]int64, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT t.arr_id FROM arr_titles t JOIN connections c ON c.id=t.connection_id
 WHERE t.connection_id=? AND c.arr_generation=? AND t.removed=0 AND t.files!='[]' AND t.activity_metadata IN ('{}','null') ORDER BY t.arr_id`, source.ID, source.ArrGeneration)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	ids := []int64{}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// ConfirmedActivity reads observations in one indexed query per source, without
// fetching request rows or issuing a query for every title in the library.
func (s *Store) ConfirmedActivity(ctx context.Context, source Connection) ([]ActivityEvidence, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT t.arr_id,t.name,t.external_id,t.files,t.activity_metadata,r.record
 FROM refresh_confirmations r
 JOIN arr_titles t ON t.connection_id=r.connection_id AND t.arr_id=r.title_id AND t.removed=0
 JOIN connections server ON server.id=r.server_id AND server.revision=r.server_revision
 JOIN connections source ON source.id=r.connection_id AND source.arr_generation=?
 WHERE r.connection_id=? AND r.state='confirmed'
 AND (EXISTS (SELECT 1 FROM refresh_targets target WHERE target.connection_id=r.connection_id AND target.folder=r.folder AND target.title_id=r.title_id AND target.revision=r.target_revision)
 OR (r.target_revision='compare' AND NOT EXISTS (SELECT 1 FROM refresh_targets target WHERE target.connection_id=r.connection_id AND target.folder=r.folder AND target.title_id=r.title_id)))
 ORDER BY t.arr_id,r.server_id,r.folder`, source.ArrGeneration, source.ID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	result := []ActivityEvidence{}
	for rows.Next() {
		var evidence ActivityEvidence
		var files, metadata, record string
		if err := rows.Scan(&evidence.Title.ID, &evidence.Title.Name, &evidence.Title.ExternalID, &files, &metadata, &record); err != nil {
			return nil, err
		}
		evidence.DecodeErr = errors.Join(json.Unmarshal([]byte(files), &evidence.Title.Files), json.Unmarshal([]byte(metadata), &evidence.Title.Activity), json.Unmarshal([]byte(record), &evidence.Observation))
		result = append(result, evidence)
	}
	return result, rows.Err()
}

// RequestReference identifies a saved request and its movie, series, artist or release kind.
type RequestReference struct {
	ID   string
	Kind string
}

// OwnerRequests lists an owner's saved requests by creation time and ID, newest first.
func (s *Store) OwnerRequests(ctx context.Context, owner string) ([]RequestReference, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id,kind FROM (
 SELECT id,'movie' AS kind,created_at FROM requests WHERE owner_id=?
 UNION ALL SELECT id,'series' AS kind,created_at FROM series_requests WHERE owner_id=?
 UNION ALL SELECT id,CASE WHEN release_group_id='' THEN 'artist' ELSE 'release' END AS kind,created_at FROM music_requests WHERE owner_id=?
 ) saved ORDER BY created_at DESC,id DESC`, owner, owner, owner)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	result := []RequestReference{}
	for rows.Next() {
		var ref RequestReference
		if err := rows.Scan(&ref.ID, &ref.Kind); err != nil {
			return nil, err
		}
		result = append(result, ref)
	}
	return result, rows.Err()
}

// RequestTime gives request reads one clock in the library compare schedule's time zone.
func (s *Store) RequestTime() time.Time {
	return s.now().In(s.location)
}

// RequestCompareTimes identifies the comparisons backing a request's cached library files.
func (s *Store) RequestCompareTimes(ctx context.Context) (map[string]string, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT server_id, completed_at FROM library_compares")
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	times := make(map[string]string)
	for rows.Next() {
		var id, completed string
		if err := rows.Scan(&id, &completed); err != nil {
			return nil, err
		}
		times[id] = completed
	}
	return times, rows.Err()
}

// RequestTitle returns stored title evidence from the source's current arr generation,
// preferring a title that has not been removed. It returns nil when no title matches.
func (s *Store) RequestTitle(ctx context.Context, source Connection, externalID string) (*ArrTitle, error) {
	var title ArrTitle
	var files string
	err := s.db.QueryRowContext(ctx, `SELECT t.arr_id,t.title_key,t.name,t.path,t.external_id,t.files,t.removed
 FROM arr_titles t JOIN connections c ON c.id=t.connection_id
 WHERE t.connection_id=? AND c.arr_generation=? AND t.external_id=?
 ORDER BY t.removed ASC,t.arr_id DESC LIMIT 1`, source.ID, source.ArrGeneration, externalID).Scan(&title.ID, &title.Key, &title.Name, &title.Path, &title.ExternalID, &files, &title.Removed)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal([]byte(files), &title.Files); err != nil {
		return nil, err
	}
	return &title, nil
}

// RequestConfirmations returns stored title observations whose source generation,
// media-server revision and refresh target still match the current connection state.
func (s *Store) RequestConfirmations(ctx context.Context, source Connection, titleID int64) ([]RefreshConfirmation, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT r.record,r.state FROM refresh_confirmations r
 JOIN connections server ON server.id=r.server_id AND server.revision=r.server_revision
 JOIN connections source ON source.id=r.connection_id AND source.arr_generation=?
 WHERE r.connection_id=? AND r.title_id=?
 AND (EXISTS (SELECT 1 FROM refresh_targets t WHERE t.connection_id=r.connection_id AND t.folder=r.folder AND t.title_id=r.title_id AND t.revision=r.target_revision)
 OR (r.target_revision='compare' AND NOT EXISTS (SELECT 1 FROM refresh_targets t WHERE t.connection_id=r.connection_id AND t.folder=r.folder AND t.title_id=r.title_id)))
 ORDER BY r.server_id,r.folder`, source.ArrGeneration, source.ID, titleID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	result := []RefreshConfirmation{}
	for rows.Next() {
		var data string
		var state ConfirmationState
		if err := rows.Scan(&data, &state); err != nil {
			return nil, err
		}
		var observation RefreshConfirmation
		if err := json.Unmarshal([]byte(data), &observation); err != nil {
			return nil, err
		}
		observation.State = state
		result = append(result, observation)
	}
	return result, rows.Err()
}

// CatalogIdentity distinguishes movie and series IDs from the same provider.
type CatalogIdentity struct {
	ExternalID string
	Series     bool
}

// RequestCatalog holds the exact paths and distinct libraries for a request.
type RequestCatalog struct {
	*LibraryCompare
	Sizes     map[CatalogPath]int64
	Libraries []string
}

// ReadRequestCatalog reads sizes and optional title presence in the same snapshot.
func (s *Store) ReadRequestCatalog(ctx context.Context, server Connection, paths []CatalogPath, identity CatalogIdentity) (_ RequestCatalog, err error) {
	var result RequestCatalog
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return result, err
	}
	defer rollbackConnection(tx, &err)
	result.LibraryCompare, err = libraryCompare(ctx, tx, server.ID)
	if err != nil || result.LibraryCompare == nil || result.ServerRevision != server.Revision {
		return result, err
	}
	result.Sizes = make(map[CatalogPath]int64)
	if err := readCatalogSizes(ctx, tx, server.ID, paths, result.Sizes, true); err != nil {
		return result, err
	}
	if identity.ExternalID != "" {
		rows, err := tx.QueryContext(ctx, `SELECT DISTINCT library_id FROM library_file_identities
 WHERE server_id=? AND series=? AND identity=? ORDER BY library_id`, server.ID, identity.Series, identity.ExternalID)
		if err != nil {
			return result, err
		}
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				return result, errors.Join(err, rows.Close())
			}
			result.Libraries = append(result.Libraries, id)
		}
		if err := errors.Join(rows.Err(), rows.Close()); err != nil {
			return result, err
		}
	}
	return result, tx.Commit()
}
