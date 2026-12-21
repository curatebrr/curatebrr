// SPDX-License-Identifier: GPL-2.0-or-later

package dispatch

import (
	"context"
	"errors"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/curatebrr/curatebrr/internal/connections"
	"github.com/curatebrr/curatebrr/internal/discord"
	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/plex"
	"github.com/curatebrr/curatebrr/internal/silo"
	"github.com/curatebrr/curatebrr/internal/store"
)

// RunPasses uses the configured cadence and never waits for a media-server scan.
// Startup also checks already due observations retained across a restart.
func (s *Service) RunPasses(ctx context.Context) error {
	if s.passInterval <= 0 {
		return errors.New("pass interval must be positive")
	}
	ticker := time.NewTicker(s.passInterval)
	defer ticker.Stop()
	for {
		if err := s.Pass(ctx, s.now()); err != nil && ctx.Err() == nil {
			s.log.Warn().Err(err).Msg("Confirmation pass failed")
		}
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}

// Pass checks only due dispatched observations, never arr history or media
// files. Each folder/server progresses independently of slow calls elsewhere.
// A skipped or unreadable observation has no state transition at all.
func (s *Service) Pass(ctx context.Context, now time.Time) error {
	if !s.passMu.TryLock() {
		return nil
	}
	defer s.passMu.Unlock()
	rt, err := s.db.Runtime(ctx)
	if err != nil || !rt.Option(groups.Refreshes, groups.Confirmation) {
		return err
	}
	rows, err := s.db.PendingConfirmations(ctx)
	if err != nil {
		return err
	}
	const grace = time.Hour
	folders := make(map[string][]store.RefreshConfirmation)
	for _, row := range rows {
		if !rt.Allows(groups.Refreshes, row.ServerID) || !rt.Allows(groups.Refreshes, row.ConnectionID) {
			continue
		}
		// A manual attempt retains its old terminal receipt until accepted.
		if row.State == store.ConfirmationPending && !row.FinishedAt.IsZero() {
			continue
		}
		if now.Before(row.FirstSentAt.Add(grace)) || (!row.RetryAt.IsZero() && now.Before(row.RetryAt.Add(grace))) {
			continue
		}
		if !row.DailyScanAfter.IsZero() && !now.After(row.DailyScanAfter) {
			continue
		}
		folders[row.ServerID+":"+row.Folder] = append(folders[row.ServerID+":"+row.Folder], row)
	}
	var workers sync.WaitGroup
	var mu sync.Mutex
	var result error
	var mismatches []discord.Mismatch
	for _, group := range folders {
		workers.Go(func() {
			found, err := s.passFolder(ctx, now, group)
			mu.Lock()
			result = errors.Join(result, err)
			mismatches = append(mismatches, found...)
			mu.Unlock()
		})
	}
	workers.Wait()
	if len(mismatches) > 0 {
		result = errors.Join(result, s.notifyMismatches(ctx, mismatches))
	}
	if db, ok := s.db.(interface {
		RecordUIPass(context.Context, time.Time) error
	}); ok {
		result = errors.Join(result, db.RecordUIPass(ctx, now))
	}
	return result
}

func (s *Service) passFolder(ctx context.Context, now time.Time, rows []store.RefreshConfirmation) ([]discord.Mismatch, error) {
	// Own this folder's held delivery for the entire read/transition vector.
	// Otherwise the dispatcher could send a retry between two title writes,
	// while the later write replaces its hold and creates a second delivery.
	key := rows[0].ServerID + ":" + rows[0].Folder
	s.mu.Lock()
	if s.heldFlight[key] {
		s.mu.Unlock()
		return nil, nil
	}
	s.heldFlight[key] = true
	s.mu.Unlock()
	defer s.finish(refreshResult{heldKey: key})
	var result error
	checkable := rows[:0]
	for _, row := range rows {
		if (len(row.Expected) == 0 && len(row.Absent) == 0) || (row.Removal && len(row.Absent) == 0) {
			changed, err := s.db.DropConfirmation(ctx, row)
			result = errors.Join(result, err)
			if changed {
				s.log.Warn().Str("serverId", row.ServerID).Str("connectionId", row.ConnectionID).
					Int64("titleId", row.TitleID).Str("folder", row.Folder).
					Str("reason", "confirmation has no known current or removed path").Msg("Dropped uncheckable confirmation")
			}
			continue
		}
		checkable = append(checkable, row)
	}
	rows = checkable
	if len(rows) == 0 {
		return nil, result
	}
	c, credential, err := s.db.ConnectionWithCredential(ctx, rows[0].ServerID)
	if errors.Is(err, store.ErrConnectionNotFound) {
		return nil, result
	}
	if err != nil {
		return nil, errors.Join(result, err)
	}
	if c.Revision != rows[0].ServerRevision {
		return nil, result
	}
	rt, err := s.db.Runtime(ctx)
	if err != nil || !rt.Option(groups.Refreshes, groups.Confirmation) || !rt.Allows(groups.Refreshes, c.ID) {
		return nil, err
	}
	ctx = rt.PinRefresh(ctx)
	c = rt.RefreshServer(c)
	_, eligible := refreshPath(c, rows[0].Folder)
	if !eligible {
		return nil, result
	}
	available, err := s.gate.Available(ctx, c)
	if err != nil || !available {
		return nil, errors.Join(result, err)
	}
	var mismatches []discord.Mismatch
	retry := false
	// A rate-limited read can delay every reservation sharing this folder.
	// Observe only these reads, keeping ordinary API latency on pass time.
	readRetried := false
	readCtx := silo.WithRetryObserver(ctx, func() { readRetried = true })
	for _, row := range rows {
		if !rt.Allows(groups.Refreshes, row.ConnectionID) {
			continue
		}
		row.CredentialRevision = c.CredentialRevision
		files, err := s.confirmationFiles(readCtx, c, credential, row)
		if err != nil {
			result = errors.Join(result, fmt.Errorf("read confirmation for %s: %w", c.ID, err))
			continue
		}
		next := row
		next.Seen = files
		switch {
		case confirmed(c, row, files):
			next.MarkConfirmed(now.UTC())
			if row.Title.Removed {
				next.State = store.ConfirmationDeleted
			}
		case !row.DailyScanAfter.IsZero():
			// The vanished folder gets no further refresh. The first readable
			// pass after the daily-scan window is its judgment.
			if now.Before(row.FirstSentAt.Add(2 * time.Hour)) {
				continue
			}
			next.State, next.FinishedAt = store.ConfirmationMismatch, now.UTC()
		case !rt.Option(groups.Refreshes, groups.Retries):
			next.State, next.FinishedAt = store.ConfirmationMismatch, now.UTC()
		case row.State == store.ConfirmationPending:
			available, err := s.gate.Available(ctx, c)
			if err != nil {
				result = errors.Join(result, err)
				continue
			}
			if !available {
				continue
			}
			next.State, next.RetryAt = store.ConfirmationRetry, now.UTC()
		case row.State == store.ConfirmationRetry:
			next.State, next.FinishedAt = store.ConfirmationMismatch, now.UTC()
		}
		changed, err := s.db.AdvanceConfirmation(ctx, row, next)
		if err != nil {
			result = errors.Join(result, err)
			continue
		}
		if !changed {
			result = errors.Join(result, s.currentRefreshConnection(ctx, c))
			continue
		}
		if row.State == store.ConfirmationPending && next.State == store.ConfirmationRetry {
			retry = true
		}
		if next.State == store.ConfirmationMismatch {
			mismatches = append(mismatches, discord.Mismatch{SourceID: row.ConnectionID, TitleKey: row.Title.Key, Title: row.Title.Name,
				Server: discord.MediaServer{ID: c.ID, Name: c.Name}, Expected: fmt.Sprint(row.Expected, row.Absent), Seen: fmt.Sprint(files)})
		}
	}
	if retry {
		deliveryAt := now
		if readRetried {
			deliveryAt = s.now()
		}
		result = errors.Join(result, s.deliverRetry(ctx, c.ID, rows[0].Folder, deliveryAt))
	}
	return mismatches, result
}

func (s *Service) deliverRetry(ctx context.Context, serverID, folder string, now time.Time) error {
	h, err := s.db.HeldRefresh(ctx, serverID, folder)
	if err != nil || h == nil {
		return err
	}
	requestErr, storageErr := s.refreshHeld(ctx, *h, now)
	return errors.Join(requestErr, storageErr)
}

func confirmed(c store.Connection, r store.RefreshConfirmation, seen []store.ArrFile) bool {
	for _, wanted := range r.Expected {
		name, eligible := refreshPath(c, wanted.Path)
		if !eligible || (c.FileRefreshServer() && wanted.Size <= 0) {
			return false
		}
		found := false
		for _, file := range seen {
			if path.Clean(file.Path) == name && (c.Kind == "silo" || file.Size == wanted.Size) {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	for _, old := range r.Absent {
		name, eligible := refreshPath(c, old)
		if !eligible {
			return false
		}
		for _, file := range seen {
			if path.Clean(file.Path) == name || strings.HasPrefix(path.Clean(file.Path), strings.TrimRight(name, "/")+"/") {
				return false
			}
		}
	}
	return len(r.Expected) > 0 || len(r.Absent) > 0
}

var folderIdentity = regexp.MustCompile(`\{(tmdb|tvdb)-([0-9]+)\}`)

// Silo's native IDs are provider-derived, as documented in its deterministic
// content-id contract. Folder identity comes first, then the arr external ID;
// the read's actual file paths establish agreement. Missing identity is an
// unreadable observation, never evidence of removal or a mismatch.
func siloTitleID(title store.ArrTitle, sourceKind string) (string, error) {
	provider, id, ok := strings.Cut(title.ExternalID, ":")
	if match := folderIdentity.FindStringSubmatch(title.Path); len(match) > 0 {
		provider, id, ok = match[1], match[2], true
	}
	if !ok || id == "" || (provider != "tmdb" && provider != "tvdb") {
		return "", errors.New("title has no supported Silo identity")
	}
	kind := "movie"
	if sourceKind == "sonarr" {
		kind = "series"
	}
	return kind + "-" + provider + "-" + id, nil
}

func (s *Service) confirmationFiles(ctx context.Context, c store.Connection, credential string, row store.RefreshConfirmation) ([]store.ArrFile, error) {
	if c.FileRefreshServer() {
		return s.fileEvidence(ctx, c, credential, row)
	}
	title, sourceKind := row.Title, row.SourceKind
	var files []store.ArrFile
	var callErr error
	if c.Kind == "silo" {
		var seen []silo.File
		ids := []string{row.ServerTitleID}
		if row.ServerTitleID == "" {
			id, err := siloTitleID(title, sourceKind)
			if err != nil {
				return nil, err
			}
			ids = []string{id}
			fallback := title
			fallback.Path = ""
			if external, err := siloTitleID(fallback, sourceKind); err == nil && external != id {
				ids = append(ids, external)
			}
		}
		for _, candidate := range ids {
			if reader, ok := s.gate.(interface {
				Files(context.Context, store.Connection, string) ([]silo.File, error)
			}); ok {
				seen, callErr = reader.Files(ctx, c, candidate)
			} else {
				client, err := silo.New(c, credential, 15*time.Second, s.log, s.refreshTransport(c, groups.Confirmation), silo.WithRateLimitRetry())
				if err != nil {
					return nil, err
				}
				seen, callErr = client.Files(ctx, candidate)
			}
			if callErr == nil || withoutMissingTitle(callErr) != nil {
				break
			}
		}
		callErr = withoutMissingTitle(callErr)
		for _, file := range seen {
			files = append(files, store.ArrFile{Path: file.Path, Size: file.Size})
		}
	} else {
		client, err := plex.New(c, credential, 15*time.Second, s.log, s.refreshTransport(c, groups.Confirmation))
		if err != nil {
			return nil, err
		}
		mapped, eligible := connections.EligiblePath(c, title.Path)
		if !eligible {
			return nil, errors.New("title is outside selected libraries")
		}
		oldPaths := make([]string, 0, len(row.Absent))
		for _, old := range row.Absent {
			if mapped, eligible := connections.EligiblePath(c, old); eligible {
				oldPaths = append(oldPaths, mapped)
			}
		}
		seen, guids, err := client.VideoFiles(ctx, plex.Title{Path: mapped, ExternalID: title.ExternalID, Series: sourceKind == "sonarr"}, oldPaths)
		callErr = err
		if err == nil {
			callErr = s.db.RecordPlexGUIDs(ctx, c.ID, guids, s.now())
		}
		if observer, ok := s.gate.(interface {
			Observe(context.Context, store.Connection, error) error
		}); ok {
			callErr = errors.Join(callErr, observer.Observe(ctx, c, err))
		}
		for _, file := range seen {
			files = append(files, store.ArrFile{Path: file.Path, Size: file.Size})
		}
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	return files, callErr
}

// A 404 for this title is readable absence. Preserve any joined storage or
// health error, and never reinterpret a missing API method (405) as removal.
func withoutMissingTitle(err error) error {
	if err == nil {
		return nil
	}
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		var result error
		for _, part := range joined.Unwrap() {
			result = errors.Join(result, withoutMissingTitle(part))
		}
		return result
	}
	var problem *silo.Error
	if errors.As(err, &problem) && errors.Is(err, silo.ErrNotFound) && problem.StatusCode == 404 {
		return nil
	}
	return err
}

func (s *Service) notifyMismatches(ctx context.Context, mismatches []discord.Mismatch) error {
	rt, err := s.db.Runtime(ctx)
	if err != nil || !rt.Option(groups.Refreshes, groups.Discord) || !rt.Option(groups.Refreshes, groups.Confirmation) {
		return err
	}
	mismatches = slices.DeleteFunc(mismatches, func(m discord.Mismatch) bool {
		return !rt.Allows(groups.Refreshes, m.Server.ID) || !rt.Allows(groups.Refreshes, m.SourceID)
	})
	if len(mismatches) == 0 {
		return nil
	}
	ctx = rt.PinRefresh(ctx)
	servers, err := s.db.Connections(ctx)
	if err != nil {
		return err
	}
	if s.mismatchNotifiers == nil {
		s.mismatchNotifiers = make(map[string]*discord.Notifier)
	}
	var result error
	for _, c := range servers {
		if c.Kind != "discord" || !rt.Allows(groups.Refreshes, c.ID) {
			continue
		}
		n := s.mismatchNotifiers[c.ID]
		if n == nil {
			n = discord.New(s.db, c.ID, s.refreshTransport(c, groups.Confirmation), discord.WithPublicURL(s.publicURL))
			s.mismatchNotifiers[c.ID] = n
		}
		result = errors.Join(result, n.Mismatches(ctx, mismatches))
	}
	return result
}
