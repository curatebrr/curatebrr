// SPDX-License-Identifier: GPL-2.0-or-later

package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"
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
	return confirmedActivity(ctx, s.db, source)
}

// ConfirmedActivity returns revision-fenced observations from this snapshot.
func (r *RequestSnapshot) ConfirmedActivity(ctx context.Context, source Connection) ([]ActivityEvidence, error) {
	return confirmedActivity(ctx, r.tx, source)
}

func confirmedActivity(ctx context.Context, db queryer, source Connection) ([]ActivityEvidence, error) {
	rows, err := db.QueryContext(ctx, `SELECT t.arr_id,t.name,t.external_id,t.files,t.activity_metadata,r.record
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
func (s *Store) RequestConfirmations(ctx context.Context, source Connection, titleID int64) (_ []RefreshConfirmation, err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer rollbackConnection(tx, &err)
	item := &RequestVideo{}
	err = readRequestObservations(ctx, tx, source, map[int64]*RequestVideo{titleID: item})
	if err != nil {
		return nil, err
	}
	if item.DecodeErr != nil {
		return nil, item.DecodeErr
	}
	return item.Observations, tx.Commit()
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
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return RequestCatalog{}, err
	}
	defer rollbackConnection(tx, &err)
	snapshot := RequestSnapshot{tx: tx}
	var identities []CatalogIdentity
	if identity.ExternalID != "" {
		identities = []CatalogIdentity{identity}
	}
	batch, err := snapshot.Catalog(ctx, server, paths, identities)
	if err != nil {
		return RequestCatalog{}, err
	}
	return RequestCatalog{batch.LibraryCompare, batch.Sizes, batch.Libraries[identity]}, tx.Commit()
}

// RequestSnapshot is valid only during ReadRequests. Return before doing network I/O.
type RequestSnapshot struct {
	tx          *sql.Tx
	Runtime     Runtime
	Connections []Connection
}

// ReadRequests pins settings, connections and local evidence to one transaction.
func (s *Store) ReadRequests(ctx context.Context, read func(*RequestSnapshot) error) (err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer rollbackConnection(tx, &err)
	snapshot := RequestSnapshot{tx: tx}
	snapshot.Runtime, err = s.runtime(ctx, tx)
	if err != nil {
		return err
	}
	snapshot.Connections, err = s.connections(ctx, tx)
	if err != nil {
		return err
	}
	if err = read(&snapshot); err != nil {
		return err
	}
	return tx.Commit()
}

// RequestFilter selects a saved video by request ID or saved requests by title. Zero includes all kinds.
type RequestFilter struct {
	ArtistMbid string
	RequestID  string
	ID         int64
	Series     bool
}

func (f RequestFilter) match(owner string, series bool) (string, []any, bool) {
	if f.ArtistMbid != "" {
		return "", nil, false
	}
	if f.RequestID != "" {
		return " WHERE owner_id=? AND id=?", []any{owner, f.RequestID}, true
	}
	if f.ID == 0 {
		return " WHERE owner_id=?", []any{owner}, true
	}
	if series != f.Series {
		return "", nil, false
	}
	if series {
		return " WHERE owner_id=? AND tvdb_id=?", []any{owner, f.ID}, true
	}
	return " WHERE owner_id=? AND tmdb_id=?", []any{owner, f.ID}, true
}

// SavedRequest contains one typed owner record or its decoding error.
type SavedRequest struct {
	ID        string
	CreatedAt time.Time
	Movie     *MovieRequest
	Series    *SeriesRequest
	Music     *MusicRequest
	DecodeErr error
}

// SavedRequests returns matching owner records in descending creation and ID order.
func (r *RequestSnapshot) SavedRequests(ctx context.Context, owner string, filter RequestFilter) ([]SavedRequest, error) {
	var result []SavedRequest
	if where, args, ok := filter.match(owner, false); ok {
		err := groupRows(ctx, r.tx, "SELECT "+requestColumns+" FROM requests"+where, func(rows *sql.Rows) error {
			m, err := readMovieRequest(rows)
			result = append(result, SavedRequest{ID: m.ID, CreatedAt: m.CreatedAt, Movie: &m, DecodeErr: err})
			return nil
		}, args...)
		if err != nil {
			return nil, err
		}
	}
	if where, args, ok := filter.match(owner, true); ok {
		err := groupRows(ctx, r.tx, "SELECT "+seriesRequestColumns+" FROM series_requests"+where, func(rows *sql.Rows) error {
			v, err := readSeriesRequest(rows)
			result = append(result, SavedRequest{ID: v.ID, CreatedAt: v.CreatedAt, Series: &v, DecodeErr: err})
			return nil
		}, args...)
		if err != nil {
			return nil, err
		}
	}
	if filter == (RequestFilter{}) || filter.ArtistMbid != "" {
		where, args := " WHERE owner_id=?", []any{owner}
		if filter.ArtistMbid != "" {
			where += " AND lower(artist_mbid)=lower(?)"
			args = append(args, filter.ArtistMbid)
		}
		err := groupRows(ctx, r.tx, "SELECT "+musicRequestColumns+" FROM music_requests"+where, func(rows *sql.Rows) error {
			m, err := readMusicRequest(rows)
			result = append(result, SavedRequest{ID: m.ID, CreatedAt: m.CreatedAt, Music: &m, DecodeErr: err})
			return nil
		}, args...)
		if err != nil {
			return nil, err
		}
	}
	slices.SortFunc(result, func(a, b SavedRequest) int {
		if order := b.CreatedAt.Compare(a.CreatedAt); order != 0 {
			return order
		}
		return strings.Compare(b.ID, a.ID)
	})
	return result, nil
}

// CatalogBatch indexes sizes by library and path, and libraries by title identity.
type CatalogBatch struct {
	*LibraryCompare
	Sizes     map[CatalogPath]int64
	Libraries map[CatalogIdentity][]string
}

// Catalog reads only requested paths and identities for the selected server revision.
func (r *RequestSnapshot) Catalog(ctx context.Context, server Connection, paths []CatalogPath, identities []CatalogIdentity) (CatalogBatch, error) {
	var result CatalogBatch
	snapshot, err := libraryCompare(ctx, r.tx, server.ID)
	if err != nil || snapshot == nil || snapshot.ServerRevision != server.Revision {
		return result, err
	}
	result.LibraryCompare = snapshot
	result.Sizes = make(map[CatalogPath]int64, len(paths))
	if err := readCatalogSizes(ctx, r.tx, server.ID, paths, result.Sizes, true); err != nil {
		return result, err
	}
	result.Libraries = make(map[CatalogIdentity][]string)
	for chunk := range slices.Chunk(identities, 400) {
		args := make([]any, 0, len(chunk)*2+1)
		for _, key := range chunk {
			args = append(args, key.Series, key.ExternalID)
		}
		err := groupRows(ctx, r.tx, `WITH wanted(series,identity) AS (VALUES `+keyPairs(len(chunk))+`)
 SELECT DISTINCT f.series,f.identity,f.library_id FROM wanted w CROSS JOIN library_file_identities f
 WHERE f.server_id=? AND f.series=w.series AND f.identity=w.identity ORDER BY f.library_id`, func(rows *sql.Rows) error {
			var key CatalogIdentity
			var id string
			if err := rows.Scan(&key.Series, &key.ExternalID, &id); err != nil {
				return err
			}
			result.Libraries[key] = append(result.Libraries[key], id)
			return nil
		}, append(args, server.ID)...)
		if err != nil {
			return result, err
		}
	}
	return result, nil
}

// RequestVideo groups a current Arr title with its retained history and observations.
type RequestVideo struct {
	Title        *ArrTitle
	Observations []RefreshConfirmation
	Events       []ArrEvent
	DecodeErr    error
}

// Videos reads a source by external identity, using saved Arr IDs for history when a title is absent.
func (r *RequestSnapshot) Videos(ctx context.Context, source Connection, requested map[string]int64, confirm bool) (map[string]*RequestVideo, error) {
	result, err := r.videoTitles(ctx, source, requested)
	if err != nil {
		return nil, err
	}
	byID := make(map[int64][]*RequestVideo)
	current := make(map[int64]*RequestVideo)
	var history []any
	for identity, item := range result {
		id := requested[identity]
		if item.Title != nil {
			id = item.Title.ID
			current[id] = item
		}
		if _, seen := byID[id]; !seen {
			history = append(history, id)
		}
		byID[id] = append(byID[id], item)
	}
	if confirm {
		if err := readRequestObservations(ctx, r.tx, source, current); err != nil {
			return nil, err
		}
	}
	for chunk := range slices.Chunk(history, 400) {
		err := groupRows(ctx, r.tx, `SELECT title_id,event_type,occurred_at,payload FROM arr_events
 WHERE connection_id=? AND title_id IN (`+strings.Repeat("?,", len(chunk)-1)+`?) ORDER BY occurred_at,event_key`, func(rows *sql.Rows) error {
			var event ArrEvent
			var at string
			var payload []byte
			if err := rows.Scan(&event.TitleID, &event.Type, &at, &payload); err != nil {
				return err
			}
			var err error
			event.Date, err = time.Parse(time.RFC3339Nano, at)
			if err != nil {
				return err
			}
			event.Payload = payload
			for _, item := range byID[event.TitleID] {
				item.Events = append(item.Events, event)
			}
			return nil
		}, append([]any{source.ID}, chunk...)...)
		if err != nil {
			return nil, err
		}
	}
	return result, nil
}

func (r *RequestSnapshot) videoTitles(ctx context.Context, source Connection, requested map[string]int64) (map[string]*RequestVideo, error) {
	result := make(map[string]*RequestVideo, len(requested))
	ids := make([]string, 0, len(requested))
	for identity := range requested {
		ids = append(ids, identity)
		result[identity] = &RequestVideo{}
	}
	for chunk := range slices.Chunk(ids, 400) {
		args := []any{source.ID, source.ArrGeneration}
		for _, identity := range chunk {
			args = append(args, identity)
		}
		err := groupRows(ctx, r.tx, `SELECT t.arr_id,t.title_key,t.name,t.path,t.external_id,t.files,t.removed
 FROM arr_titles t JOIN connections c ON c.id=t.connection_id
 WHERE t.connection_id=? AND c.arr_generation=? AND t.external_id IN (`+strings.Repeat("?,", len(chunk)-1)+`?)
 ORDER BY t.removed ASC,t.arr_id DESC`, func(rows *sql.Rows) error {
			var title ArrTitle
			var files []byte
			if err := rows.Scan(&title.ID, &title.Key, &title.Name, &title.Path, &title.ExternalID, &files, &title.Removed); err != nil {
				return err
			}
			item := result[title.ExternalID]
			if item.Title == nil {
				item.Title = &title
				item.DecodeErr = json.Unmarshal(files, &title.Files)
			}
			return nil
		}, args...)
		if err != nil {
			return nil, err
		}
	}
	return result, nil
}

func readRequestObservations(ctx context.Context, tx *sql.Tx, source Connection, items map[int64]*RequestVideo) error {
	current := make([]any, 0, len(items))
	for id := range items {
		current = append(current, id)
	}
	for chunk := range slices.Chunk(current, 400) {
		err := groupRows(ctx, tx, `SELECT r.title_id,r.record,r.state FROM refresh_confirmations r
 JOIN connections server ON server.id=r.server_id AND server.revision=r.server_revision
 JOIN connections source ON source.id=r.connection_id AND source.arr_generation=?
 WHERE r.connection_id=? AND r.title_id IN (`+strings.Repeat("?,", len(chunk)-1)+`?)
 AND (EXISTS (SELECT 1 FROM refresh_targets t WHERE t.connection_id=r.connection_id AND t.folder=r.folder AND t.title_id=r.title_id AND t.revision=r.target_revision)
 OR (r.target_revision='compare' AND NOT EXISTS (SELECT 1 FROM refresh_targets t WHERE t.connection_id=r.connection_id AND t.folder=r.folder AND t.title_id=r.title_id)))
 ORDER BY r.server_id,r.folder`, func(rows *sql.Rows) error {
			var id int64
			var data []byte
			var state ConfirmationState
			if err := rows.Scan(&id, &data, &state); err != nil {
				return err
			}
			var row RefreshConfirmation
			err := json.Unmarshal(data, &row)
			row.State = state
			item := items[id]
			if err != nil {
				item.DecodeErr = err
			} else {
				item.Observations = append(item.Observations, row)
			}
			return nil
		}, append([]any{source.ArrGeneration, source.ID}, chunk...)...)
		if err != nil {
			return err
		}
	}
	return nil
}
