// SPDX-License-Identifier: GPL-2.0-or-later

package dispatch

import (
	"context"
	"errors"
	"time"

	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
)

// AlbumReader reads Lidarr's expected scope for an imported album and that
// album's copy in one Plex server's selected music libraries.
type AlbumReader interface {
	AlbumScope(context.Context, store.Connection, string, store.AlbumCheck) (store.AlbumScope, error)
	AlbumTracks(context.Context, store.Connection, string, store.AlbumCheck, store.AlbumScope) (int, bool, store.AlbumMatch, error)
}

// WithAlbumReader confirms Lidarr imports in Plex after their refresh.
func WithAlbumReader(reader AlbumReader) Option {
	return func(s *Service) { s.albums = reader }
}

type albumStore interface {
	RecordAlbumRefreshSent(context.Context, store.Connection, string, time.Time, time.Time) error
	AlbumChecks(context.Context) ([]store.AlbumCheck, error)
	SaveAlbumScope(context.Context, store.AlbumCheck, store.AlbumScope) error
	DeferAlbumCheck(context.Context, store.AlbumCheck, time.Time, store.AlbumScope, int) error
	AlbumDailyCheckAfter(time.Time) time.Time
	DropAlbumCheck(context.Context, store.AlbumCheck) error
	ConfirmAlbum(context.Context, store.AlbumCheck, time.Time, int, int, store.AlbumMatch) error
}

// recordAlbumsSent owes an album read one quiet period after an accepted Plex
// refresh, giving Plex that long to scan the folder. Like the UI receipt, a
// storage error leaves the refresh queued for another attempt.
func (s *Service) recordAlbumsSent(ctx context.Context, c store.Connection, folder string, sentAt time.Time) error {
	rt, err := s.db.Runtime(ctx)
	if err != nil || rt.Chosen && !rt.Resolution.AlbumConfirmation {
		return err
	}
	db, ok := s.db.(albumStore)
	if c.Kind != "plex" || s.albums == nil || !ok {
		return nil
	}
	if err := db.RecordAlbumRefreshSent(ctx, c, folder, sentAt, sentAt.Add(s.quietPeriod)); err != nil {
		return err
	}
	select {
	case s.albumWake <- struct{}{}:
	default:
	}
	return nil
}

// RunAlbumChecks reads each due album, then sleeps until the next one is due
// or a refresh owes a new read. Reads never touch the refresh queue.
func (s *Service) RunAlbumChecks(ctx context.Context) error {
	timer := time.NewTimer(0)
	defer timer.Stop()
	for {
		next, err := s.CheckAlbums(ctx, s.now())
		if err != nil && ctx.Err() == nil {
			s.log.Warn().Err(err).Msg("Album confirmation failed")
		}
		wait := s.passInterval
		if !next.IsZero() {
			wait = min(wait, next.Sub(s.now()))
		}
		timer.Reset(max(wait, 0))
		select {
		case <-ctx.Done():
			return nil
		case <-s.albumWake:
			timer.Stop()
		case <-timer.C:
		}
	}
}

// CheckAlbums reads every album due at now and returns when the next is due.
// A complete album writes its evidence. A readable but incomplete or unresolved
// answer counts toward the first read plus two passes, including budget exhaustion.
// After those attempts, the check stays owed for a read after each next 05:00
// boundary in the configured time zone until complete or invalidated. An unreachable
// server, transport failure or 5xx response retries at the pass interval without
// consuming a readable answer, including during the daily cadence.
func (s *Service) CheckAlbums(ctx context.Context, now time.Time) (time.Time, error) {
	db, ok := s.db.(albumStore)
	if s.albums == nil || !ok {
		return time.Time{}, nil
	}
	rt, err := s.db.Runtime(ctx)
	if err != nil || rt.Chosen && !rt.Resolution.AlbumConfirmation {
		return time.Time{}, err
	}
	ctx = rt.PinRefresh(ctx)
	checks, err := db.AlbumChecks(ctx)
	if err != nil {
		return time.Time{}, err
	}
	scopes := make(map[string]albumScopeRead)
	for _, check := range checks {
		if check.Expected.Tracks > 0 {
			scopes[check.ImportID] = albumScopeRead{scope: check.Expected, credentialRevision: check.SourceCredentialRevision}
		}
	}
	var next time.Time
	var result error
	for _, check := range checks {
		if !rt.Allows(groups.Refreshes, check.ServerID) || !rt.Allows(groups.Refreshes, check.ConnectionID) {
			continue
		}
		due := check.DueAt
		if !due.After(now) {
			due, err = s.checkAlbum(ctx, db, now, check, scopes)
			result = errors.Join(result, err)
		}
		if !due.IsZero() && (next.IsZero() || due.Before(next)) {
			next = due
		}
	}
	return next, result
}

type albumScopeRead struct {
	scope              store.AlbumScope
	credentialRevision string
	err                error
}

func (s *Service) checkAlbum(ctx context.Context, db albumStore, now time.Time, check store.AlbumCheck, scopes map[string]albumScopeRead) (time.Time, error) {
	retry := now.Add(s.passInterval)
	server, credential, err := s.db.ConnectionWithCredential(ctx, check.ServerID)
	if err != nil && !errors.Is(err, store.ErrConnectionNotFound) {
		return retry, err
	}
	lidarr, key, lidarrErr := s.db.ConnectionWithCredential(ctx, check.ConnectionID)
	if lidarrErr != nil && !errors.Is(lidarrErr, store.ErrConnectionNotFound) {
		return retry, lidarrErr
	}
	if err != nil || lidarrErr != nil || server.Revision != check.ServerRevision || lidarr.ArrGeneration != check.ArrGeneration {
		return time.Time{}, db.DropAlbumCheck(ctx, check)
	}
	if available, err := s.gate.Available(ctx, server); err != nil || !available {
		return retry, errors.Join(err, db.DeferAlbumCheck(ctx, check, retry, check.Expected, check.Reads))
	}
	check.ServerCredentialRevision = server.CredentialRevision
	check.SourceCredentialRevision = lidarr.CredentialRevision
	scopeRead, cached := scopes[check.ImportID]
	cached = cached && scopeRead.credentialRevision == lidarr.CredentialRevision
	if !cached {
		scopeRead.scope, scopeRead.err = s.albums.AlbumScope(ctx, lidarr, key, check)
		scopeRead.credentialRevision = lidarr.CredentialRevision
		scopes[check.ImportID] = scopeRead
	}
	if scopeRead.err != nil {
		return s.deferAlbumRead(ctx, db, check, now, check.Expected, scopeRead.err)
	}
	scope := scopeRead.scope
	if scope.Tracks <= 0 {
		return s.deferAlbumRead(ctx, db, check, now, scope, errors.New("lidarr has no expected track total"))
	}
	if !cached {
		if err := db.SaveAlbumScope(ctx, check, scope); err != nil {
			return retry, err
		}
	}
	check.Expected = scope
	observed, complete, match, readErr := s.albums.AlbumTracks(ctx, server, credential, check, scope)
	if complete {
		check.Attempts++
		check.UnavailableStreak = 0
		return time.Time{}, db.ConfirmAlbum(ctx, check, now, observed, scope.Tracks, match)
	}
	return s.deferAlbumRead(ctx, db, check, now, scope, readErr)
}

func (s *Service) deferAlbumRead(ctx context.Context, db albumStore, check store.AlbumCheck, now time.Time, scope store.AlbumScope, readErr error) (time.Time, error) {
	reads := check.Reads
	unavailable, ok := errors.AsType[interface {
		error
		Unavailable() bool
	}](readErr)
	unreachable := ok && unavailable.Unavailable()
	if unreachable {
		check.UnavailableStreak++
	} else {
		check.Attempts++
		check.UnavailableStreak = 0
		reads = min(reads+1, 3)
	}
	retry := now.Add(s.passInterval)
	if reads >= 3 && !unreachable {
		retry = db.AlbumDailyCheckAfter(now)
	}
	return retry, errors.Join(readErr, db.DeferAlbumCheck(ctx, check, retry, scope, reads))
}
