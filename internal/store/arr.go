// SPDX-License-Identifier: GPL-2.0-or-later

package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/curatebrr/curatebrr/internal/evidence"
	"github.com/curatebrr/curatebrr/internal/groups"
)

// ErrArrPollStale rejects a snapshot taken before its source changed.
var ErrArrPollStale = errors.New("arr poll snapshot is stale")

// ArrFile identifies a current file by its arr path and size.
type ArrFile = evidence.File

// ArrTitle is the arr's current title inventory and retained activity metadata.
type ArrTitle struct {
	Activity   *ArrTitleActivity
	ID         int64
	Key        string
	Name       string
	Path       string
	ExternalID string
	// PosterURL is the arr's remote TMDB or TVDB poster; empty when it offered none.
	PosterURL string
	Files     []ArrFile
	Removed   bool // Observed arr removal; media-server confirmation is separate.
	// FilesUnavailable marks an unreadable live title, never an empty inventory.
	// It is transient: callers preserve stored state and exclude the title.
	FilesUnavailable bool `json:"-"`
}

// ArrTitleActivity retains native navigation and episode file seasons from arr polling.
type ArrTitleActivity struct {
	Hydrated bool          `json:"hydrated,omitempty"`
	Slug     string        `json:"slug,omitempty"`
	Episodes []EpisodeFile `json:"episodeFiles,omitempty"`
}

// EpisodeFile is a current Sonarr episode file with the season and name its
// episodefile read reported.
type EpisodeFile struct {
	ArrFile
	Season int    `json:"season"`
	Name   string `json:"name"`
}

// ArrEvent retains an arr history or webhook event.
type ArrEvent struct {
	Key       string
	HistoryID int64
	TitleID   int64
	TitleKey  string
	Type      string
	Date      time.Time
	Payload   json.RawMessage
	Backfill  bool
}

// ArrBackfill is immutable initial-library summary data. History is retained
// for older imports; current-library imports do not read historical events.
type ArrBackfill struct {
	CompletedAt time.Time
	History     int64
	Titles      int64
	Files       int64
}

// ArrHasHistoryID reports whether the current source already ingested a history ID.
func (s *Store) ArrHasHistoryID(ctx context.Context, id string, historyID int64) (bool, error) {
	var count int
	err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM arr_history_ids WHERE connection_id = ? AND history_id = ?", id, historyID).Scan(&count)
	return count != 0, err
}

// ArrCursor returns the source's incremental cursor and whether backfill completed.
func (s *Store) ArrCursor(ctx context.Context, id string) (time.Time, bool, error) {
	var date string
	err := s.db.QueryRowContext(ctx, "SELECT cursor FROM arr_progress WHERE connection_id = ?", id).Scan(&date)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, false, nil
	}
	if err != nil {
		return time.Time{}, false, err
	}
	cursor, err := time.Parse(time.RFC3339Nano, date)
	return cursor, true, err
}

// ArrBackfill returns the source's initial import summary.
func (s *Store) ArrBackfill(ctx context.Context, id string) (ArrBackfill, error) {
	var result ArrBackfill
	var date string
	err := s.db.QueryRowContext(ctx, "SELECT backfilled_at, history_count, title_count, file_count FROM arr_progress WHERE connection_id = ?", id).
		Scan(&date, &result.History, &result.Titles, &result.Files)
	if err != nil {
		return result, err
	}
	result.CompletedAt, err = time.Parse(time.RFC3339Nano, date)
	return result, err
}

// ArrEvents returns retained source events in occurrence order.
func (s *Store) ArrEvents(ctx context.Context, id string) ([]ArrEvent, error) {
	return s.arrEvents(ctx, `SELECT event_key, history_id, title_id, title_key, event_type, occurred_at, payload, backfill
		FROM arr_events WHERE connection_id = ? ORDER BY occurred_at, event_key`, id)
}

// ArrTitleEvents returns one title's retained source events in occurrence order.
func (s *Store) ArrTitleEvents(ctx context.Context, id, titleKey string) ([]ArrEvent, error) {
	return s.arrEvents(ctx, `SELECT event_key, history_id, title_id, title_key, event_type, occurred_at, payload, backfill
		FROM arr_events WHERE connection_id = ? AND title_key = ? ORDER BY occurred_at, event_key`, id, titleKey)
}

// ArtistEvents reads imports, renames and deletions for one Lidarr artist.
func (s *Store) ArtistEvents(ctx context.Context, source, artist string) ([]ArrEvent, error) {
	return s.arrEvents(ctx, `SELECT event_key,history_id,title_id,title_key,event_type,occurred_at,payload,backfill
 FROM arr_events WHERE connection_id=? AND json_valid(payload)
 AND lower(trim(json_extract(lower(payload),'$.artist.mbid'),char(9,10,11,12,13,32)))=?
 ORDER BY occurred_at,event_key`, source, strings.ToLower(artist))
}

// ActivityTitleName looks up the first named title for a recorded Arr path.
func (s *Store) ActivityTitleName(ctx context.Context, source, key string) (string, error) {
	var name string
	err := s.db.QueryRowContext(ctx, `SELECT name FROM arr_titles WHERE connection_id=? AND title_key=? AND name<>'' ORDER BY arr_id LIMIT 1`, source, key).Scan(&name)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return name, err
}

// ActivityEvent carries the current title label and link without the file inventory.
type ActivityEvent struct {
	ArrEvent
	Name, ExternalID string
}

// ActivityEvents reads the event types shown on Activity in occurrence order.
func (s *Store) ActivityEvents(ctx context.Context, source string, types []string) ([]ActivityEvent, error) {
	if len(types) == 0 {
		return nil, nil
	}
	args := make([]any, 1, len(types)+1)
	args[0] = source
	for _, kind := range types {
		args = append(args, kind)
	}
	//nolint:gosec // Only placeholders are joined.
	query := `SELECT e.event_key,e.history_id,e.title_id,e.title_key,e.event_type,e.occurred_at,e.payload,e.backfill,
 COALESCE(t.name,''),COALESCE(t.external_id,'') FROM arr_events e LEFT JOIN arr_titles t
 ON t.connection_id=e.connection_id AND t.arr_id=e.title_id AND t.name<>''
 WHERE e.connection_id=? AND e.event_type IN ` + inList(len(types)) + ` ORDER BY e.occurred_at,e.event_key`
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var events []ActivityEvent
	for rows.Next() {
		var event ActivityEvent
		if err := scanEvent(rows, &event.ArrEvent, &event.Name, &event.ExternalID); err != nil {
			return nil, err
		}
		events = append(events, event)
	}
	return events, rows.Err()
}

func scanEvent(rows *sql.Rows, event *ArrEvent, extra ...any) error {
	var date, payload string
	fields := make([]any, 0, 8+len(extra))
	fields = append(fields, &event.Key, &event.HistoryID, &event.TitleID, &event.TitleKey, &event.Type, &date, &payload, &event.Backfill)
	if err := rows.Scan(append(fields, extra...)...); err != nil {
		return err
	}
	var err error
	event.Date, err = time.Parse(time.RFC3339Nano, date)
	event.Payload = json.RawMessage(payload)
	return err
}

func (s *Store) arrEvents(ctx context.Context, query string, args ...any) ([]ArrEvent, error) {
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	all := make([]ArrEvent, 0)
	for rows.Next() {
		var event ArrEvent
		if err := scanEvent(rows, &event); err != nil {
			return nil, err
		}
		all = append(all, event)
	}
	return all, rows.Err()
}

// ArrTitles returns the source's stored file inventory in native title ID order.
func (s *Store) ArrTitles(ctx context.Context, id string) ([]ArrTitle, error) {
	return arrTitles(ctx, s.db, id)
}

func arrTitles(ctx context.Context, db rowsReader, id string) ([]ArrTitle, error) {
	rows, err := db.QueryContext(ctx, `SELECT arr_id, title_key, name, path, external_id, files, removed
		FROM arr_titles WHERE connection_id = ? ORDER BY arr_id`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	all := make([]ArrTitle, 0)
	for rows.Next() {
		var title ArrTitle
		var files string
		if err := rows.Scan(&title.ID, &title.Key, &title.Name, &title.Path, &title.ExternalID, &files, &title.Removed); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(files), &title.Files); err != nil {
			return nil, err
		}
		all = append(all, title)
	}
	return all, rows.Err()
}

func (r RuntimeHistory) trigger(id string, at time.Time) bool {
	return r.Allows(groups.Refreshes, id) && !at.Before(r.Since(groups.Refreshes, id))
}

// InventoryDue reports whether both consumers stopped since the last snapshot.
func (s *Store) InventoryDue(ctx context.Context, id string) (bool, error) {
	var due bool
	err := s.db.QueryRowContext(ctx, "SELECT inventory_due FROM arr_progress WHERE connection_id=?", id).Scan(&due)
	return due, err
}

// RestoreInventory refreshes stored titles without synthesizing events or
// moving the incremental cursor. Late history still goes through trigger.
func (s *Store) RestoreInventory(ctx context.Context, source Connection, titles []ArrTitle, observed RuntimeHistory) error {
	return s.saveArrPoll(ctx, source, time.Time{}, nil, titles, false, &observed)
}

// SaveArrPoll commits current files and progress together with any incremental
// history. An interrupted initial import is retried without sending refreshes.
func (s *Store) SaveArrPoll(ctx context.Context, source Connection, cursor time.Time, events []ArrEvent, titles []ArrTitle, backfill bool) error {
	return s.saveArrPoll(ctx, source, cursor, events, titles, backfill, nil)
}

func (s *Store) saveArrPoll(ctx context.Context, source Connection, cursor time.Time, events []ArrEvent, titles []ArrTitle, backfill bool, restore *RuntimeHistory) (err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer rollbackConnection(tx, &err)
	id := source.ID
	rt, err := s.runtimeHistory(ctx, tx)
	if err != nil {
		return err
	}
	if !rt.Allows(groups.Refreshes, id) && !rt.Allows(groups.Requests, id) {
		return nil
	}
	// Check inside the write transaction so replacement and commit cannot race.
	// A generation also fences A-to-B-to-A edits, unlike a URL comparison.
	var generation, removalRevision int64
	var credentialRevision string
	if err := tx.QueryRowContext(ctx, "SELECT arr_generation, arr_removal_revision, credential_revision FROM connections WHERE id = ?", id).Scan(&generation, &removalRevision, &credentialRevision); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrArrPollStale
		}
		return err
	}
	if generation != source.ArrGeneration || removalRevision != source.ArrRemovalRevision || credentialRevision != source.CredentialRevision {
		return ErrArrPollStale
	}
	snapshot, err := arrTitlesForSnapshot(ctx, tx, id, titles)
	if err != nil {
		return err
	}
	due := false
	if restore != nil {
		for _, g := range []groups.Group{groups.Requests, groups.Refreshes} {
			if rt.Revisions[g] != restore.Revisions[g] || !rt.Since(g, id).Equal(restore.Since(g, id)) {
				return ErrArrPollStale
			}
		}
		before, err := arrTitles(ctx, tx, id)
		if err != nil {
			return err
		}
		if (CompareSource{Before: before, Titles: titles}).emptied() {
			// A list without files proves no removal, so read it again next time.
			snapshot, due = nil, true
		} else if _, err := tx.ExecContext(ctx, "UPDATE arr_titles SET removed=TRUE WHERE connection_id=?", id); err != nil {
			// Retain identities for existing pending work, including removals.
			return err
		}
	}
	if backfill {
		if _, err := tx.ExecContext(ctx, "DELETE FROM arr_titles WHERE connection_id = ? AND removed = 0", id); err != nil {
			return err
		}
	}
	unavailable := make(map[int64]bool)
	for _, title := range titles {
		if title.FilesUnavailable {
			unavailable[title.ID] = true
		}
	}
	for _, event := range events {
		if backfill {
			event.Backfill = true
		}
		if err := s.insertArrEvent(ctx, tx, rt, source, event, !unavailable[event.TitleID] && rt.trigger(id, event.Date)); err != nil {
			return err
		}
	}
	for _, title := range snapshot {
		if err := saveArrTitle(ctx, tx, id, title); err != nil {
			return err
		}
	}
	switch {
	case backfill:
		var historyCount int64
		if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM arr_history_ids WHERE connection_id = ?", id).Scan(&historyCount); err != nil {
			return err
		}
		titleCount, files := 0, 0
		for _, title := range snapshot {
			if !title.Removed {
				titleCount++
				files += len(title.Files)
			}
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO arr_progress (connection_id, cursor, backfilled_at, history_count, title_count, file_count)
			VALUES (?, ?, ?, ?, ?, ?)`, id, cursor.UTC().Format(time.RFC3339Nano), cursor.UTC().Format(time.RFC3339Nano), historyCount, titleCount, files)
	case restore != nil:
		_, err = tx.ExecContext(ctx, "UPDATE arr_progress SET inventory_due=? WHERE connection_id=?", due, id)
	default:
		_, err = tx.ExecContext(ctx, "UPDATE arr_progress SET cursor = ? WHERE connection_id = ?", cursor.UTC().Format(time.RFC3339Nano), id)
	}
	if err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.signalRefresh()
	return nil
}

func (s *Store) insertArrEvent(ctx context.Context, tx *sql.Tx, rt RuntimeHistory, source Connection, event ArrEvent, queue bool) error {
	id := source.ID
	if event.HistoryID != 0 {
		var count int
		if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM arr_history_ids WHERE connection_id = ? AND history_id = ?", id, event.HistoryID).Scan(&count); err != nil {
			return err
		}
		if count != 0 {
			return nil
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO arr_history_ids (connection_id, history_id) VALUES (?, ?)", id, event.HistoryID); err != nil {
			return err
		}
	}
	// Log identities are independent of arr history IDs. Replacing a source
	// starts new deduplication while preserving every old log row.
	if err := writeArrEvent(ctx, tx, id, rand.Text(), event); err != nil {
		return err
	}
	if queue {
		return s.queueArrEvent(ctx, tx, rt, source, event)
	}
	return nil
}

func writeArrEvent(ctx context.Context, tx *sql.Tx, id, key string, event ArrEvent) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO arr_events (connection_id, event_key, history_id, title_id, title_key, event_type, occurred_at, payload, backfill)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		id, key, event.HistoryID, event.TitleID, event.TitleKey, event.Type, event.Date.UTC().Format(time.RFC3339Nano), string(event.Payload), event.Backfill)
	return err
}

// SaveArrWebhook retains the title-delete exception independently of history.
// The webhook is a poll nudge for every other event type.
func (s *Store) SaveArrWebhook(ctx context.Context, source Connection, event ArrEvent, title ArrTitle) (err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer rollbackConnection(tx, &err)
	id := source.ID
	var generation int64
	if err := tx.QueryRowContext(ctx, "SELECT arr_generation FROM connections WHERE id = ?", id).Scan(&generation); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrArrPollStale
		}
		return err
	}
	if generation != source.ArrGeneration {
		return ErrArrPollStale
	}
	rt, err := s.runtimeHistory(ctx, tx)
	if err != nil {
		return err
	}
	if !rt.Allows(groups.Refreshes, id) && !rt.Allows(groups.Requests, id) {
		return nil
	}
	if err := s.insertArrEvent(ctx, tx, rt, source, event, rt.trigger(id, event.Date)); err != nil {
		return err
	}
	if err := saveArrTitle(ctx, tx, id, title); err != nil {
		return err
	}
	// Invalidate older poll snapshots without rejecting other delete webhooks
	// authenticated against this source. Their removal revisions may differ.
	if _, err := tx.ExecContext(ctx, "UPDATE connections SET arr_removal_revision = arr_removal_revision + 1 WHERE id = ?", id); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.signalRefresh()
	return nil
}

func saveArrTitle(ctx context.Context, tx *sql.Tx, id string, title ArrTitle) error {
	if title.FilesUnavailable {
		return nil
	}
	if title.Removed {
		// Preserve the known identity and folder for later removal confirmation.
		result, err := tx.ExecContext(ctx, "UPDATE arr_titles SET removed = 1, files = '[]' WHERE connection_id = ? AND arr_id = ?", id, title.ID)
		if err != nil {
			return err
		}
		count, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if count != 0 {
			return nil
		}
		title.Files = []ArrFile{}
	}
	files, err := json.Marshal(title.Files)
	if err != nil {
		return err
	}
	metadata, err := json.Marshal(title.Activity)
	if err != nil {
		return err
	}
	// A read without images, such as a webhook, keeps the poster the last library read saw.
	poster := sql.NullString{String: title.PosterURL, Valid: title.PosterURL != ""}
	_, err = tx.ExecContext(ctx, `INSERT INTO arr_titles (connection_id, arr_id, title_key, name, path, external_id, files, removed, activity_metadata, poster_url)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
 ON CONFLICT(connection_id,arr_id) DO UPDATE SET title_key=excluded.title_key,name=excluded.name,path=excluded.path,external_id=excluded.external_id,files=excluded.files,removed=excluded.removed,
 activity_metadata=CASE WHEN excluded.activity_metadata='null' THEN arr_titles.activity_metadata ELSE excluded.activity_metadata END,
 poster_url=COALESCE(excluded.poster_url, arr_titles.poster_url)`, id, title.ID, title.Key, title.Name, title.Path, title.ExternalID, string(files), title.Removed, string(metadata), poster)
	return err
}

// arrTitlesForSnapshot substitutes the last stored observation for unreadable
// titles before a catalog replaces state. New unreadable titles stay absent.
func arrTitlesForSnapshot(ctx context.Context, tx *sql.Tx, id string, titles []ArrTitle) ([]ArrTitle, error) {
	snapshot := make([]ArrTitle, 0, len(titles))
	for _, title := range titles {
		if title.FilesUnavailable {
			previous := ArrTitle{ID: title.ID}
			var files, metadata string
			var poster sql.NullString
			err := tx.QueryRowContext(ctx, `SELECT title_key,name,path,external_id,files,removed,activity_metadata,poster_url FROM arr_titles WHERE connection_id = ? AND arr_id = ?`, id, title.ID).
				Scan(&previous.Key, &previous.Name, &previous.Path, &previous.ExternalID, &files, &previous.Removed, &metadata, &poster)
			previous.PosterURL = poster.String
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			if err != nil {
				return nil, err
			}
			if err := json.Unmarshal([]byte(files), &previous.Files); err != nil {
				return nil, err
			}
			if err := json.Unmarshal([]byte(metadata), &previous.Activity); err != nil {
				return nil, err
			}
			title = previous
		}
		snapshot = append(snapshot, title)
	}
	return snapshot, nil
}

// TitlePosters returns the stored arr poster for each "tmdb:N" or "tvdb:N" identity that has one.
// A title in more than one arr gets one of their posters, preferring titles the arr still has.
func (s *Store) TitlePosters(ctx context.Context, identities []string) (map[string]string, error) {
	posters := make(map[string]string, len(identities))
	if len(identities) == 0 {
		return posters, nil
	}
	rt, err := s.Runtime(ctx)
	if err != nil {
		return nil, err
	}
	args := make([]any, len(identities))
	for i, identity := range identities {
		args[i] = identity
	}
	in := "?" + strings.Repeat(",?", len(identities)-1)
	query := "SELECT connection_id, external_id, poster_url FROM arr_titles WHERE poster_url IS NOT NULL AND external_id IN (" + in + ") ORDER BY removed DESC, connection_id DESC, arr_id DESC" //nolint:gosec // only placeholders are joined.
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id, identity, poster string
		if err := rows.Scan(&id, &identity, &poster); err != nil {
			return nil, err
		}
		// Later rows win, so a title the arr still has replaces a removed one.
		if rt.Active(id) {
			posters[identity] = poster
		}
	}
	return posters, rows.Err()
}
