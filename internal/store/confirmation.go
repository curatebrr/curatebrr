// SPDX-License-Identifier: GPL-2.0-or-later

package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/curatebrr/curatebrr/internal/evidence"
	"github.com/curatebrr/curatebrr/internal/groups"
)

// ErrRefreshChanged reports that a folder's arr activity changed after the
// caller observed it, so the caller's view is stale.
var ErrRefreshChanged = errors.New("refresh activity changed")

// ConfirmationState is where a refresh confirmation record stands for one
// title, folder and media server.
type ConfirmationState string

// Confirmation states, from first refresh sent to a terminal outcome.
const (
	ConfirmationSent      ConfirmationState = "sent" // Receipt only, no confirmation pass is owed.
	ConfirmationPending   ConfirmationState = "pending"
	ConfirmationRetry     ConfirmationState = "retry"
	ConfirmationMismatch  ConfirmationState = "mismatch"
	ConfirmationConfirmed ConfirmationState = "confirmed"
	ConfirmationDeleted   ConfirmationState = "deleted"
)

// RefreshConfirmation is the persisted per-title, folder and media-server
// observation consumed by passes and the later library state/UI. Paths remain
// in the arr's path space; Expected lists current files in this folder, Absent
// lists old files or a removed title's folder. Folder absence includes children.
// FirstSentAt stays fixed within one confirmation cycle. An accepted manual
// refresh starts a new cycle. Pending -> retry atomically queues one delivery in
// refresh_held. RetryAt is the scheduling pass time when delivery completes;
// a held retry recovered later uses that recovery dispatch's time instead.
// Like initial dispatch, a crash after upstream acceptance and before the local
// receipt can repeat a delivery; HTTP and SQLite cannot commit together.
// Terminal states remain readable, but never enter passes again. New activity
// replaces the observation only after its own targeted refresh is dispatched.
type RefreshConfirmation struct {
	// A comparison can replace one server's files without changing the
	// shared target revision. Fence late answers against the exact record
	// read before a pass or an owner retry, including older encodings.
	passRecord string
	// CatalogRetry carries the original receipt only while processing a held
	// manual retry. The state column owns the reservation, not this JSON.
	CatalogRetry *RefreshConfirmation `json:"-"`
	// CatalogWithheld marks a display copy that the newest comparison could not
	// judge because a list was empty.
	CatalogWithheld    bool         `json:"-"`
	Superseded         bool         `json:"-"`
	AutomaticRetryAt   time.Time    `json:"-"`
	Redelivery         bool         `json:"-"`
	Delivered          bool         `json:"-"`
	CoveredBeforePause bool         `json:"-"`
	PausedFiles        []ArrFile    `json:"-"`
	Recheck            bool         `json:"-"`
	Changes            []FileChange `json:",omitempty"`
	// CredentialRevision is captured for pass execution, never stored as evidence.
	CredentialRevision string `json:"-"`
	Origin             string // Empty for dispatched refreshes; compare for catalog observations.
	LibraryID          string
	Difference         string
	ServerID           string
	ServerTitleID      string // Native Silo identity for a file unknown to the arrs.
	ConnectionID       string
	SourceKind         string
	TitleID            int64
	Folder             string
	TargetRevision     string
	ServerRevision     string
	Title              ArrTitle
	Expected           []ArrFile
	Absent             []string
	Removal            bool
	RetryFolder        string // New containing folder for a rename's Silo 400 fallback.
	State              ConfirmationState
	FirstSentAt        time.Time
	RetryAt            time.Time
	FinishedAt         time.Time
	// DailyScanAfter is used only for removals whose Silo refresh returned
	// path not found. It is the next 05:00 in the configured zone, stored in UTC.
	DailyScanAfter time.Time
	Seen           []ArrFile
	// FileConfirmedAt keeps each current file's first confirmation time, so a
	// later delivery into the same folder does not re-date earlier files.
	FileConfirmedAt map[string]time.Time `json:",omitempty"`
	// Earlier is the receipt that a comparison's newer evidence replaced.
	// It stays in the event log and returns when the files match again.
	Earlier *RefreshConfirmation `json:",omitempty"`
}

// ProvenMissing distinguishes an observed miss from a stale reason on older partial receipts.
const ProvenMissing = "file missing on server"

// OldPathPresent marks a server that still lists a file the arr replaced.
const OldPathPresent = "old path still present"

// Observation uses Origin because sending a manual retry clears the comparison
// origin but retains the target revision for the lifetime of the refresh.
func (r RefreshConfirmation) Observation(server Connection) evidence.Observation {
	return evidence.Observation{Kind: server.Kind, LibraryID: r.LibraryID, Revision: r.ServerRevision,
		Partial: server.Kind == "plex" && r.State == ConfirmationMismatch && r.Difference != ProvenMissing,
		Catalog: r.Origin == "compare", At: r.FinishedAt, Files: r.Seen}
}

// Measured reports whether positive file sizes supported a recorded match.
func (r RefreshConfirmation) Measured() bool {
	sizes := map[int64]bool{}
	for _, seen := range r.Seen {
		sizes[seen.Size] = true
	}
	return !slices.ContainsFunc(r.Expected, func(f ArrFile) bool { return f.Size <= 0 || !sizes[f.Size] })
}

// RecordHistory returns r and the confirmations it replaced, newest first,
// leaving out records whose option is off.
func (rt Runtime) RecordHistory(r RefreshConfirmation) []RefreshConfirmation {
	var rows []RefreshConfirmation
	for next := &r; next != nil; next = next.Earlier {
		option := groups.Confirmation
		if next.Origin == "compare" {
			option = groups.Comparison
		}
		if next.State == ConfirmationSent || rt.Option(groups.Refreshes, option) {
			rows = append(rows, *next)
		}
	}
	return rows
}

// ConfirmedAt is when file first became confirmed by this record, falling back
// to FinishedAt for records written before per-file times existed.
func (r RefreshConfirmation) ConfirmedAt(file ArrFile) time.Time {
	if at, ok := r.FileConfirmedAt[file.Path]; ok {
		return at
	}
	return r.FinishedAt
}

// MarkConfirmed records finishedAt as the confirmation time for files not
// already confirmed.
func (r *RefreshConfirmation) MarkConfirmed(finishedAt time.Time) {
	r.State, r.FinishedAt = ConfirmationConfirmed, finishedAt
	for _, file := range r.Expected {
		if _, ok := r.FileConfirmedAt[file.Path]; ok {
			continue
		}
		if r.FileConfirmedAt == nil {
			r.FileConfirmedAt = map[string]time.Time{}
		}
		r.FileConfirmedAt[file.Path] = finishedAt
	}
}

// A comparison lists only differences in Expected. Its title retains the
// inventory needed to recognize unchanged siblings in later deliveries.
func (r RefreshConfirmation) dateFiles() []ArrFile {
	if r.Origin == "compare" {
		return r.Title.Files
	}
	return r.Expected
}

// carryConfirmedFiles keeps first confirmation times from the record r replaces
// for files whose path and size are unchanged.
func (r *RefreshConfirmation) carryConfirmedFiles(previous RefreshConfirmation) {
	r.FileConfirmedAt = nil
	if len(previous.FileConfirmedAt) == 0 && previous.State != ConfirmationConfirmed {
		return
	}
	sizes := currentFileSizes(previous.dateFiles())
	for _, file := range r.dateFiles() {
		if size, ok := sizes[path.Clean(file.Path)]; !ok || file.Size != size {
			continue
		}
		at, ok := previous.FileConfirmedAt[file.Path]
		if !ok && previous.State == ConfirmationConfirmed && !previous.FinishedAt.IsZero() {
			at, ok = previous.FinishedAt, true
		}
		if !ok {
			continue
		}
		if r.FileConfirmedAt == nil {
			r.FileConfirmedAt = map[string]time.Time{}
		}
		r.FileConfirmedAt[file.Path] = at
	}
}

func withinFolder(name, folder string) bool {
	return path.Clean(name) == path.Clean(folder) || strings.HasPrefix(path.Clean(name), strings.TrimRight(path.Clean(folder), "/")+"/")
}

// queueConfirmationTarget runs in the ingestion transaction. It retains old
// paths across coalesced renames/deletes until a readable pass confirms them.
func queueConfirmationTarget(ctx context.Context, tx *sql.Tx, source Connection, event ArrEvent, folder string, absent []string, fallback string, removal bool) error {
	if source.Kind != "radarr" && source.Kind != "sonarr" {
		return nil
	}
	var encoded string
	err := tx.QueryRowContext(ctx, "SELECT absent FROM refresh_targets WHERE connection_id = ? AND folder = ? AND title_id = ?", source.ID, folder, event.TitleID).Scan(&encoded)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	var previous []string
	if encoded != "" {
		if err := json.Unmarshal([]byte(encoded), &previous); err != nil {
			return err
		}
		// The next revision invalidates held owner clicks across all servers.
		if _, err := restoreReservations(ctx, tx, false, reservedReceipts+"r.connection_id=? AND r.title_id=? AND r.folder=?", source.ID, event.TitleID, folder); err != nil {
			return err
		}
	}
	for _, name := range absent {
		if path.IsAbs(name) && withinFolder(name, folder) && !slices.Contains(previous, path.Clean(name)) {
			previous = append(previous, path.Clean(name))
		}
	}
	data, err := json.Marshal(previous)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM refresh_targets WHERE connection_id = ? AND folder = ? AND title_id = ?", source.ID, folder, event.TitleID); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, "INSERT INTO refresh_targets (connection_id, folder, title_id, revision, absent, removal, fallback_folder) VALUES (?, ?, ?, ?, ?, ?, ?)", source.ID, folder, event.TitleID, rand.Text(), string(data), removal, fallback)
	return err
}

const receiptColumns = `f.record, CASE WHEN h.server_id IS NOT NULL THEN f.state END`
const receiptJoin = `
     LEFT JOIN refresh_confirmations f ON f.server_id=? AND f.server_revision=?
       AND f.connection_id=t.connection_id AND f.folder=t.folder AND f.title_id=t.title_id
       AND f.target_revision IN (t.revision, '` + retiredRevision + `' || t.revision)
     LEFT JOIN refresh_held h ON h.server_id=f.server_id AND h.folder=t.folder`

// Start with the configured arrs. CROSS JOIN keeps SQLite on the
// (connection_id, folder) target index even without table statistics.
const arrRefreshTargetsQuery = `SELECT t.connection_id, t.title_id, t.revision, t.absent, t.removal, t.fallback_folder,
     a.title_key, a.name, a.path, a.external_id, a.files, a.removed, c.kind, p.files, COALESCE(p.sent,FALSE), ` + receiptColumns + `
     FROM connections c CROSS JOIN refresh_targets t CROSS JOIN arr_titles a
     LEFT JOIN paused_targets p ON p.server_id=? AND p.connection_id=t.connection_id AND p.folder=t.folder AND p.title_id=t.title_id` + receiptJoin + `
     WHERE c.kind IN ('radarr', 'sonarr') AND t.connection_id=c.id AND t.folder=?
       AND a.connection_id=t.connection_id AND a.arr_id=t.title_id`

// The owner's reservation outlives a library edit. Other catalog evidence does not.
const serverRefreshTargetsQuery = `SELECT t.compare_record, t.revision, EXISTS (SELECT 1 FROM refresh_confirmations o
       WHERE o.server_id=t.connection_id AND o.connection_id=t.connection_id AND o.folder=t.folder AND o.title_id=t.title_id
       AND o.target_revision=t.revision AND o.origin='compare' AND o.state='pending'), ` + receiptColumns + `
     FROM refresh_targets t` + receiptJoin + `
     WHERE t.connection_id = ? AND t.folder = ? AND t.compare_record <> ''`

// RefreshTargets captures the desired revision before dispatch starts HTTP.
// Held deliveries use the same targets after the pending queue is consumed.
func (s *Store) RefreshTargets(ctx context.Context, server Connection, folder string, observed []PendingRefresh) (_ []RefreshConfirmation, err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer rollbackConnection(tx, &err)
	if err := currentConnection(ctx, tx, server); err != nil {
		return nil, err
	}
	compareOnly := len(observed) > 0
	for _, p := range observed {
		compareOnly = compareOnly && p.CompareOnly
	}
	if len(observed) == 0 {
		err := tx.QueryRowContext(ctx, `SELECT compare_only FROM refresh_held WHERE server_id = ? AND folder = ?`, server.ID, folder).Scan(&compareOnly)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
	}
	// Check the observed vector inside the same transaction as target capture.
	// Nil observations mean a held delivery, which requires no pending activity.
	matches, err := s.matchesPending(ctx, tx, folder, observed)
	if err != nil {
		return nil, err
	}
	if !matches {
		return nil, ErrRefreshChanged
	}
	var records []RefreshConfirmation
	var delivered []bool
	filterDelivered := len(observed) == 0 || compareOnly
	hasCatalogRetry := false
	addTarget := func(r RefreshConfirmation, receipt, heldState sql.NullString) error {
		var previous RefreshConfirmation
		if receipt.Valid {
			if err := json.Unmarshal([]byte(receipt.String), &previous); err != nil {
				return err
			}
			r.Delivered = previous.Origin == "" && !previous.FirstSentAt.IsZero()
		}
		if heldState.String == string(ConfirmationRetry) || heldState.String == string(ConfirmationPending) {
			r.Redelivery = previous.State == ConfirmationRetry || !previous.FinishedAt.IsZero()
			if previous.State == ConfirmationPending && !previous.FinishedAt.IsZero() {
				// Bind an owner's attempt to the receipt seen before HTTP.
				r.passRecord = receipt.String
			}
			if previous.State == ConfirmationRetry {
				r.AutomaticRetryAt = previous.RetryAt
			}
			if previous.State == ConfirmationConfirmed || previous.State == ConfirmationMismatch {
				r.CatalogRetry = &previous
				hasCatalogRetry = true
			}
		}
		if filterDelivered {
			delivered = append(delivered, heldState.Valid && !r.Redelivery)
		}
		records = append(records, r)
		return nil
	}
	rows, err := tx.QueryContext(ctx, arrRefreshTargetsQuery, server.ID, server.ID, server.Revision, folder)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		r := RefreshConfirmation{ServerID: server.ID, ServerRevision: server.Revision, Folder: folder, State: ConfirmationPending}
		var paused, receipt, heldState sql.NullString
		var absent, files string
		if err := rows.Scan(&r.ConnectionID, &r.TitleID, &r.TargetRevision, &absent, &r.Removal, &r.RetryFolder, &r.Title.Key, &r.Title.Name, &r.Title.Path, &r.Title.ExternalID, &files, &r.Title.Removed, &r.SourceKind, &paused, &r.CoveredBeforePause, &receipt, &heldState); err != nil {
			return nil, errors.Join(err, rows.Close())
		}
		if paused.Valid {
			r.Recheck = true
			if err := json.Unmarshal([]byte(paused.String), &r.PausedFiles); err != nil {
				return nil, errors.Join(err, rows.Close())
			}
		}
		r.Title.ID = r.TitleID
		if err := json.Unmarshal([]byte(files), &r.Title.Files); err != nil {
			return nil, errors.Join(err, rows.Close())
		}
		if err := json.Unmarshal([]byte(absent), &r.Absent); err != nil {
			return nil, errors.Join(err, rows.Close())
		}
		for _, file := range r.Title.Files {
			if withinFolder(file.Path, folder) {
				r.Expected = append(r.Expected, file)
			}
			// A later import to an old path supersedes its earlier removal.
			r.Absent = slices.DeleteFunc(r.Absent, func(old string) bool { return old == file.Path })
		}

		if err := addTarget(r, receipt, heldState); err != nil {
			return nil, errors.Join(err, rows.Close())
		}
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, err
	}
	// Catalog files unknown to the arrs have a server-owned target instead of
	// an arr title. They enter the same dispatch and confirmation path.
	rows, err = tx.QueryContext(ctx, serverRefreshTargetsQuery, server.ID, server.Revision, server.ID, folder)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var data, revision string
		var receipt, heldState sql.NullString
		var reserved bool
		if err := rows.Scan(&data, &revision, &reserved, &receipt, &heldState); err != nil {
			return nil, errors.Join(err, rows.Close())
		}
		var r RefreshConfirmation
		if err := json.Unmarshal([]byte(data), &r); err != nil {
			return nil, errors.Join(err, rows.Close())
		}
		if r.ServerRevision != server.Revision && (!reserved || !slices.Contains(server.SelectedLibraries, r.LibraryID)) {
			continue
		}
		r.ServerRevision, r.TargetRevision, r.State = server.Revision, revision, ConfirmationPending
		// Once dispatched, later catalog snapshots must preserve this live
		// observation while its hourly passes and retry finish.
		r.Origin = ""
		r.FirstSentAt, r.RetryAt, r.FinishedAt, r.DailyScanAfter = time.Time{}, time.Time{}, time.Time{}, time.Time{}
		if err := addTarget(r, receipt, heldState); err != nil {
			return nil, errors.Join(err, rows.Close())
		}
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, err
	}
	// An arr or server-owned title can share a folder with a manual retry.
	// If its difference resolved, a sibling with a receipt for this exact
	// revision must not keep the hold alive. Fresh targets still need a send.
	if hasCatalogRetry && filterDelivered {
		due := records[:0]
		for i, r := range records {
			if !delivered[i] {
				due = append(due, r)
			}
		}
		records = due
	}
	if server.FileRefreshServer() {
		records, err = loadFiles(ctx, tx, server, folder, records)
		if err != nil {
			return nil, err
		}
	}
	if compareOnly {
		filtered := records[:0]
		for _, r := range records {
			// An owner reservation needs its own evidence check before
			// delivery. Its earlier pass cannot cover the new attempt.
			if r.CatalogRetry != nil || r.passRecord != "" {
				filtered = append(filtered, r)
				continue
			}
			var data string
			var state ConfirmationState
			err := tx.QueryRowContext(ctx, `SELECT record,state FROM refresh_confirmations WHERE server_id = ? AND connection_id = ? AND folder = ? AND title_id = ? AND server_revision = ? AND target_revision <> ''`, server.ID, r.ConnectionID, folder, r.TitleID, server.Revision).Scan(&data, &state)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return nil, err
			}
			var old RefreshConfirmation
			if data != "" {
				if err := json.Unmarshal([]byte(data), &old); err != nil {
					return nil, err
				}
			}
			// A compare's shared folder work must not restart another server's
			// backlog or active confirmation. Arr events still supersede them.
			answered := state == ConfirmationMismatch || state == ConfirmationConfirmed && old.Origin == "compare"
			if answered && compareDifferenceCovered(old.Title.Files, old.Absent, r) &&
				(old.Origin == "compare" || old.TargetRevision == r.TargetRevision || old.matchesInventory(r.Title.Files)) {
				continue
			}
			if (state == ConfirmationPending || state == ConfirmationRetry) && old.TargetRevision == r.TargetRevision && compareDifferenceCovered(old.Expected, old.Absent, r) {
				continue
			}
			filtered = append(filtered, r)
		}
		records = filtered
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return records, nil
}

// cancelled reports whether record is the miss that turning on Report only
// restored while the server was already accepting this reserved refresh.
func (r RefreshConfirmation) cancelled(state ConfirmationState, record string) bool {
	if state != ConfirmationMismatch || !r.Redelivery || r.passRecord == "" {
		return false
	}
	var reserved, restored RefreshConfirmation
	if json.Unmarshal([]byte(r.passRecord), &reserved) != nil || json.Unmarshal([]byte(record), &restored) != nil {
		return false
	}
	return reserved.Origin == "compare" && restored.Origin == "compare" && restored.FinishedAt.Equal(reserved.FinishedAt)
}

// RecordRefreshSent commits only the target revisions captured before HTTP.
// New activity cannot inherit an older refresh, even with an identical clock.
func (s *Store) RecordRefreshSent(ctx context.Context, server Connection, records []RefreshConfirmation, sentAt time.Time, gone bool, work ...RefreshWork) (err error) {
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
	if err := currentConnection(ctx, tx, server); err != nil {
		return err
	}
	for _, r := range records {
		// An import for another server may already own the shared target.
		// Credit this answer only to the snapshot it actually covered.
		if _, err := tx.ExecContext(ctx, `UPDATE paused_targets SET sent=TRUE
        WHERE server_id=? AND connection_id=? AND folder=? AND title_id=? AND revision=?`,
			server.ID, r.ConnectionID, r.Folder, r.TitleID, r.TargetRevision); err != nil {
			return err
		}
		var current string
		err := tx.QueryRowContext(ctx, "SELECT revision FROM refresh_targets WHERE connection_id = ? AND folder = ? AND title_id = ?", r.ConnectionID, r.Folder, r.TitleID).Scan(&current)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return err
		}
		if current != r.TargetRevision {
			continue
		}
		r.FirstSentAt = sentAt.UTC()
		if gone && r.Removal && len(r.Absent) > 0 && len(r.Expected) == 0 {
			r.DailyScanAfter = s.dailyScanAfter(sentAt)
		}
		// Repeated completion of the same delivery cannot reset retry/mismatch.
		var targetRevision, serverRevision, previous string
		var state ConfirmationState
		err = tx.QueryRowContext(ctx, `SELECT target_revision, server_revision, record,state FROM refresh_confirmations
		 WHERE server_id = ? AND connection_id = ? AND folder = ? AND title_id = ?`, r.ServerID, r.ConnectionID, r.Folder, r.TitleID).Scan(&targetRevision, &serverRevision, &previous, &state)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if strings.TrimPrefix(targetRevision, retiredRevision) == r.TargetRevision && serverRevision == r.ServerRevision {
			// A reserved retry starts a pass over the files captured for
			// this delivery. The original receipt only describes the click.
			if state != ConfirmationPending && !r.cancelled(state, previous) {
				continue
			}
			if r.CatalogRetry != nil {
				var saved RefreshConfirmation
				if err := json.Unmarshal([]byte(previous), &saved); err != nil {
					return err
				}
				if saved.State != r.CatalogRetry.State || !saved.FinishedAt.Equal(r.CatalogRetry.FinishedAt) {
					continue
				}
				previous = ""
			} else if state == ConfirmationPending && (!r.Redelivery || r.passRecord == "" || previous != r.passRecord) {
				continue
			}
		}
		var prior RefreshConfirmation
		if previous != "" {
			if err := json.Unmarshal([]byte(previous), &prior); err != nil {
				// An unreadable earlier record only loses carried confirmation times.
				prior = RefreshConfirmation{}
			}
		}
		r.carryConfirmedFiles(prior)
		if _, err := tx.ExecContext(ctx, "DELETE FROM refresh_confirmations WHERE server_id = ? AND connection_id = ? AND folder = ? AND title_id = ?", r.ServerID, r.ConnectionID, r.Folder, r.TitleID); err != nil {
			return err
		}
		data, err := json.Marshal(r)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO refresh_confirmations (server_id, connection_id, folder, title_id, target_revision, server_revision, record, state)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`, r.ServerID, r.ConnectionID, r.Folder, r.TitleID, r.TargetRevision, r.ServerRevision, string(data), r.State); err != nil {
			return err
		}
	}
	for _, w := range work {
		if err := w.record(ctx, tx, server, sentAt, gone); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// RefreshConfirmations returns every stored confirmation record, ordered by
// server, folder, connection and title.
func (s *Store) RefreshConfirmations(ctx context.Context) ([]RefreshConfirmation, error) {
	return s.refreshConfirmations(ctx, "SELECT record, '',state,NULL FROM refresh_confirmations ORDER BY server_id, folder, connection_id, title_id")
}

// A shared target can change because a sibling appeared, or the same file
// was imported again. A different revision fences passes, but a terminal
// miss still describes unchanged files. Read the title only in that case.
const mismatchFiles = `CASE WHEN r.state = 'mismatch' AND r.target_revision <> '' AND t.revision <> r.target_revision
 THEN (SELECT a.files FROM arr_titles a WHERE a.connection_id = r.connection_id AND a.arr_id = r.title_id AND a.removed = FALSE) END`

func unchangedMismatch(r RefreshConfirmation, files sql.NullString) bool {
	if !files.Valid || files.String == "" {
		return false
	}
	var current []ArrFile
	if json.Unmarshal([]byte(files.String), &current) != nil {
		return false
	}
	return r.matchesInventory(current)
}

func (r RefreshConfirmation) matchesInventory(current []ArrFile) bool {
	// A deleted last file leaves only an absence requirement. It still
	// belongs to the arr title until the path is in use again. A file
	// known only to the server has no such arr inventory.
	if len(r.Expected) == 0 && (len(r.Absent) == 0 || r.ConnectionID == r.ServerID) {
		return false
	}
	sizes := currentFileSizes(current)
	// A completed rename still carries its former path. It remains a
	// valid absence requirement unless the arr adopted that path again.
	for _, old := range r.Absent {
		for name := range sizes {
			if withinFolder(name, old) {
				return false
			}
		}
	}
	for _, file := range r.Expected {
		if size, ok := sizes[path.Clean(file.Path)]; !ok || size != file.Size {
			return false
		}
	}
	return true
}

// Share the same revision and file check between the owner view and the
// comparison that decides whether an existing miss covers fresh evidence.
const supersedingFiles = `(SELECT COALESCE(` + mismatchFiles + `, '') FROM refresh_targets t
	  WHERE (r.origin = '' OR r.state = 'confirmed') AND t.connection_id = r.connection_id AND t.folder = r.folder
	  AND t.title_id = r.title_id AND t.revision <> r.target_revision AND 'compare:' || t.revision <> r.target_revision)`

// RefreshConfirmationSnapshot returns receipts across all server revisions.
// NULL means the target hasn't changed. A superseding target returns the
// current inventory for a mismatch. An empty string means no eligible title
// and is distinct from an arr reporting an empty list of files.
func (s *Store) RefreshConfirmationSnapshot(ctx context.Context) ([]RefreshConfirmation, error) {
	return s.refreshConfirmations(ctx, `SELECT r.record, '', r.state,
	 `+supersedingFiles+`
	 FROM refresh_confirmations r WHERE r.origin <> 'compare' OR r.target_revision <> '' OR r.state = 'confirmed'
	 ORDER BY r.server_id, r.folder, r.connection_id, r.title_id`)
}

// CurrentRefreshes reads only current server revisions. A newer catalog can
// turn an inconclusive Plex confirmation into a mismatch.
func (s *Store) CurrentRefreshes(ctx context.Context, rt Runtime, scope QueueScope, mismatches bool) ([]RefreshConfirmation, error) {
	ids := refreshIDs(rt)
	if len(ids) == 0 {
		return nil, nil
	}
	query := `SELECT r.record, '', r.state, ` + supersedingFiles + `
 FROM refresh_confirmations r JOIN connections c ON c.id=r.server_id AND c.revision=r.server_revision
 WHERE r.server_id IN ` + inList(len(ids)) + ` AND r.connection_id IN ` + inList(len(ids))
	args := slices.Concat(ids, ids)
	if scope.Title != nil {
		clause, values := folderFilter(scope.Title.Path)
		query += " AND r.connection_id=? AND r.title_id=?" + clause
		args = append(args, scope.SourceID, scope.Title.ID)
		args = append(args, values...)
	}
	if mismatches {
		query += ` AND (r.state='mismatch' OR (r.state='confirmed' AND r.origin='' AND c.kind='plex' AND ?))`
		args = append(args, rt.Option(groups.Refreshes, groups.Comparison))
	}
	return s.visibleConfirmations(ctx, rt, query, args...)
}

// RefreshHistory keeps a title's recorded receipts across server edits and renames,
// including confirmations that a comparison replaced.
func (s *Store) RefreshHistory(ctx context.Context, rt Runtime, source, server, key string) ([]RefreshConfirmation, error) {
	if !rt.Allows(groups.Refreshes, source) || !rt.Allows(groups.Refreshes, server) {
		return nil, nil
	}
	rows, err := s.refreshConfirmations(ctx, `SELECT r.record,'',r.state,NULL FROM refresh_confirmations r
 WHERE r.connection_id=? AND r.server_id=? AND json_extract(r.record,'$.Title.Key')=?
 AND (r.origin <> 'compare' OR r.target_revision <> '' OR r.state = 'confirmed')
 ORDER BY r.folder, r.title_id`, source, server, key)
	if err != nil {
		return nil, err
	}
	var history []RefreshConfirmation
	for _, row := range rows {
		history = append(history, rt.RecordHistory(row)...)
	}
	return history, nil
}

func (s *Store) visibleConfirmations(ctx context.Context, rt Runtime, query string, args ...any) ([]RefreshConfirmation, error) {
	comparison, confirmation := rt.Option(groups.Refreshes, groups.Comparison), rt.Option(groups.Refreshes, groups.Confirmation)
	rows, err := s.refreshConfirmations(ctx, query+`
 AND (r.origin <> 'compare' OR r.target_revision <> '' OR r.state = 'confirmed')
 AND (r.state='sent' OR CASE WHEN r.origin='compare' THEN ? ELSE ? END)
 ORDER BY r.server_id, r.folder, r.connection_id, r.title_id`, append(args, comparison || confirmation, confirmation)...)
	if err != nil || comparison {
		return rows, err
	}
	rows = slices.DeleteFunc(rows, func(r RefreshConfirmation) bool { return r.Origin == "compare" && r.Earlier == nil })
	// The title still has its earlier confirmation, but the option that
	// explains its current state is off.
	for i := range rows {
		if rows[i].Origin == "compare" {
			rows[i].State = "unknown"
		}
	}
	return rows, nil
}

// PendingConfirmations excludes obsolete revisions, terminal records and folders
// receiving fresh activity. Its indexed state filter does not read event history.
func (s *Store) PendingConfirmations(ctx context.Context) ([]RefreshConfirmation, error) {
	return s.refreshConfirmations(ctx, `SELECT r.record, c.credential_revision,r.state,NULL FROM refresh_confirmations r
	 JOIN refresh_targets t ON t.connection_id = r.connection_id AND t.folder = r.folder AND t.title_id = r.title_id AND t.revision = r.target_revision
	 JOIN connections c ON c.id = r.server_id AND c.revision = r.server_revision
	 WHERE r.state IN ('pending', 'retry') AND NOT EXISTS (SELECT 1 FROM refresh_pending p WHERE p.folder = r.folder)
	 AND NOT EXISTS (SELECT 1 FROM refresh_held h WHERE h.server_id = r.server_id AND h.folder = r.folder)
	 ORDER BY r.server_id, r.folder, r.connection_id, r.title_id`)
}

// RetryConfirmations returns active retries covered by a folder delivery,
// including retries sharing ordinary pending or held work.
func (s *Store) RetryConfirmations(ctx context.Context, server Connection, folder string) ([]RefreshConfirmation, error) {
	return s.refreshConfirmations(ctx, `SELECT r.record, c.credential_revision,r.state,NULL FROM refresh_confirmations r
	 JOIN refresh_targets t ON t.connection_id = r.connection_id AND t.folder = r.folder AND t.title_id = r.title_id AND t.revision = r.target_revision
	 JOIN connections c ON c.id = r.server_id AND c.revision = r.server_revision
	 WHERE r.server_id = ? AND r.server_revision = ? AND r.folder = ? AND r.state = 'retry'
	 ORDER BY r.connection_id, r.title_id`, server.ID, server.Revision, folder)
}

func (s *Store) refreshConfirmations(ctx context.Context, query string, args ...any) ([]RefreshConfirmation, error) {
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	all := make([]RefreshConfirmation, 0)
	for rows.Next() {
		var data, credentialRevision string
		var state ConfirmationState
		var files sql.NullString
		if err := rows.Scan(&data, &credentialRevision, &state, &files); err != nil {
			return nil, err
		}
		var r RefreshConfirmation
		if err := json.Unmarshal([]byte(data), &r); err != nil {
			return nil, err
		}
		r.State = state
		r.CredentialRevision = credentialRevision
		r.Superseded = files.Valid && !unchangedMismatch(r, files)
		if (state == ConfirmationPending && r.FinishedAt.IsZero()) || state == ConfirmationRetry {
			r.passRecord = data
		}
		all = append(all, r)
	}
	return all, rows.Err()
}

// AdvanceConfirmation conditionally commits one readable pass. The old state,
// target revision, endpoint and credential revisions and pending queue fence stale HTTP results.
// A retry merged into an ordinary or compare-only hold stays ordinary so its
// other work is delivered even if the retry becomes obsolete.
// Returning false means newer work owns the observation, so no retry may be sent.
func (s *Store) AdvanceConfirmation(ctx context.Context, previous, next RefreshConfirmation) (_ bool, err error) {
	defer func() {
		if err == nil {
			s.NotifyUI()
		}
	}()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer rollbackConnection(tx, &err)
	rt, err := s.runtime(ctx, tx)
	if err != nil || !rt.currentRefresh(ctx) || !rt.Option(groups.Refreshes, groups.Confirmation) || !rt.Allows(groups.Refreshes, previous.ServerID) || !rt.Allows(groups.Refreshes, previous.ConnectionID) || next.State == ConfirmationRetry && !rt.Option(groups.Refreshes, groups.Retries) {
		return false, err
	}
	data, err := json.Marshal(next)
	if err != nil {
		return false, err
	}
	result, err := tx.ExecContext(ctx, `UPDATE refresh_confirmations SET record = ?, state = ?
	 WHERE server_id = ? AND connection_id = ? AND folder = ? AND title_id = ? AND target_revision = ? AND server_revision = ? AND state = ? AND record = ?
	 AND EXISTS (SELECT 1 FROM refresh_targets t WHERE t.connection_id = refresh_confirmations.connection_id AND t.folder = refresh_confirmations.folder AND t.title_id = refresh_confirmations.title_id AND t.revision = refresh_confirmations.target_revision)
	 AND EXISTS (SELECT 1 FROM connections c WHERE c.id = refresh_confirmations.server_id AND c.revision = refresh_confirmations.server_revision AND c.credential_revision = ?)
	 AND NOT EXISTS (SELECT 1 FROM refresh_pending p WHERE p.folder = refresh_confirmations.folder)`,
		string(data), next.State, previous.ServerID, previous.ConnectionID, previous.Folder, previous.TitleID, previous.TargetRevision, previous.ServerRevision, previous.State, previous.passRecord, previous.CredentialRevision)
	if err != nil {
		return false, err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return false, err
	}
	if n != 0 && previous.State == ConfirmationPending && next.State == ConfirmationRetry {
		if err := requeueFiles(ctx, tx, next); err != nil {
			return false, err
		}
		var ordinaryHold int
		if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM refresh_held WHERE server_id = ? AND folder = ? AND retry = FALSE", next.ServerID, next.Folder).Scan(&ordinaryHold); err != nil {
			return false, err
		}
		if err := mergeHeldRefresh(ctx, tx, next.ServerID, next.Folder, next.RetryAt, nil); err != nil {
			return false, err
		}
		if ordinaryHold == 0 {
			if _, err := tx.ExecContext(ctx, "UPDATE refresh_held SET retry = TRUE WHERE server_id = ? AND folder = ?", next.ServerID, next.Folder); err != nil {
				return false, err
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	if n != 0 && previous.State == ConfirmationPending && next.State == ConfirmationRetry {
		s.signalRefresh()
	}
	return n != 0, nil
}

// DropConfirmation discards an uncheckable observation without claiming that
// the media server agrees. The same revision and activity fences as a pass
// preserve newer work. Returning true means this caller committed the deletion.
func (s *Store) DropConfirmation(ctx context.Context, previous RefreshConfirmation) (bool, error) {
	result, err := s.db.ExecContext(ctx, `DELETE FROM refresh_confirmations
	 WHERE server_id = ? AND connection_id = ? AND folder = ? AND title_id = ? AND target_revision = ? AND server_revision = ? AND state = ? AND record = ?
	 AND state IN ('pending', 'retry')
	 AND EXISTS (SELECT 1 FROM refresh_targets t WHERE t.connection_id = refresh_confirmations.connection_id AND t.folder = refresh_confirmations.folder AND t.title_id = refresh_confirmations.title_id AND t.revision = refresh_confirmations.target_revision)
	 AND EXISTS (SELECT 1 FROM connections c WHERE c.id = refresh_confirmations.server_id AND c.revision = refresh_confirmations.server_revision AND c.credential_revision = ?)
	 AND NOT EXISTS (SELECT 1 FROM refresh_pending p WHERE p.folder = refresh_confirmations.folder)`,
		previous.ServerID, previous.ConnectionID, previous.Folder, previous.TitleID, previous.TargetRevision, previous.ServerRevision, previous.State, previous.passRecord, previous.CredentialRevision)
	if err != nil {
		return false, err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return false, err
	}
	if n != 0 {
		s.NotifyUI()
	}
	return n != 0, nil
}

// RetryDelivery records one folder's accepted send or missing-path response.
type RetryDelivery struct {
	SentAt time.Time
	Gone   bool
}

// RecordRetrySent saves the delivery's scheduling time and removes this claimed hold
// atomically. New activity/holds cannot be consumed by an old HTTP completion.
func (s *Store) RecordRetrySent(ctx context.Context, server Connection, held HeldRefresh, sentAt time.Time, gone bool, fallbacks map[string]RetryDelivery) (err error) {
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
	if err := currentConnection(ctx, tx, server); err != nil {
		return err
	}
	rows, err := tx.QueryContext(ctx, `SELECT r.record FROM refresh_confirmations r
	 JOIN refresh_targets t ON t.connection_id = r.connection_id AND t.folder = r.folder AND t.title_id = r.title_id AND t.revision = r.target_revision
	 WHERE r.server_id = ? AND r.folder = ? AND r.state = 'retry' AND r.server_revision = ?`, server.ID, held.Folder, server.Revision)
	if err != nil {
		return err
	}
	var records []RefreshConfirmation
	for rows.Next() {
		var data string
		if err := rows.Scan(&data); err != nil {
			return errors.Join(err, rows.Close())
		}
		var r RefreshConfirmation
		if err := json.Unmarshal([]byte(data), &r); err != nil {
			return errors.Join(err, rows.Close())
		}
		records = append(records, r)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return err
	}
	credited := false
	for _, r := range records {
		// Do not re-date a retry already accepted before a sibling's send.
		if held.CoversRetry(r.RetryAt) {
			continue
		}
		delivery := RetryDelivery{SentAt: sentAt, Gone: gone}
		if fallback, ok := fallbacks[r.RetryFolder]; ok {
			delivery = fallback
		}
		r.RetryAt = delivery.SentAt.UTC()
		if delivery.Gone && r.Removal && len(r.Expected) == 0 && len(r.Absent) > 0 {
			r.DailyScanAfter = s.dailyScanAfter(delivery.SentAt)
		}
		data, err := json.Marshal(r)
		if err != nil {
			return err
		}
		result, err := tx.ExecContext(ctx, `UPDATE refresh_confirmations SET record = ? WHERE server_id = ? AND connection_id = ? AND folder = ? AND title_id = ? AND target_revision = ? AND server_revision = ? AND state = 'retry'
		 AND EXISTS (SELECT 1 FROM refresh_held h WHERE h.server_id = ? AND h.folder = ? AND h.revision = ?)`, string(data), r.ServerID, r.ConnectionID, r.Folder, r.TitleID, r.TargetRevision, server.Revision, held.ServerID, held.Folder, held.Revision)
		if err != nil {
			return err
		}
		n, err := result.RowsAffected()
		if err != nil {
			return err
		}
		credited = credited || n > 0
	}
	// A mixed send bypasses retryRefresh. Give its accepted retry the
	// same mapped receipt, atomically with the claimed hold's settlement.
	if credited && !gone && held.MappedFolder != "" {
		if err := saveRetryReceipt(ctx, tx, server, held.MappedFolder, sentAt); err != nil {
			return err
		}
	}
	if err := retireHold(ctx, tx, held); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) dailyScanAfter(sentAt time.Time) time.Time {
	local := sentAt.In(s.location)
	if local.Hour() >= 5 {
		local = local.AddDate(0, 0, 1)
	}
	return time.Date(local.Year(), local.Month(), local.Day(), 5, 0, 0, 0, s.location).UTC()
}
