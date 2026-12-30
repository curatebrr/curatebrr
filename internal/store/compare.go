// SPDX-License-Identifier: GPL-2.0-or-later

package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
	"path"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/curatebrr/curatebrr/internal/evidence"
	"github.com/curatebrr/curatebrr/internal/groups"
)

// LibraryFile is a persisted catalog file observation with exact provider identities.
type LibraryFile struct {
	Identities    []string
	LibraryID     string
	ServerTitleID string // Native Silo ID for title-specific confirmation, never Plex ratingKey.
	Series        bool
	Path          string
	Size          int64
	ObservedAt    time.Time
}

// CompareSource pairs an arr inventory with the snapshot preceding its read.
type CompareSource struct {
	Connection Connection
	Titles     []ArrTitle
	// Before is the stored inventory captured before the live catalog read.
	// A concurrent ingestion write invalidates this comparison.
	Before []ArrTitle
	// Results are the DispatchedResults captured before the live reads.
	Results map[string]bool
	// Inconclusive maps current arr files to server paths by title for unresolved sizes.
	Inconclusive map[int64]map[ArrFile]string
}

// LibraryCompare identifies the completed snapshot and source revisions.
type LibraryCompare struct {
	ServerRevision string
	CompletedAt    time.Time
	LocalDate      string
	Sources        map[string]int64
	Gaps           []CompareGap
}

type rowsReader interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

// LibraryCompareAttempt returns the unfinished attempt and whether a connection
// edit interrupted it. An unfinished attempt stays eligible until success; only
// an interruption bypasses the ordinary failure backoff.
func (s *Store) LibraryCompareAttempt(ctx context.Context, server Connection) (time.Time, bool, error) {
	var at, credentialRevision string
	err := s.db.QueryRowContext(ctx, `SELECT attempted_at, credential_revision FROM library_compare_attempts WHERE server_id = ?`, server.ID).Scan(&at, &credentialRevision)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, false, nil
	}
	if err != nil {
		return time.Time{}, false, err
	}
	interrupted := credentialRevision != server.CredentialRevision
	when, err := time.Parse(time.RFC3339Nano, at)
	return when, interrupted, err
}

// RecordLibraryCompareAttempt precedes catalog HTTP so failures and interrupted
// attempts retain their retry cadence across restarts.
func (s *Store) RecordLibraryCompareAttempt(ctx context.Context, server Connection, at time.Time) (err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer rollbackConnection(tx, &err)
	if err := currentConnection(ctx, tx, server); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO library_compare_attempts (server_id,credential_revision,attempted_at) VALUES (?,?,?)
	 ON CONFLICT(server_id) DO UPDATE SET credential_revision=excluded.credential_revision,attempted_at=excluded.attempted_at`, server.ID, server.CredentialRevision, at.UTC().Format(time.RFC3339Nano)); err != nil {
		return err
	}
	return tx.Commit()
}

// CompleteLibraryCompareAttempt clears only the matching completed attempt.
func (s *Store) CompleteLibraryCompareAttempt(ctx context.Context, server Connection, at time.Time) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM library_compare_attempts WHERE server_id = ? AND credential_revision = ? AND attempted_at = ?
 AND EXISTS (SELECT 1 FROM connections c WHERE c.id = server_id AND c.revision = ? AND c.credential_revision = library_compare_attempts.credential_revision)`, server.ID, server.CredentialRevision, at.UTC().Format(time.RFC3339Nano), server.Revision)
	return err
}

// LibraryCompare returns the last completed server snapshot, or nil when absent.
func (s *Store) LibraryCompare(ctx context.Context, serverID string) (*LibraryCompare, error) {
	return libraryCompare(ctx, s.db, serverID)
}

func libraryCompare(ctx context.Context, db rowsReader, serverID string) (*LibraryCompare, error) {
	var p LibraryCompare
	var at, sources string
	err := db.QueryRowContext(ctx, `SELECT server_revision, completed_at, local_date, sources FROM library_compares WHERE server_id = ?`, serverID).Scan(&p.ServerRevision, &at, &p.LocalDate, &sources)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	p.CompletedAt, err = time.Parse(time.RFC3339Nano, at)
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal([]byte(sources), &p.Sources); err != nil {
		return nil, err
	}
	p.Gaps, err = readCompareGaps(ctx, db, serverID, at)
	return &p, err
}

// LibraryFiles returns stored file observations without reading media servers.
func (s *Store) LibraryFiles(ctx context.Context, serverID string) ([]LibraryFile, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT library_id,path,size,observed_at,identities,series FROM library_files WHERE server_id = ? ORDER BY library_id,path`, serverID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	all := []LibraryFile{}
	for rows.Next() {
		var f LibraryFile
		var at string
		var identities string
		if err := rows.Scan(&f.LibraryID, &f.Path, &f.Size, &at, &identities, &f.Series); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(identities), &f.Identities); err != nil {
			return nil, err
		}
		f.ObservedAt, err = time.Parse(time.RFC3339Nano, at)
		if err != nil {
			return nil, err
		}
		all = append(all, f)
	}
	return all, rows.Err()
}

const insertLibraryIdentity = `INSERT INTO library_file_identities (server_id,series,identity,library_id,path)
 VALUES (?,?,?,?,?) ON CONFLICT (server_id,series,identity,library_id,path) DO NOTHING`

func indexLibraryFile(ctx context.Context, stmt *sql.Stmt, serverID string, file LibraryFile) error {
	for _, id := range file.Identities {
		if _, err := stmt.ExecContext(ctx, serverID, file.Series, id, file.LibraryID, file.Path); err != nil {
			return err
		}
	}
	return nil
}

func backfillLibraryIdentities(ctx context.Context, tx *sql.Tx) error {
	stmt, err := tx.PrepareContext(ctx, insertLibraryIdentity)
	if err != nil {
		return err
	}
	defer stmt.Close()
	rows, err := tx.QueryContext(ctx, `SELECT server_id,library_id,path,series,identities FROM library_files`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var serverID string
		var file LibraryFile
		var ids []byte
		if err := rows.Scan(&serverID, &file.LibraryID, &file.Path, &file.Series, &ids); err != nil {
			return err
		}
		if err := json.Unmarshal(ids, &file.Identities); err != nil {
			return err
		}
		if err := indexLibraryFile(ctx, stmt, serverID, file); err != nil {
			return err
		}
	}
	return rows.Err()
}

// A library still expected to list files keeps the ones it last listed.
func replaceLibraryFiles(ctx context.Context, tx *sql.Tx, serverID string, files []LibraryFile, at time.Time) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM library_files WHERE server_id = ? AND library_id NOT IN (
	 SELECT g.library_id FROM library_compare_gaps g WHERE g.server_id = library_files.server_id AND g.connection_id = g.server_id AND g.expected = TRUE)`, serverID); err != nil {
		return err
	}
	insert, err := tx.PrepareContext(ctx, `INSERT INTO library_files (server_id,library_id,path,size,observed_at,identities,series) VALUES (?,?,?,?,?,?,?)`)
	if err != nil {
		return err
	}
	defer insert.Close()
	index, err := tx.PrepareContext(ctx, insertLibraryIdentity)
	if err != nil {
		return err
	}
	defer index.Close()
	observed := at.UTC().Format(time.RFC3339Nano)
	for _, file := range files {
		file.Path = path.Clean(file.Path)
		ids, err := json.Marshal(file.Identities)
		if err != nil {
			return err
		}
		if _, err := insert.ExecContext(ctx, serverID, file.LibraryID, file.Path, file.Size, observed, string(ids), file.Series); err != nil {
			return err
		}
		if err := indexLibraryFile(ctx, index, serverID, file); err != nil {
			return err
		}
	}
	return nil
}

// SaveLibraryCompare commits a complete catalog snapshot, terminal observations,
// normal-flow targets and summary together. Partial or obsolete reads do nothing.
func (s *Store) SaveLibraryCompare(ctx context.Context, server Connection, sources []CompareSource, files []LibraryFile, observations []RefreshConfirmation, first bool, at time.Time, localDate string, summary json.RawMessage, eventID string) (err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer rollbackConnection(tx, &err)
	if err := currentConnection(ctx, tx, server); err != nil {
		return err
	}
	rt, err := s.runtimeHistory(ctx, tx)
	if err != nil {
		return err
	}
	if !rt.currentRefresh(ctx) || !rt.Allows(groups.Refreshes, server.ID) || !rt.Option(groups.Refreshes, groups.Comparison) {
		return ErrPaused
	}
	first = first || rt.Option(groups.Refreshes, groups.ReportOnly)
	last, err := libraryCompare(ctx, tx, server.ID)
	if err != nil {
		return err
	}
	answers := NewCompareAnswers(server, sources, files)
	if err := answers.readBefore(ctx, tx); err != nil {
		return err
	}
	generations := map[string]int64{}
	for _, source := range sources {
		c := source.Connection
		if !rt.Allows(groups.Refreshes, c.ID) {
			return ErrPaused
		}
		if err := currentConnection(ctx, tx, c); err != nil {
			return err
		}
		var revision int64
		if err := tx.QueryRowContext(ctx, `SELECT arr_removal_revision FROM connections WHERE id = ?`, c.ID).Scan(&revision); err != nil {
			return err
		}
		if revision != c.ArrRemovalRevision {
			return ErrArrPollStale
		}
		// Compare the stored per-title representation, including its order, rather
		// than taking a lock while remote catalog calls are in flight.
		rows, err := tx.QueryContext(ctx, `SELECT arr_id,title_key,name,path,external_id,files,removed FROM arr_titles WHERE connection_id = ? ORDER BY arr_id`, c.ID)
		if err != nil {
			return err
		}
		before := []ArrTitle{}
		for rows.Next() {
			var t ArrTitle
			var data string
			if err := rows.Scan(&t.ID, &t.Key, &t.Name, &t.Path, &t.ExternalID, &data, &t.Removed); err != nil {
				return errors.Join(err, rows.Close())
			}
			if err := json.Unmarshal([]byte(data), &t.Files); err != nil {
				return errors.Join(err, rows.Close())
			}
			before = append(before, t)
		}
		if err := errors.Join(rows.Err(), rows.Close()); err != nil {
			return err
		}
		a, _ := json.Marshal(before)
		b, _ := json.Marshal(source.Before)
		if string(a) != string(b) {
			return ErrArrPollStale
		}
		generations[c.ID] = c.ArrGeneration
		if source.emptied() {
			continue
		}
		snapshot, err := arrTitlesForSnapshot(ctx, tx, c.ID, source.Titles)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE arr_titles SET removed = 1, files = '[]' WHERE connection_id = ?`, c.ID); err != nil {
			return err
		}
		for _, t := range snapshot {
			if err := saveArrTitle(ctx, tx, c.ID, t); err != nil {
				return err
			}
		}
	}
	// A first answer is recorded without queuing refreshes.
	stateOnly := make(map[compareKey]bool, len(observations))
	introduces := last.introduces(server, sources)
	for _, r := range observations {
		stateOnly[compareKey{r.ConnectionID, r.Folder, r.TitleID}] = first || introduces(r)
	}
	// Retain open mismatches until they disappear from a fresh catalog. Replacing
	// them here would turn the owner's backlog into new automatic refresh work.
	previous, err := compareConfirmations(ctx, tx, answers, stateOnly, at)
	if err != nil {
		return err
	}
	// A complete fresh catalog supersedes absence assertions for files that
	// disappeared or were adopted by an arr. Keep still-unknown targets and
	// their in-flight passes; retire only assertions this compare disproves.
	rows, err := tx.QueryContext(ctx, `SELECT t.folder,t.title_id,t.compare_record,EXISTS (SELECT 1 FROM refresh_confirmations r
	 WHERE r.server_id = t.connection_id AND r.connection_id = t.connection_id AND r.folder = t.folder AND r.title_id = t.title_id AND r.target_revision = t.revision AND r.state IN ('confirmed','deleted','sent'))
	 FROM refresh_targets t WHERE t.connection_id = ? AND t.compare_record <> ''`, server.ID)
	if err != nil {
		return err
	}
	type obsoleteTarget struct {
		folder  string
		titleID int64
	}
	var obsolete []obsoleteTarget
	currentUnknown := make(map[obsoleteTarget]bool)
	currentKnownFolder := make(map[string]bool)
	for _, r := range observations {
		if r.ConnectionID == server.ID {
			currentUnknown[obsoleteTarget{r.Folder, r.TitleID}] = true
		} else {
			currentKnownFolder[r.Folder] = true
		}
	}
	open := map[string]bool{}
	for _, r := range previous {
		if r.Origin == "compare" && r.State == ConfirmationMismatch {
			open[r.LibraryID] = true
		}
	}
	for rows.Next() {
		var target obsoleteTarget
		var data string
		var settled bool
		if err := rows.Scan(&target.folder, &target.titleID, &data, &settled); err != nil {
			return errors.Join(err, rows.Close())
		}
		if currentUnknown[target] {
			continue
		}
		var queued RefreshConfirmation
		if err := json.Unmarshal([]byte(data), &queued); err != nil {
			return errors.Join(err, rows.Close())
		}
		if answers.undecided(queued) {
			open[queued.LibraryID] = open[queued.LibraryID] || !settled
		} else {
			obsolete = append(obsolete, target)
		}
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return err
	}
	for _, target := range obsolete {
		if _, err := tx.ExecContext(ctx, `DELETE FROM refresh_targets WHERE connection_id = ? AND folder = ? AND title_id = ?`, server.ID, target.folder, target.titleID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM refresh_confirmations WHERE server_id = ? AND connection_id = ? AND folder = ? AND title_id = ?`, server.ID, server.ID, target.folder, target.titleID); err != nil {
			return err
		}
		// A mixed hold still belongs to its ordinary dispatch/retry owner.
		if !currentKnownFolder[target.folder] {
			if _, err := tx.ExecContext(ctx, `DELETE FROM refresh_held WHERE server_id = ? AND folder = ? AND compare_only = TRUE
			 AND NOT EXISTS (SELECT 1 FROM refresh_targets t WHERE t.connection_id = refresh_held.server_id AND t.folder = refresh_held.folder AND t.compare_record <> '')`, server.ID, target.folder); err != nil {
				return err
			}
		}
	}
	gaps, err := answers.gaps(ctx, tx, last, open)
	if err != nil {
		return err
	}
	if err := saveCompareGaps(ctx, tx, server.ID, at, gaps); err != nil {
		return err
	}
	if err := replaceLibraryFiles(ctx, tx, server.ID, files, at); err != nil {
		return err
	}
	for _, r := range observations {
		first := stateOnly[compareKey{r.ConnectionID, r.Folder, r.TitleID}]
		old, exists := previous[compareKey{r.ConnectionID, r.Folder, r.TitleID}]
		if exists && !old.Superseded && old.TargetRevision != "" && old.State == ConfirmationMismatch && compareDifferenceCovered(old.Title.Files, old.Absent, r) {
			if old.Origin != "compare" {
				// A catalog cannot rewrite evidence from a sent refresh.
				continue
			}
			expected, seen := unresolvedFiles(answers.unread, old)
			old.Expected = slices.Concat(r.Expected, expected)
			r.Seen = append(r.Seen, seen...)
			old.Seen, old.Difference = r.Seen, r.Difference
			if err := updateComparison(ctx, tx, old); err != nil {
				return err
			}
			continue
		}
		if !first {
			active, err := prepareCompareTarget(ctx, tx, server, sources, r, old)
			if err != nil {
				return err
			}
			if active {
				continue
			}
		}
		if !first && r.ConnectionID == server.ID {
			r.TargetRevision = rand.Text()
			data, err := json.Marshal(r)
			if err != nil {
				return err
			}
			absent, err := json.Marshal(r.Absent)
			if err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO refresh_targets (connection_id,folder,title_id,revision,absent,removal,fallback_folder,compare_record) VALUES (?,?,?,?,?,?,?,?)
			 ON CONFLICT(connection_id,folder,title_id) DO UPDATE SET revision=excluded.revision,absent=excluded.absent,removal=excluded.removal,fallback_folder=excluded.fallback_folder,compare_record=excluded.compare_record`, server.ID, r.Folder, r.TitleID, r.TargetRevision, string(absent), r.Removal, r.RetryFolder, string(data)); err != nil {
				return err
			}
			var sharedHold int
			if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM refresh_held WHERE server_id = ? AND folder = ? AND compare_only = FALSE`, server.ID, r.Folder).Scan(&sharedHold); err != nil {
				return err
			}
			if err := mergeHeldRefresh(ctx, tx, server.ID, r.Folder, s.now(), nil); err != nil {
				return err
			}
			if sharedHold == 0 {
				if _, err := tx.ExecContext(ctx, `UPDATE refresh_held SET compare_only = TRUE WHERE server_id = ? AND folder = ?`, server.ID, r.Folder); err != nil {
					return err
				}
			}
			continue
		}
		if !first && r.ConnectionID != server.ID {
			var source Connection
			var before []ArrFile
			for _, s := range sources {
				if s.Connection.ID == r.ConnectionID {
					source = s.Connection
					for _, title := range s.Before {
						if title.ID == r.TitleID {
							before = title.Files
							break
						}
					}
					break
				}
			}
			var targets int
			if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM refresh_targets WHERE connection_id = ? AND folder = ? AND title_id = ?`, r.ConnectionID, r.Folder, r.TitleID).Scan(&targets); err != nil {
				return err
			}
			// The desired arr inventory is shared by servers. Reuse its current
			// target so another server's compare cannot invalidate an active pass.
			if targets == 0 || !compareDifferenceCovered(before, r.Absent, r) || !old.retryCovers(r) {
				event := ArrEvent{TitleID: r.TitleID}
				if err := queueConfirmationTarget(ctx, tx, source, event, r.Folder, r.Absent, r.RetryFolder, r.Removal); err != nil {
					return err
				}
			}
			var ordinary int
			if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM refresh_pending WHERE connection_id = ? AND folder = ? AND compare_only = FALSE`, r.ConnectionID, r.Folder).Scan(&ordinary); err != nil {
				return err
			}
			if err := s.queueFolder(ctx, tx, rt, r.ConnectionID, r.Folder, "", at); err != nil {
				return err
			}
			if ordinary == 0 {
				if _, err := tx.ExecContext(ctx, `UPDATE refresh_pending SET compare_only = TRUE WHERE connection_id = ? AND folder = ?`, r.ConnectionID, r.Folder); err != nil {
					return err
				}
			}
			continue
		}
		// A state-only observation is current even when it has no queued target.
		// An empty revision is reserved for detached history.
		if r.TargetRevision == "" {
			r.TargetRevision = "compare"
		}
		r.carryConfirmedFiles(old)
		replaces, err := r.replaceConfirmation(ctx, tx, server, old)
		if err != nil {
			return err
		}
		data, err := json.Marshal(r)
		if err != nil {
			return err
		}
		// A report-only comparison can supply fresh evidence after a rejected
		// replacement. Preserve live passes and reservations, just as before.
		if _, err := tx.ExecContext(ctx, `INSERT INTO refresh_confirmations (server_id,connection_id,folder,title_id,target_revision,server_revision,record,state,origin)
		 VALUES (?,?,?,?,?,?,?,?,?) ON CONFLICT(server_id,connection_id,folder,title_id) DO UPDATE SET
		 target_revision=excluded.target_revision, server_revision=excluded.server_revision,
		 record=excluded.record, state=excluded.state, origin=excluded.origin
		 WHERE ? OR refresh_confirmations.target_revision = '' OR EXISTS (
		  SELECT 1 FROM refresh_targets t WHERE t.connection_id = refresh_confirmations.connection_id
		  AND t.folder = refresh_confirmations.folder AND t.title_id = refresh_confirmations.title_id
		  AND t.revision <> refresh_confirmations.target_revision)`, server.ID, r.ConnectionID, r.Folder, r.TitleID, r.TargetRevision, server.Revision, string(data), r.State, "compare", replaces); err != nil {
			return err
		}
	}
	data, err := json.Marshal(generations)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO library_compares (server_id,server_revision,completed_at,local_date,sources) VALUES (?,?,?,?,?) ON CONFLICT(server_id) DO UPDATE SET server_revision=excluded.server_revision,completed_at=excluded.completed_at,local_date=excluded.local_date,sources=excluded.sources`, server.ID, server.Revision, at.UTC().Format(time.RFC3339Nano), localDate, string(data)); err != nil {
		return err
	}
	if len(summary) > 0 {
		if _, err := tx.ExecContext(ctx, `INSERT INTO compare_summaries (server_id,event_id,summary) VALUES (?,?,?) ON CONFLICT DO NOTHING`, server.ID, eventID, string(summary)); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.signalRefresh()
	return nil
}

type compareKey struct {
	connectionID, folder string
	titleID              int64
}

func compareDifferenceCovered(expected []ArrFile, absent []string, r RefreshConfirmation) bool {
	for _, f := range r.Expected {
		if !slices.Contains(expected, f) {
			return false
		}
	}
	for _, name := range r.Absent {
		if !slices.Contains(absent, name) {
			return false
		}
	}
	return true
}

// retiredRevision marks a confirmation whose files are gone from both sides. The
// rest of the value still names the delivery, so no refresh becomes owed again.
const retiredRevision = "retired:"

// Catalog-owned observations are retired here. A dispatched result keeps its
// transition rules until this comparison finds a missed file or proves that a
// confirmed one is gone from both sides.
func compareConfirmations(ctx context.Context, tx *sql.Tx, answers CompareAnswers, stateOnly map[compareKey]bool, at time.Time) (map[compareKey]RefreshConfirmation, error) {
	server, compared := answers.server, answers.sources
	detached := slices.Contains(slices.Collect(maps.Values(stateOnly)), true)
	rows, err := tx.QueryContext(ctx, `SELECT r.record,r.state,r.target_revision,
      CASE WHEN r.state = 'mismatch' THEN `+supersedingFiles+` END
      FROM refresh_confirmations r WHERE r.server_id = ? AND (r.target_revision <> '' OR ?)`, server.ID, detached)
	if err != nil {
		return nil, err
	}
	previous := map[compareKey]RefreshConfirmation{}
	var obsolete, retired, gone, revived []compareKey
	var returned []RefreshConfirmation
	catalog := sync.OnceValue(answers.catalog)
	retireComparison := func(key compareKey, r RefreshConfirmation) {
		switch {
		case r.Earlier != nil:
			if settled, read := r.settleConfirmation(server, catalog(), at); read {
				returned = append(returned, settled)
			}
		case len(r.FileConfirmedAt) != 0:
			retired = append(retired, key)
		default:
			obsolete = append(obsolete, key)
		}
	}
	var narrowed, unproven []RefreshConfirmation
	for rows.Next() {
		var data, revision string
		var state ConfirmationState
		var files sql.NullString
		if err := rows.Scan(&data, &state, &revision, &files); err != nil {
			return nil, errors.Join(err, rows.Close())
		}
		var r RefreshConfirmation
		if err := json.Unmarshal([]byte(data), &r); err != nil {
			return nil, errors.Join(err, rows.Close())
		}
		if state == ConfirmationPending && (r.State == ConfirmationConfirmed || r.State == ConfirmationMismatch) {
			original := r
			r.CatalogRetry = &original
		}
		r.State, r.TargetRevision = state, revision
		r.Superseded = files.Valid && !unchangedMismatch(r, files)
		key := compareKey{r.ConnectionID, r.Folder, r.TitleID}
		first, current := stateOnly[key]
		if revision == "" || r.ServerRevision != server.Revision {
			// The hold still owes a reserved refresh after an edit.
			if revision != "" && r.Origin == "compare" && state == ConfirmationMismatch {
				retireComparison(key, r)
			}
			// An edited server cannot supply current proof. A state-only
			// replacement still needs the dates of unchanged files, just
			// like a delivery accepted after the edit.
			if first {
				r.TargetRevision = ""
				previous[key] = r
			}
			continue
		}
		if delivery, ok := strings.CutPrefix(revision, retiredRevision); ok {
			r.TargetRevision = delivery
			if !current {
				if !answers.undecided(r) {
					unproven = append(unproven, r)
				}
				continue
			}
			revived = append(revived, key)
		}
		comparedResult := r.Origin == "compare" && r.Earlier != nil || r.Origin == "" && knownResult(compared, r.ConnectionID, data)
		if !current && comparedResult && state == ConfirmationConfirmed && r.goneFrom(answers, catalog()) {
			gone = append(gone, key)
			if r.Origin == "" {
				previous[key] = r
			}
			continue
		}
		if r.Origin == "compare" {
			if !current && !answers.undecided(r) {
				if r.Earlier != nil && state != ConfirmationMismatch && state != ConfirmationConfirmed {
					continue
				}
				if r.Earlier != nil && state == ConfirmationConfirmed {
					// A comparison supplied this proof, so a returned old path ends it.
					renewed, earlier := r, r
					renewed.Earlier = &earlier
					if strings.HasPrefix(r.TargetRevision, "compare:") {
						renewed.TargetRevision, earlier.TargetRevision = "compare", ""
					}
					if settled, read := renewed.settleConfirmation(server, catalog(), at); read && settled.Difference == OldPathPresent && settled.State == ConfirmationMismatch {
						returned = append(returned, settled)
					}
					continue
				}
				expected, seen := unresolvedFiles(answers.unread, r)
				if len(expected) == 0 {
					retireComparison(key, r)
				} else if len(expected) < len(r.Expected) || len(seen) > len(r.Seen) {
					r.Expected, r.Seen = expected, seen
					r.Difference = "size differs"
					narrowed = append(narrowed, r)
				}
				continue
			}
			// Report only shows this difference without repairing it, so the
			// first normal comparison still has to queue the repair.
			if current && !first && r.Earlier != nil && state == ConfirmationMismatch {
				returned = append(returned, *r.Earlier)
				if r.Earlier.ServerRevision != server.Revision {
					continue
				}
				r = *r.Earlier
			}
		}
		if r.Origin == "" && !current && comparedResult && state == ConfirmationMismatch && !r.Superseded && !answers.undecided(r) {
			unproven = append(unproven, r)
		}
		previous[key] = r
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, err
	}
	for _, r := range narrowed {
		if err := updateComparison(ctx, tx, r); err != nil {
			return nil, err
		}
	}
	for _, r := range returned {
		if err := returnConfirmation(ctx, tx, r); err != nil {
			return nil, err
		}
	}
	for _, r := range unproven {
		if err := confirmFound(ctx, tx, server, compared, catalog(), r, at); err != nil {
			return nil, err
		}
	}
	for _, key := range retired {
		if _, err := tx.ExecContext(ctx, `UPDATE refresh_confirmations SET target_revision = ''
		 WHERE server_id = ? AND connection_id = ? AND folder = ? AND title_id = ?`, server.ID, key.connectionID, key.folder, key.titleID); err != nil {
			return nil, err
		}
	}
	for _, key := range gone {
		if _, err := tx.ExecContext(ctx, `UPDATE refresh_confirmations SET target_revision = ? || target_revision
		 WHERE server_id = ? AND connection_id = ? AND folder = ? AND title_id = ?`, retiredRevision, server.ID, key.connectionID, key.folder, key.titleID); err != nil {
			return nil, err
		}
	}
	for _, key := range revived {
		if _, err := tx.ExecContext(ctx, `UPDATE refresh_confirmations SET target_revision = ?
		 WHERE server_id = ? AND connection_id = ? AND folder = ? AND title_id = ?`, previous[key].TargetRevision, server.ID, key.connectionID, key.folder, key.titleID); err != nil {
			return nil, err
		}
	}
	for _, key := range obsolete {
		if _, err := tx.ExecContext(ctx, `DELETE FROM refresh_confirmations WHERE server_id = ? AND connection_id = ? AND folder = ? AND title_id = ?`, server.ID, key.connectionID, key.folder, key.titleID); err != nil {
			return nil, err
		}
	}
	return previous, nil
}

func (r *RefreshConfirmation) replaceConfirmation(ctx context.Context, tx *sql.Tx, server Connection, old RefreshConfirmation) (bool, error) {
	if old.Earlier != nil && old.State == ConfirmationMismatch {
		r.Earlier = old.Earlier
		if old.Earlier.TargetRevision != "" {
			r.TargetRevision = old.Earlier.TargetRevision
		}
		return true, nil
	}
	// After a library edit the pass that found a miss no longer shows it.
	stale := old.State == ConfirmationMismatch && old.Origin == "" && old.ServerRevision != server.Revision
	// An unmeasured Plex receipt is Unknown, so newer catalogs already answer it.
	if old.State != ConfirmationConfirmed && !stale || old.TargetRevision != "" && old.ServerRevision == server.Revision && server.Kind == "plex" && !old.Measured() {
		return false, nil
	}
	r.Earlier = &old
	err := tx.QueryRowContext(ctx, `SELECT r.target_revision FROM refresh_confirmations r
	 JOIN refresh_targets t ON t.connection_id = r.connection_id AND t.folder = r.folder AND t.title_id = r.title_id AND t.revision = r.target_revision
	 WHERE r.server_id = ? AND r.connection_id = ? AND r.folder = ? AND r.title_id = ?`,
		server.ID, r.ConnectionID, r.Folder, r.TitleID).Scan(&old.TargetRevision)
	if errors.Is(err, sql.ErrNoRows) {
		// Newer work owns the target. This record must not claim its delivery.
		old.TargetRevision = ""
		return true, nil
	}
	if err != nil {
		return false, err
	}
	// The target revision also records this title's delivery, so another
	// title's refresh in the folder does not start a new cycle.
	r.TargetRevision = old.TargetRevision
	return true, nil
}

// settleConfirmation decides what follows a difference that this comparison no
// longer reports. It returns false when the comparison did not read the title.
func (r RefreshConfirmation) settleConfirmation(server Connection, catalog ConfirmationCatalog, at time.Time) (RefreshConfirmation, bool) {
	earlier := *r.Earlier
	current, read := catalog.Current[CatalogTitle{r.ConnectionID, r.TitleID}]
	if !read {
		return earlier, false
	}
	result := evidence.Match
	if len(earlier.Expected) == 0 {
		result = evidence.Missing
	}
	// A newer import can want more files than the earlier receipt did.
	var added []ArrFile
	for name, size := range current {
		known := slices.ContainsFunc(earlier.Expected, func(f ArrFile) bool { return path.Clean(f.Path) == name })
		if !known && withinFolder(name, r.Folder) && server.VideoLibrary(server.Mapping.Apply(name)) != "" {
			added = append(added, ArrFile{Path: name, Size: size})
		}
	}
	slices.SortFunc(added, func(a, b ArrFile) int { return strings.Compare(a.Path, b.Path) })
	expected := slices.Concat(earlier.Expected, added)
	var library string
	seen := make([]ArrFile, 0, len(expected))
	for i, file := range expected {
		wanted, assigned := current[path.Clean(file.Path)]
		name := server.Mapping.Apply(file.Path)
		library = server.VideoLibrary(name)
		size, exists := catalog.Sizes[CatalogPath{LibraryID: library, Path: name}]
		if i < len(earlier.Expected) && file.Size <= 0 {
			result = evidence.Missing
		}
		found := evidence.Compare(file.Size, size, exists).Combine(evidence.Compare(file.Size, wanted, assigned))
		result = result.Combine(found)
		if found == evidence.Unknown {
			size = 0
		}
		seen = append(seen, ArrFile{Path: name, Size: size})
	}
	remaining, covered := catalog.remaining(server, earlier.Absent, seen)
	if !covered {
		result = evidence.Missing
	}
	switch {
	case result != evidence.Missing && len(remaining) > 0:
		// The files are here, but the server still lists what they replaced.
		r.State, r.ServerRevision, r.LibraryID = ConfirmationMismatch, server.Revision, library
		r.Expected, r.Absent, r.Seen, r.Difference = expected, earlier.Absent, slices.Concat(seen, remaining), OldPathPresent
		r.FinishedAt = at.UTC()
		return r, true
	case result == evidence.Unknown:
		r.ServerRevision, r.LibraryID = server.Revision, library
		r.Expected, r.Absent, r.Seen, r.Difference = expected, nil, seen, "size differs"
		return r, true
	case result != evidence.Match:
		earlier.TargetRevision = ""
	case earlier.ServerRevision != server.Revision || earlier.TargetRevision == "":
		if earlier.TargetRevision == "" {
			earlier.TargetRevision = "compare"
		}
		earlier.Earlier = r.Earlier
		earlier.carryConfirmedFiles(*r.Earlier)
		earlier.Origin = "compare"
		earlier.Expected, earlier.Title.Files = expected, slices.Concat(earlier.Title.Files, added)
		earlier.ServerRevision, earlier.LibraryID, earlier.Seen = server.Revision, library, seen
		earlier.FirstSentAt, earlier.RetryAt, earlier.DailyScanAfter = time.Time{}, time.Time{}, time.Time{}
		earlier.MarkConfirmed(at.UTC())
	}
	return earlier, true
}

// DispatchedResults returns the exact records of a server's confirmed and missed refreshes.
// SaveLibraryCompare settles only records its caller read before the catalogs.
func (s *Store) DispatchedResults(ctx context.Context, serverID, connectionID string) (map[string]bool, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT record FROM refresh_confirmations
	 WHERE server_id = ? AND connection_id = ? AND origin = '' AND state IN ('confirmed', 'mismatch')`, serverID, connectionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	results := map[string]bool{}
	for rows.Next() {
		var record string
		if err := rows.Scan(&record); err != nil {
			return nil, err
		}
		results[record] = true
	}
	return results, rows.Err()
}

func knownResult(compared []CompareSource, connectionID, record string) bool {
	return slices.ContainsFunc(compared, func(s CompareSource) bool { return s.Connection.ID == connectionID && s.Results[record] })
}

func confirmFound(ctx context.Context, tx *sql.Tx, server Connection, compared []CompareSource, catalog ConfirmationCatalog, r RefreshConfirmation, at time.Time) error {
	var target, encoded string
	err := tx.QueryRowContext(ctx, `SELECT revision,absent FROM refresh_targets WHERE connection_id = ? AND folder = ? AND title_id = ?`,
		r.ConnectionID, r.Folder, r.TitleID).Scan(&target, &encoded)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if r.State == ConfirmationConfirmed && target != "" && strings.TrimPrefix(r.TargetRevision, "compare:") != target {
		// Newer work owns the title, and its own refresh will confirm it.
		return nil
	}
	var absent []string
	if encoded != "" {
		if err := json.Unmarshal([]byte(encoded), &absent); err != nil {
			return err
		}
	}
	found, ok := r.foundBy(server, compared, catalog, absent)
	if !ok {
		return nil
	}
	if r.TargetRevision != target {
		found.TargetRevision = "compare"
	}
	found.MarkConfirmed(at.UTC())
	return returnConfirmation(ctx, tx, found)
}

// answeredBy reports whether the arr listed any title and each confirmed file's
// library listed any file. An empty answer cannot prove that a file is gone.
func (r RefreshConfirmation) answeredBy(answers CompareAnswers) bool {
	return slices.ContainsFunc(answers.sources, func(s CompareSource) bool { return s.Connection.ID == r.ConnectionID && len(s.Titles) > 0 }) &&
		!slices.ContainsFunc(r.Expected, func(f ArrFile) bool { return !answers.Listed(answers.library(f)) })
}

// goneFrom reports whether the title has no file left in the folder and the
// server lists none of the files it confirmed there. A path outside the
// recorded evidence means the mapping changed, which proves nothing.
// A Plex receipt without file sizes stays, as newer catalogs already answer it.
func (r RefreshConfirmation) goneFrom(answers CompareAnswers, catalog ConfirmationCatalog) bool {
	server := answers.server
	title := CatalogTitle{r.ConnectionID, r.TitleID}
	files, read := catalog.Current[title]
	if !read && !answers.bare[title] || unavailableCompareTitle(answers.sources, r.ConnectionID, r.TitleID, r.Folder) || len(r.Expected) == 0 || r.inconclusive(server) {
		return false
	}
	for _, file := range r.Expected {
		name := server.Mapping.Apply(file.Path)
		_, listed := catalog.Sizes[CatalogPath{LibraryID: server.VideoLibrary(name), Path: name}]
		if listed || !slices.ContainsFunc(r.Seen, func(f ArrFile) bool { return path.Clean(f.Path) == name }) {
			return false
		}
	}
	for name := range files {
		if withinFolder(name, r.Folder) {
			return false
		}
	}
	return r.answeredBy(answers)
}

func (r RefreshConfirmation) foundBy(server Connection, compared []CompareSource, catalog ConfirmationCatalog, absent []string) (RefreshConfirmation, bool) {
	if len(r.Expected) == 0 || r.inconclusive(server) {
		return r, false
	}
	earlier, found := r, r
	earlier.TargetRevision = ""
	found.Earlier, found.Origin, found.Difference = &earlier, "compare", ""
	found.FirstSentAt, found.RetryAt, found.DailyScanAfter = time.Time{}, time.Time{}, time.Time{}
	found.Title.Files, found.Expected, found.Seen = currentFiles(compared, r), nil, nil
	for _, file := range found.Title.Files {
		if !withinFolder(file.Path, r.Folder) {
			continue
		}
		name := server.Mapping.Apply(file.Path)
		library := server.VideoLibrary(name)
		expected := slices.ContainsFunc(r.Expected, func(f ArrFile) bool { return path.Clean(f.Path) == path.Clean(file.Path) })
		if library == "" && !expected {
			continue
		}
		size, exists := catalog.Sizes[CatalogPath{LibraryID: library, Path: name}]
		if evidence.Compare(file.Size, size, exists) != evidence.Match {
			return r, false
		}
		found.LibraryID = library
		found.Expected = append(found.Expected, file)
		found.Seen = append(found.Seen, ArrFile{Path: name, Size: size})
	}
	old := slices.Concat(r.Absent, absent)
	remaining, covered := catalog.remaining(server, old, found.Seen)
	if len(found.Expected) == 0 || !covered || len(remaining) > 0 {
		return r, false
	}
	found.Absent = slices.DeleteFunc(old, func(name string) bool {
		return slices.ContainsFunc(found.Expected, func(f ArrFile) bool { return withinFolder(f.Path, name) })
	})
	slices.Sort(found.Absent)
	found.Absent = slices.Compact(found.Absent)
	found.carryConfirmedFiles(earlier)
	return found, true
}

func (r RefreshConfirmation) inconclusive(server Connection) bool {
	expected, absent := slices.Clone(r.Expected), slices.Clone(r.Absent)
	for i := range expected {
		expected[i].Path = server.Mapping.Apply(expected[i].Path)
	}
	for i := range absent {
		absent[i] = server.Mapping.Apply(absent[i])
	}
	return r.Observation(server).Check(expected, absent) == evidence.Unknown
}

func currentFiles(compared []CompareSource, r RefreshConfirmation) []ArrFile {
	for _, source := range compared {
		if source.Connection.ID != r.ConnectionID {
			continue
		}
		for _, title := range source.Titles {
			if title.ID == r.TitleID && !title.Removed {
				return title.Files
			}
		}
	}
	return nil
}

// remaining returns the files still listed at or under the old paths, apart
// from the files that replaced them. It returns false when the selected
// libraries do not cover an old path, so its absence cannot be proven.
func (c ConfirmationCatalog) remaining(server Connection, absent []string, current []ArrFile) (files []ArrFile, covered bool) {
	for _, old := range absent {
		name := server.Mapping.Apply(old)
		if server.VideoLibrary(name) == "" {
			return nil, false
		}
		for listed, size := range c.Sizes {
			if withinFolder(listed.Path, name) && !slices.ContainsFunc(current, func(f ArrFile) bool { return path.Clean(f.Path) == listed.Path }) {
				files = append(files, ArrFile{Path: listed.Path, Size: size})
			}
		}
	}
	slices.SortFunc(files, func(a, b ArrFile) int { return strings.Compare(a.Path, b.Path) })
	return files, true
}

func (a CompareAnswers) catalog() ConfirmationCatalog {
	catalog := ConfirmationCatalog{Sizes: make(map[CatalogPath]int64, len(a.files)), Current: map[CatalogTitle]map[string]int64{}}
	for key, file := range a.files {
		catalog.Sizes[key] = file.Size
	}
	for _, source := range a.sources {
		for _, title := range source.Before {
			catalog.Current[CatalogTitle{source.Connection.ID, title.ID}] = nil
		}
		for _, title := range source.Titles {
			if !title.Removed {
				catalog.Current[CatalogTitle{source.Connection.ID, title.ID}] = currentFileSizes(title.Files)
			}
		}
	}
	for _, source := range a.unread {
		for _, title := range source.Titles {
			delete(catalog.Current, CatalogTitle{source.Connection.ID, title.ID})
		}
	}
	return catalog
}

func returnConfirmation(ctx context.Context, tx *sql.Tx, r RefreshConfirmation) error {
	if r.State == ConfirmationConfirmed && r.TargetRevision == "compare" {
		// Name the target this comparison answered without claiming its delivery.
		var target string
		err := tx.QueryRowContext(ctx, `SELECT revision FROM refresh_targets WHERE connection_id = ? AND folder = ? AND title_id = ?`,
			r.ConnectionID, r.Folder, r.TitleID).Scan(&target)
		if err == nil {
			r.TargetRevision += ":" + target
		} else if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
	}
	data, err := json.Marshal(r)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE refresh_confirmations SET record = ?, state = ?, origin = ?, target_revision = ?, server_revision = ?
	 WHERE server_id = ? AND connection_id = ? AND folder = ? AND title_id = ?`,
		string(data), r.State, r.Origin, r.TargetRevision, r.ServerRevision, r.ServerID, r.ConnectionID, r.Folder, r.TitleID)
	return err
}

func updateComparison(ctx context.Context, tx *sql.Tx, r RefreshConfirmation) error {
	data, err := json.Marshal(r)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE refresh_confirmations SET record = ? WHERE server_id = ? AND connection_id = ? AND folder = ? AND title_id = ?`, string(data), r.ServerID, r.ConnectionID, r.Folder, r.TitleID)
	return err
}

// A comparison receipt covers a folder. Retain the last evidence for each
// inconclusive file even as differences in sibling files appear or resolve.
func unresolvedFiles(sources []CompareSource, r RefreshConfirmation) (expected, seen []ArrFile) {
	for _, source := range sources {
		if source.Connection.ID != r.ConnectionID {
			continue
		}
		paths := source.Inconclusive[r.TitleID]
		if len(paths) == 0 {
			break
		}
		sizes := make(map[string]int64, len(r.Seen))
		for _, file := range r.Seen {
			sizes[path.Clean(file.Path)] = file.Size
		}
		for _, file := range r.Expected {
			// An unreported arr size cannot disprove an earlier measurement.
			// A different positive size identifies a replacement at this path.
			key := file
			key.Path = path.Clean(key.Path)
			name, ok := paths[key]
			if !ok {
				name, ok = paths[ArrFile{Path: key.Path}]
			}
			if ok {
				expected = append(expected, file)
				// The current read proves presence. Without a prior size that
				// differs, the file is Unknown.
				size := sizes[name]
				if size == file.Size {
					size = 0
				}
				seen = append(seen, ArrFile{Path: name, Size: size})
			}
		}
		break
	}
	return expected, seen
}

// An unreadable title cannot disprove either its own differences or unknown
// files in its folder. Unknown targets use the server as their connection ID.
func unavailableCompareTitle(sources []CompareSource, connectionID string, titleID int64, folder string) bool {
	for _, source := range sources {
		for _, title := range source.Titles {
			if title.FilesUnavailable && ((source.Connection.ID == connectionID && title.ID == titleID) || withinFolder(folder, title.Path)) {
				return true
			}
		}
	}
	return false
}

// retryCovers reports whether a waiting catalog Retry, if any, was accepted for
// these files. Files that arrived while a list was empty are in the saved arr
// inventory, but the Retry can end without a refresh for them.
func (r RefreshConfirmation) retryCovers(difference RefreshConfirmation) bool {
	if r.CatalogRetry == nil {
		return true
	}
	for _, f := range difference.Expected {
		if !slices.ContainsFunc(r.CatalogRetry.Expected, func(want ArrFile) bool {
			return path.Clean(want.Path) == path.Clean(f.Path) && (want.Size <= 0 || want.Size == f.Size)
		}) {
			return false
		}
	}
	return true
}

// prepareCompareTarget returns whether the existing work covers the difference.
// Retire disproven observations on this server only. The shared target may
// still be in use by another server's pass.
func prepareCompareTarget(ctx context.Context, tx *sql.Tx, server Connection, sources []CompareSource, r, previous RefreshConfirmation) (bool, error) {
	retire := func() error {
		// Revoke only this receipt's link to the active target. Its original
		// JSON survives a rejected refresh and still supplies confirmation
		// dates for unchanged files when a replacement is accepted.
		if previous.State == ConfirmationPending && !previous.FinishedAt.IsZero() {
			restored, err := restoreReservations(ctx, tx, true, reservedReceipts+"r.server_id=? AND r.connection_id=? AND r.folder=? AND r.title_id=?",
				server.ID, r.ConnectionID, r.Folder, r.TitleID)
			if err != nil || restored {
				return err
			}
		}
		_, err := tx.ExecContext(ctx, `UPDATE refresh_confirmations SET target_revision = ''
		 WHERE server_id = ? AND connection_id = ? AND folder = ? AND title_id = ? AND target_revision = ?`,
			server.ID, r.ConnectionID, r.Folder, r.TitleID, previous.TargetRevision)
		return err
	}
	if previous.State == ConfirmationConfirmed || previous.State == ConfirmationDeleted {
		if err := retire(); err != nil {
			return false, err
		}
	}
	var revision, data string
	err := tx.QueryRowContext(ctx, `SELECT revision,compare_record FROM refresh_targets WHERE connection_id = ? AND folder = ? AND title_id = ?`, r.ConnectionID, r.Folder, r.TitleID).Scan(&revision, &data)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	// A held catalog retry will use the latest arr inventory, not the
	// old receipt's zero sizes. Check that inventory below so a genuinely
	// new desired file still supersedes the reservation.
	sameTarget := revision == previous.TargetRevision && previous.CatalogRetry == nil
	activePass := previous.State == ConfirmationPending || previous.State == ConfirmationRetry
	if sameTarget && activePass && compareDifferenceCovered(previous.Expected, previous.Absent, r) {
		return true, nil
	}
	if !previous.retryCovers(r) {
		return false, nil
	}
	// A target waiting for its first dispatch uses the saved arr inventory.
	// Preserve it only when that inventory already covers the desired files.
	var expected []ArrFile
	if data != "" {
		var queued RefreshConfirmation
		if err := json.Unmarshal([]byte(data), &queued); err != nil {
			return false, err
		}
		if queued.ServerRevision != server.Revision {
			return false, nil
		}
		expected = queued.Expected
	} else {
		for _, source := range sources {
			if source.Connection.ID == r.ConnectionID {
				for _, title := range source.Before {
					if title.ID == r.TitleID {
						expected = title.Files
						break
					}
				}
				break
			}
		}
	}
	for _, f := range r.Expected {
		if !slices.Contains(expected, f) {
			return false, nil
		}
	}
	// Another server may already have saved the replacement in the arr
	// inventory. The target revision will then be reused, but neither the
	// old pass nor the old mismatch covers the newly proven difference.
	// If this comparison changes the inventory, the early return above
	// leaves the old record intact until the new revision is dispatched.
	if data == "" && sameTarget && (activePass || previous.State == ConfirmationMismatch) {
		if err := retire(); err != nil {
			return false, err
		}
	}
	var active int
	err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM refresh_targets t
	 WHERE t.connection_id = ? AND t.folder = ? AND t.title_id = ? AND (
	 EXISTS (SELECT 1 FROM refresh_pending p WHERE p.connection_id = t.connection_id AND p.folder = t.folder)
	 OR EXISTS (SELECT 1 FROM refresh_held h WHERE h.server_id = ? AND h.folder = t.folder AND h.retry = FALSE))`, r.ConnectionID, r.Folder, r.TitleID, server.ID).Scan(&active)
	return active > 0, err
}

// CompareSummary contains an undelivered comparison event for a server.
type CompareSummary struct {
	ServerID, EventID string
	Data              json.RawMessage
}

// PendingCompareSummaries returns summaries without a receipt for this destination.
func (s *Store) PendingCompareSummaries(ctx context.Context, discordID string) ([]CompareSummary, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT s.server_id,s.event_id,s.summary FROM compare_summaries s WHERE NOT EXISTS (SELECT 1 FROM compare_summary_receipts r WHERE r.server_id=s.server_id AND r.event_id=s.event_id AND r.discord_id=?) ORDER BY s.server_id,s.event_id`, discordID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	all := []CompareSummary{}
	for rows.Next() {
		var s CompareSummary
		var data string
		if err := rows.Scan(&s.ServerID, &s.EventID, &data); err != nil {
			return nil, err
		}
		s.Data = json.RawMessage(data)
		all = append(all, s)
	}
	return all, rows.Err()
}

// RecordCompareSummary records idempotent delivery to a Discord destination.
func (s *Store) RecordCompareSummary(ctx context.Context, serverID, eventID, discordID string) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO compare_summary_receipts (server_id,event_id,discord_id) VALUES (?,?,?) ON CONFLICT DO NOTHING`, serverID, eventID, discordID)
	return err
}

// CatalogPath identifies an exact mapped file in a selected library.
type CatalogPath struct {
	LibraryID, Path string
	CheckChildren   bool
}

// CatalogTitle identifies the arr inventory that supplied a receipt.
type CatalogTitle struct {
	SourceID string
	ID       int64
}

// ConfirmationCatalog contains only the files and titles requested by the caller.
type ConfirmationCatalog struct {
	*LibraryCompare
	Sizes    map[CatalogPath]int64
	Children map[CatalogPath]string
	Current  map[CatalogTitle]map[string]int64
}

// ReadConfirmationCatalog reads one consistent snapshot for a batch of receipts.
// Both key sets use the tables' primary keys. Limit bind variables for SQLite.
func (s *Store) ReadConfirmationCatalog(ctx context.Context, serverID string, paths []CatalogPath, titles []CatalogTitle) (_ ConfirmationCatalog, err error) {
	var result ConfirmationCatalog
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return result, err
	}
	defer rollbackConnection(tx, &err)
	result.LibraryCompare, err = libraryCompare(ctx, tx, serverID)
	if err != nil || result.LibraryCompare == nil {
		return result, err
	}
	result.Sizes = make(map[CatalogPath]int64)
	result.Current = make(map[CatalogTitle]map[string]int64)
	if err := readCatalogSizes(ctx, tx, serverID, paths, result.Sizes, false); err != nil {
		return result, err
	}
	// An old folder must have no descendants. Seek the first file under
	// each prefix using the same index, without reading the subtree.
	var old []CatalogPath
	for _, key := range paths {
		if key.CheckChildren {
			old = append(old, key)
		}
	}
	result.Children = make(map[CatalogPath]string)
	for chunk := range slices.Chunk(old, 400) {
		args := make([]any, 0, 2*len(chunk)+1)
		for _, key := range chunk {
			args = append(args, key.LibraryID, key.Path)
		}
		rows, err := tx.QueryContext(ctx, `WITH wanted(library_id,path) AS (VALUES `+keyPairs(len(chunk))+`)
 SELECT w.library_id,w.path,(SELECT f.path FROM library_files f WHERE f.server_id=? AND f.library_id=w.library_id
 AND f.path >= w.path || '/' AND f.path < w.path || '0' ORDER BY f.path LIMIT 1) FROM wanted w`, append(args, serverID)...)
		if err != nil {
			return result, err
		}
		for rows.Next() {
			key := CatalogPath{CheckChildren: true}
			var child sql.NullString
			if err := rows.Scan(&key.LibraryID, &key.Path, &child); err != nil {
				return result, errors.Join(err, rows.Close())
			}
			if child.Valid {
				result.Children[key] = child.String
			}
		}
		if err := errors.Join(rows.Err(), rows.Close()); err != nil {
			return result, err
		}
	}
	for chunk := range slices.Chunk(titles, 400) {
		args := make([]any, 0, 2*len(chunk))
		for _, key := range chunk {
			args = append(args, key.SourceID, key.ID)
		}
		rows, err := tx.QueryContext(ctx, `WITH wanted(source_id,arr_id) AS (VALUES `+keyPairs(len(chunk))+`)
 SELECT w.source_id,w.arr_id,t.files FROM wanted w
 JOIN arr_titles t ON t.connection_id=w.source_id AND t.arr_id=w.arr_id WHERE t.removed=FALSE`, args...)
		if err != nil {
			return result, err
		}
		for rows.Next() {
			var key CatalogTitle
			var data string
			if err := rows.Scan(&key.SourceID, &key.ID, &data); err != nil {
				return result, errors.Join(err, rows.Close())
			}
			var files []ArrFile
			if err := json.Unmarshal([]byte(data), &files); err != nil {
				return result, errors.Join(err, rows.Close())
			}
			result.Current[key] = currentFileSizes(files)
		}
		if err := errors.Join(rows.Err(), rows.Close()); err != nil {
			return result, err
		}
	}
	return result, tx.Commit()
}

func catalogSizeQuery(count int) string {
	return `WITH wanted(library_id,path) AS (VALUES ` + keyPairs(count) + `)
 SELECT w.library_id,w.path,f.size,f.observed_at FROM wanted w
 CROSS JOIN library_files f WHERE f.server_id=? AND f.library_id=w.library_id AND f.path=w.path`
}

func readCatalogSizes(ctx context.Context, tx *sql.Tx, serverID string, paths []CatalogPath, sizes map[CatalogPath]int64, checkObservedAt bool) error {
	for chunk := range slices.Chunk(paths, 400) {
		args := make([]any, 0, 2*len(chunk)+1)
		for _, key := range chunk {
			args = append(args, key.LibraryID, key.Path)
		}
		rows, err := tx.QueryContext(ctx, catalogSizeQuery(len(chunk)), append(args, serverID)...)
		if err != nil {
			return err
		}
		for rows.Next() {
			var key CatalogPath
			var size int64
			var observed string
			if err := rows.Scan(&key.LibraryID, &key.Path, &size, &observed); err != nil {
				return errors.Join(err, rows.Close())
			}
			if checkObservedAt {
				if _, err := time.Parse(time.RFC3339Nano, observed); err != nil {
					return errors.Join(err, rows.Close())
				}
			}
			sizes[key] = size
		}
		if err := errors.Join(rows.Err(), rows.Close()); err != nil {
			return err
		}
	}
	return nil
}

func keyPairs(count int) string {
	return strings.TrimSuffix(strings.Repeat("(?,?),", count), ",")
}

func currentFileSizes(files []ArrFile) map[string]int64 {
	sizes := make(map[string]int64, len(files))
	for _, file := range files {
		name := path.Clean(file.Path)
		if size, exists := sizes[name]; exists && size != file.Size {
			// Ambiguous aliases cannot supply positive proof.
			file.Size = 0
		}
		sizes[name] = file.Size
	}
	return sizes
}
