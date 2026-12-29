// SPDX-License-Identifier: GPL-2.0-or-later

package store

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/curatebrr/curatebrr/internal/groups"
)

// ErrNotMismatch rejects manual retries for stale or resolved observations.
var ErrNotMismatch = errors.New("title is not a current mismatch")

// UIRefreshTitleID round-trips source-scoped title IDs and containing folders.
func UIRefreshTitleID(r RefreshConfirmation) string {
	data, _ := json.Marshal([]any{r.ConnectionID, r.Folder, r.TitleID})
	return base64.RawURLEncoding.EncodeToString(data)
}

// ManualRefreshTarget reads a terminal candidate for revalidation, never an obsolete
// endpoint or target revision. Invalid keys share the non-mismatch error.
func (s *Store) ManualRefreshTarget(ctx context.Context, serverID, titleID string) (RefreshConfirmation, error) {
	var r RefreshConfirmation
	data, err := base64.RawURLEncoding.DecodeString(titleID)
	if err != nil {
		return r, ErrNotMismatch
	}
	var key []json.RawMessage
	if json.Unmarshal(data, &key) != nil || len(key) != 3 {
		return r, ErrNotMismatch
	}
	var source, folder string
	var id int64
	if json.Unmarshal(key[0], &source) != nil || json.Unmarshal(key[1], &folder) != nil || json.Unmarshal(key[2], &id) != nil {
		return r, ErrNotMismatch
	}
	var record string
	var files sql.NullString
	var changed bool
	err = s.db.QueryRowContext(ctx, `SELECT r.record, COALESCE(t.revision <> r.target_revision, FALSE), `+mismatchFiles+`
	 FROM refresh_confirmations r
	 LEFT JOIN refresh_targets t ON t.connection_id = r.connection_id AND t.folder = r.folder AND t.title_id = r.title_id
	 JOIN connections c ON c.id = r.server_id AND c.revision = r.server_revision
	 WHERE r.server_id = ? AND r.connection_id = ? AND r.folder = ? AND r.title_id = ? AND (r.state='mismatch' OR (c.kind='plex' AND r.state='confirmed'))
	 AND (t.revision IS NOT NULL OR (r.origin = 'compare' AND r.target_revision = 'compare'))
	 AND NOT EXISTS (SELECT 1 FROM refresh_pending p WHERE p.folder = r.folder)`, serverID, source, folder, id).Scan(&record, &changed, &files)
	if errors.Is(err, sql.ErrNoRows) {
		return r, ErrNotMismatch
	}
	if err != nil {
		return r, err
	}
	if err := json.Unmarshal([]byte(record), &r); err != nil {
		return r, err
	}
	if changed && !unchangedMismatch(r, files) {
		return r, ErrNotMismatch
	}
	return r, nil
}

// ResetMismatch reserves the existing target without affecting another media
// server's observation. A queued manual attempt retains the terminal receipt
// fields until acceptance, so a fatal rejection can restore the entire record.
// A nonzero comparedAt identifies the newer snapshot proving a mismatch
// for an inconclusive pass. In that case the original JSON stays intact.
func (s *Store) ResetMismatch(ctx context.Context, previous RefreshConfirmation, comparedAt time.Time) (_ *HeldRefresh, err error) {
	if comparedAt.IsZero() {
		if previous.State != ConfirmationMismatch {
			return nil, ErrNotMismatch
		}
	} else if !comparedAt.After(previous.FinishedAt) || previous.Origin != "" || previous.State != ConfirmationMismatch && previous.State != ConfirmationConfirmed {
		return nil, ErrNotMismatch
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer rollbackConnection(tx, &err)
	rt, err := s.runtime(ctx, tx)
	if err != nil {
		return nil, err
	}
	if !rt.Option(groups.Refreshes, groups.Retries) || !rt.Allows(groups.Refreshes, previous.ServerID) || !rt.Allows(groups.Refreshes, previous.ConnectionID) || previous.Origin == "compare" && !rt.CompareWrites() {
		return nil, ErrNotMismatch
	}
	if !comparedAt.IsZero() {
		if !rt.currentRefresh(ctx) || !rt.CompareWrites() || !rt.Option(groups.Refreshes, groups.Confirmation) {
			return nil, ErrNotMismatch
		}
		snapshot, err := libraryCompare(ctx, tx, previous.ServerID)
		if err != nil {
			return nil, err
		}
		if snapshot == nil || !comparedAt.Equal(snapshot.CompletedAt) || snapshot.ServerRevision != previous.ServerRevision {
			return nil, ErrNotMismatch
		}
		generation, ok := snapshot.Sources[previous.ConnectionID]
		var current bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM connections WHERE id=? AND arr_generation=?)`, previous.ConnectionID, generation).Scan(&current); err != nil {
			return nil, err
		}
		if !ok || !current || comparedAt.In(s.location).Format(time.DateOnly) != s.RequestTime().Format(time.DateOnly) {
			return nil, ErrNotMismatch
		}
	}
	originalRevision := previous.TargetRevision
	if err := reserveManualTarget(ctx, tx, &previous); err != nil {
		return nil, err
	}
	if err := requeueFiles(ctx, tx, previous); err != nil {
		return nil, err
	}
	// The column reserves the active revision. Keep the original revision in
	// the receipt until the new send succeeds, including after restart.
	next := previous
	next.TargetRevision = originalRevision
	next.State = ConfirmationPending
	data, err := json.Marshal(next)
	if err != nil {
		return nil, err
	}
	updated, err := tx.ExecContext(ctx, `UPDATE refresh_confirmations SET record = CASE WHEN ? THEN record ELSE ? END, state = 'pending', target_revision = ?
	 WHERE server_id = ? AND connection_id = ? AND folder = ? AND title_id = ? AND state = ? AND target_revision = ? AND server_revision = ?
	 AND EXISTS (SELECT 1 FROM refresh_targets t WHERE t.connection_id = refresh_confirmations.connection_id AND t.folder = refresh_confirmations.folder AND t.title_id = refresh_confirmations.title_id AND t.revision = ?)
	 AND EXISTS (SELECT 1 FROM connections c WHERE c.id = refresh_confirmations.server_id AND c.revision = refresh_confirmations.server_revision)
	 AND NOT EXISTS (SELECT 1 FROM refresh_pending p WHERE p.folder = refresh_confirmations.folder)`, !comparedAt.IsZero(), string(data), previous.TargetRevision, previous.ServerID, previous.ConnectionID, previous.Folder, previous.TitleID, previous.State, originalRevision, previous.ServerRevision, previous.TargetRevision)
	if err != nil {
		return nil, err
	}
	n, err := updated.RowsAffected()
	if err != nil {
		return nil, err
	}
	if n == 0 {
		return nil, ErrNotMismatch
	}
	// The original sent time predates its terminal mismatch and retains the
	// folder's already elapsed quiet period. New activity remains independently
	// fenced by refresh_pending and ClaimHeldRefresh.
	h := HeldRefresh{ServerID: previous.ServerID, Folder: previous.Folder}
	if previous.Origin == "compare" {
		// Report only cancels this hold unless the folder already owes an
		// ordinary refresh.
		if err := tx.QueryRowContext(ctx, `SELECT NOT EXISTS (SELECT 1 FROM refresh_held WHERE server_id = ? AND folder = ? AND compare_only = FALSE)`, h.ServerID, h.Folder).Scan(&h.CompareOnly); err != nil {
			return nil, err
		}
	}
	if err := mergeHeldRefresh(ctx, tx, previous.ServerID, previous.Folder, previous.FirstSentAt, nil); err != nil {
		return nil, err
	}
	if h.CompareOnly {
		if _, err := tx.ExecContext(ctx, `UPDATE refresh_held SET compare_only = TRUE WHERE server_id = ? AND folder = ?`, h.ServerID, h.Folder); err != nil {
			return nil, err
		}
	}
	var activity string
	if err := tx.QueryRowContext(ctx, "SELECT revision, activity_at FROM refresh_held WHERE server_id = ? AND folder = ?", h.ServerID, h.Folder).Scan(&h.Revision, &activity); err != nil {
		return nil, err
	}
	h.ActivityAt, err = time.Parse(time.RFC3339Nano, activity)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	s.signalRefresh()
	return &h, nil
}

// First comparisons are state-only and deliberately create no refresh targets.
// An explicit manual attempt supplies the missing target using the existing
// arr-owned or server-owned representation. Its original revision preserves the
// terminal receipt for exact restoration if the media server rejects the call.
func reserveManualTarget(ctx context.Context, tx *sql.Tx, previous *RefreshConfirmation) error {
	var revision string
	err := tx.QueryRowContext(ctx, `SELECT revision FROM refresh_targets
	 WHERE connection_id = ? AND folder = ? AND title_id = ?`, previous.ConnectionID, previous.Folder, previous.TitleID).Scan(&revision)
	if err == nil {
		if revision != previous.TargetRevision {
			// Recheck under the write transaction before binding the owner's
			// attempt to the current shared target.
			var files sql.NullString
			err := tx.QueryRowContext(ctx, `SELECT `+mismatchFiles+` FROM refresh_confirmations r
			 JOIN refresh_targets t ON t.connection_id=r.connection_id AND t.folder=r.folder AND t.title_id=r.title_id
			 WHERE r.server_id=? AND r.connection_id=? AND r.folder=? AND r.title_id=? AND r.target_revision=?`,
				previous.ServerID, previous.ConnectionID, previous.Folder, previous.TitleID, previous.TargetRevision).Scan(&files)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return err
			}
			if !unchangedMismatch(*previous, files) {
				return ErrNotMismatch
			}
			previous.TargetRevision = revision
		}
		return nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if previous.Origin != "compare" || previous.TargetRevision != "compare" {
		return ErrNotMismatch
	}
	if previous.ConnectionID != previous.ServerID {
		source := Connection{ID: previous.ConnectionID, Kind: previous.SourceKind}
		if source.Kind != "radarr" && source.Kind != "sonarr" {
			return ErrNotMismatch
		}
		if err := queueConfirmationTarget(ctx, tx, source, ArrEvent{TitleID: previous.TitleID}, previous.Folder, previous.Absent, previous.RetryFolder, previous.Removal); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `UPDATE refresh_targets SET revision = ?
		 WHERE connection_id = ? AND folder = ? AND title_id = ?`, previous.TargetRevision, previous.ConnectionID, previous.Folder, previous.TitleID)
		return err
	}
	data, err := json.Marshal(previous)
	if err != nil {
		return err
	}
	absent, err := json.Marshal(previous.Absent)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO refresh_targets (connection_id, folder, title_id, revision, absent, removal, fallback_folder, compare_record)
	 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`, previous.ConnectionID, previous.Folder, previous.TitleID, previous.TargetRevision, string(absent), previous.Removal, previous.RetryFolder, string(data))
	return err
}

// LastPass returns the latest pass for this server revision.
func (s *Store) LastPass(ctx context.Context, serverID string) (time.Time, error) {
	var at string
	err := s.db.QueryRowContext(ctx, `SELECT p.last_pass_at FROM confirmation_passes p
	 JOIN connections c ON c.id = p.server_id AND c.revision = p.server_revision WHERE p.server_id = ?`, serverID).Scan(&at)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, nil
	}
	if err != nil {
		return time.Time{}, err
	}
	return time.Parse(time.RFC3339Nano, at)
}

// RecordUIPass records completed pass attempts, including attempts with no due
// confirmations. It adds no historical values when the migration is applied.
func (s *Store) RecordUIPass(ctx context.Context, at time.Time) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO confirmation_passes (server_id, server_revision, last_pass_at)
	 SELECT id, revision, ? FROM connections WHERE kind IN ('silo', 'plex', 'jellyfin', 'emby')
	 ON CONFLICT(server_id) DO UPDATE SET server_revision = excluded.server_revision, last_pass_at = excluded.last_pass_at`, at.UTC().Format(time.RFC3339Nano))
	if err == nil {
		s.NotifyUI()
	}
	return err
}

// LidarrSentReceipt records delivery without claiming music confirmation.
type LidarrSentReceipt struct {
	ServerID string
	Folder   string
	SentAt   time.Time
}

// QueueScope limits visible work to an Arr source, a server and either a
// video title tree or the exact folders of an artist's releases.
type QueueScope struct {
	SourceID, ServerID string
	Title              *ArrTitle
	Folders            []string
	HeldFoldersOnly    bool
}

func refreshIDs(rt Runtime) []any {
	var ids []any
	for id := range rt.Resolution.Groups[groups.Refreshes].Connections {
		if rt.Allows(groups.Refreshes, id) {
			ids = append(ids, id)
		}
	}
	return ids
}

func inList(n int) string {
	return "(?" + strings.Repeat(",?", n-1) + ")"
}

func folderFilter(root string) (string, []any) {
	base := strings.TrimRight(root, "/")
	return " AND (folder = ? OR (folder >= ? AND folder < ?))", []any{root, base + "/", base + "0"}
}

func (q QueueScope) filter(ids []any, column, id string) (string, []any) {
	where := " WHERE " + column + " IN " + inList(len(ids))
	args := ids
	if id != "" {
		where += " AND " + column + " = ?"
		args = append(args, id)
	}
	if q.Title != nil {
		clause, values := folderFilter(q.Title.Path)
		where += clause
		args = append(args, values...)
	}
	if q.Folders != nil {
		where += " AND folder IN (SELECT value FROM json_each(?))"
		folders, _ := json.Marshal(q.Folders)
		args = append(args, string(folders))
	}
	return where, args
}

// VisibleQueue excludes paused work before reading its timestamps and payloads.
func (s *Store) VisibleQueue(ctx context.Context, rt Runtime, q QueueScope) ([]PendingRefresh, []HeldRefresh, error) {
	ids := refreshIDs(rt)
	if len(ids) == 0 || q.Folders != nil && len(q.Folders) == 0 {
		return nil, nil, nil
	}
	where, args := q.filter(ids, "server_id", q.ServerID)
	if !rt.CompareWrites() {
		where += " AND NOT compare_only"
	}
	if !rt.Option(groups.Refreshes, groups.Retries) {
		where += " AND NOT retry"
	}
	held, err := s.heldRefreshes(ctx, where, args...)
	if err != nil {
		return nil, nil, err
	}
	if q.HeldFoldersOnly {
		if len(held) == 0 {
			return nil, nil, nil
		}
		q.Folders = make([]string, len(held))
		for i, h := range held {
			q.Folders[i] = h.Folder
		}
	}
	where, args = q.filter(ids, "connection_id", q.SourceID)
	if !rt.CompareWrites() {
		where += " AND NOT compare_only"
	}
	pending, err := s.pendingRefreshes(ctx, pendingSelect+where+" ORDER BY folder, connection_id", args...)
	return pending, held, err
}

// LidarrSent lists music refresh deliveries, newest first.
func (s *Store) LidarrSent(ctx context.Context) ([]LidarrSentReceipt, error) {
	return s.lidarrSent(ctx, "")
}

// MusicReceipts reads Lidarr deliveries on enabled servers for the requested folders.
func (s *Store) MusicReceipts(ctx context.Context, rt Runtime, q QueueScope) ([]LidarrSentReceipt, error) {
	ids := refreshIDs(rt)
	if len(ids) == 0 || q.Folders != nil && len(q.Folders) == 0 {
		return nil, nil
	}
	where, args := q.filter(ids, "server_id", q.ServerID)
	return s.lidarrSent(ctx, where, args...)
}

func (s *Store) lidarrSent(ctx context.Context, where string, args ...any) ([]LidarrSentReceipt, error) {
	query := "SELECT server_id, folder, sent_at FROM lidarr_refresh_receipts" + where + " ORDER BY sent_at DESC, server_id, folder" //nolint:gosec // QueueScope binds all values.
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make([]LidarrSentReceipt, 0)
	for rows.Next() {
		var receipt LidarrSentReceipt
		var at string
		if err := rows.Scan(&receipt.ServerID, &receipt.Folder, &at); err != nil {
			return nil, err
		}
		receipt.SentAt, err = time.Parse(time.RFC3339Nano, at)
		if err != nil {
			return nil, err
		}
		result = append(result, receipt)
	}
	return result, rows.Err()
}

// RecordUIRefreshSent runs before a held delivery can retire. Only manually
// queued pending rows retain FinishedAt; normal receipts never reset.
// Lidarr gets a delivery receipt only, with no confirmation state.
func (s *Store) RecordUIRefreshSent(ctx context.Context, server Connection, folder string, at time.Time, gone bool) (err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer rollbackConnection(tx, &err)
	if err := currentConnection(ctx, tx, server); err != nil {
		return err
	}
	rows, err := tx.QueryContext(ctx, `SELECT r.record, r.target_revision FROM refresh_confirmations r
	 JOIN refresh_targets t ON t.connection_id = r.connection_id AND t.folder = r.folder AND t.title_id = r.title_id AND t.revision = r.target_revision
	 WHERE r.server_id = ? AND r.folder = ? AND r.server_revision = ? AND r.state = 'pending'`, server.ID, folder, server.Revision)
	if err != nil {
		return err
	}
	var pending []RefreshConfirmation
	for rows.Next() {
		var data, revision string
		if err := rows.Scan(&data, &revision); err != nil {
			return errors.Join(err, rows.Close())
		}
		var r RefreshConfirmation
		if err := json.Unmarshal([]byte(data), &r); err != nil {
			return errors.Join(err, rows.Close())
		}
		if !r.FinishedAt.IsZero() {
			r.TargetRevision = revision
			pending = append(pending, r)
		}
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return err
	}
	for _, r := range pending {
		// RecordRefreshSent has already replaced every delivered catalog
		// reservation. A remaining terminal record was skipped on recheck
		// while another title in this folder still required delivery.
		if r.State == ConfirmationConfirmed || r.State == ConfirmationMismatch {
			if _, err := tx.ExecContext(ctx, `UPDATE refresh_confirmations SET state = ?
             WHERE server_id = ? AND connection_id = ? AND folder = ? AND title_id = ? AND state = 'pending' AND target_revision = ? AND server_revision = ?`, r.State, r.ServerID, r.ConnectionID, r.Folder, r.TitleID, r.TargetRevision, r.ServerRevision); err != nil {
				return err
			}
			continue
		}
		r.FirstSentAt = at.UTC()
		r.Origin = ""
		r.RetryAt, r.FinishedAt, r.DailyScanAfter = time.Time{}, time.Time{}, time.Time{}
		r.Seen = nil
		if gone && r.Removal && len(r.Absent) > 0 && len(r.Expected) == 0 {
			r.DailyScanAfter = s.dailyScanAfter(at)
		}
		data, err := json.Marshal(r)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE refresh_confirmations SET record = ?, origin = ''
		 WHERE server_id = ? AND connection_id = ? AND folder = ? AND title_id = ? AND state = 'pending' AND target_revision = ? AND server_revision = ?`, string(data), r.ServerID, r.ConnectionID, r.Folder, r.TitleID, r.TargetRevision, r.ServerRevision); err != nil {
			return err
		}
	}
	var lidarr bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM connections c JOIN arr_events e ON e.connection_id = c.id
	 WHERE c.kind = 'lidarr' AND e.title_key = ? AND e.event_key LIKE 'lidarr:%')`, folder).Scan(&lidarr); err != nil {
		return err
	}
	if lidarr && !gone {
		if _, err := tx.ExecContext(ctx, `INSERT INTO lidarr_refresh_receipts (server_id, folder, sent_at) VALUES (?, ?, ?)
		 ON CONFLICT(server_id, folder) DO UPDATE SET sent_at = excluded.sent_at`, server.ID, folder, at.UTC().Format(time.RFC3339Nano)); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.NotifyUI()
	return nil
}

// RestoreManualMismatch restores only the still-current manual attempt after a
// completed rejection or retirement without sending. Retiring that claimed
// hold in the same transaction keeps an unsent attempt out of passes, including
// after recovery or restart.
func (s *Store) RestoreManualMismatch(ctx context.Context, server Connection, held HeldRefresh) (_ bool, err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer rollbackConnection(tx, &err)
	if err := currentConnection(ctx, tx, server); err != nil {
		return false, err
	}
	// Selection changes can retire a hold for an older server revision. Restore
	// its original observation only while this exact held attempt is current.
	var current bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM refresh_held
	 WHERE server_id = ? AND folder = ? AND revision = ?)`, held.ServerID, held.Folder, held.Revision).Scan(&current); err != nil {
		return false, err
	}
	if !current {
		return false, nil
	}
	restored, err := restoreReservations(ctx, tx, false, reservedReceipts+"r.server_id = ? AND r.folder = ?", server.ID, held.Folder)
	if err != nil || !restored {
		return false, err
	}
	if err := retireHold(ctx, tx, held); err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	s.NotifyUI()
	return true, nil
}

// cancelCompareReservations returns each reserved comparison repair to its miss.
// Report only sends none, and the next normal comparison repairs the title.
func cancelCompareReservations(ctx context.Context, tx *sql.Tx) error {
	rows, err := tx.QueryContext(ctx, `SELECT h.server_id, h.folder, h.revision FROM refresh_held h WHERE h.compare_only = TRUE
	 AND EXISTS (SELECT 1 FROM refresh_confirmations r WHERE r.server_id = h.server_id AND r.folder = h.folder AND r.state = 'pending' AND r.origin = 'compare')`)
	if err != nil {
		return err
	}
	var held []HeldRefresh
	for rows.Next() {
		var h HeldRefresh
		if err := rows.Scan(&h.ServerID, &h.Folder, &h.Revision); err != nil {
			return errors.Join(err, rows.Close())
		}
		held = append(held, h)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return err
	}
	if _, err := restoreReservations(ctx, tx, false, reservedReceipts+"r.origin = 'compare'"); err != nil {
		return err
	}
	for _, h := range held {
		if err := retireHold(ctx, tx, h); err != nil {
			return err
		}
	}
	return nil
}

const reservedReceipts = `SELECT r.record, r.target_revision FROM refresh_confirmations r
	 JOIN refresh_targets t ON t.connection_id = r.connection_id AND t.folder = r.folder AND t.title_id = r.title_id AND t.revision = r.target_revision
	 WHERE r.state = 'pending' AND `

// A held click has no new receipt until the server accepts it. Restore the
// exact terminal result before rejection or target replacement detaches it.
// The caller owns the hold, which may also cover other files.
func restoreReservations(ctx context.Context, tx *sql.Tx, retire bool, query string, args ...any) (bool, error) {
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return false, err
	}
	type receipt struct {
		row            RefreshConfirmation
		data, revision string
	}
	var restored []receipt
	for rows.Next() {
		var data, revision string
		if err := rows.Scan(&data, &revision); err != nil {
			return false, errors.Join(err, rows.Close())
		}
		var r RefreshConfirmation
		if err := json.Unmarshal([]byte(data), &r); err != nil {
			return false, errors.Join(err, rows.Close())
		}
		if !r.FinishedAt.IsZero() {
			restored = append(restored, receipt{r, data, revision})
		}
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return false, err
	}
	if len(restored) == 0 {
		return false, nil
	}
	for _, saved := range restored {
		r := saved.row
		data := saved.data
		if r.State == ConfirmationPending {
			r.State = ConfirmationMismatch
			encoded, err := json.Marshal(r)
			if err != nil {
				return false, err
			}
			data = string(encoded)
		}
		// The reservation may have used a newer shared revision. Revoke
		// its link in the same guarded write that restores the receipt.
		revision := r.TargetRevision
		if retire {
			revision = ""
		}
		if _, err := tx.ExecContext(ctx, `UPDATE refresh_confirmations SET record = ?, state = ?, target_revision = ?
		 WHERE server_id = ? AND connection_id = ? AND folder = ? AND title_id = ? AND state = 'pending' AND target_revision = ? AND server_revision = ? AND record = ?`, data, r.State, revision, r.ServerID, r.ConnectionID, r.Folder, r.TitleID, saved.revision, r.ServerRevision, saved.data); err != nil {
			return false, err
		}
	}
	return true, nil
}
