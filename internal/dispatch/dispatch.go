// SPDX-License-Identifier: GPL-2.0-or-later

// Package dispatch sends targeted refreshes after a folder's trailing quiet period.
package dispatch

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/rs/zerolog"

	"github.com/curatebrr/curatebrr/internal/connections"
	"github.com/curatebrr/curatebrr/internal/discord"
	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/health"
	"github.com/curatebrr/curatebrr/internal/plex"
	"github.com/curatebrr/curatebrr/internal/silo"
	"github.com/curatebrr/curatebrr/internal/store"
)

// Store supplies durable folder activity and committed media-server snapshots.
type Store interface {
	RuntimeHistory(context.Context) (store.RuntimeHistory, error)
	health.Store
	RecordPlexGUIDs(context.Context, string, []store.PlexGUID, time.Time) error
	OwedAlbums(context.Context, string, store.AlbumWork) ([]store.LidarrActivity, bool, error)
	PendingAlbums(context.Context, store.Connection, []store.PendingRefresh) (store.AlbumWork, error)
	PendingReceipt(context.Context, store.Connection, []store.PendingRefresh) (*store.RefreshReceipt, error)
	RecordUIRefreshSent(context.Context, store.Connection, string, time.Time, bool) error
	PendingRefreshes(context.Context) ([]store.PendingRefresh, error)
	PendingRefreshFolder(context.Context, string) ([]store.PendingRefresh, error)
	CompleteRefresh(context.Context, []store.PendingRefresh, []store.Connection) error
	RefreshChanges() <-chan struct{}
	Connections(context.Context) ([]store.Connection, error)
	ConnectionWithCredential(context.Context, string) (store.Connection, string, error)
	HoldPendingRefresh(context.Context, store.Connection, []store.PendingRefresh) error
	CompleteHeldRefresh(context.Context, store.Connection, store.HeldRefresh) error
	HeldRefresh(context.Context, string, string) (*store.HeldRefresh, error)
	ClaimHeldRefresh(context.Context, store.HeldRefresh) (*store.HeldRefresh, error)
	RefreshTargets(context.Context, store.Connection, string, []store.PendingRefresh) ([]store.RefreshConfirmation, error)
	RecordFileDelivery(context.Context, store.Connection, []store.FileChange) error
	RecordRefreshSent(context.Context, store.Connection, []store.RefreshConfirmation, time.Time, bool, ...store.RefreshWork) error
	RecordRetrySent(context.Context, store.Connection, store.HeldRefresh, time.Time, bool, map[string]store.RetryDelivery) error
	PendingConfirmations(context.Context) ([]store.RefreshConfirmation, error)
	RetryConfirmations(context.Context, store.Connection, string) ([]store.RefreshConfirmation, error)
	AdvanceConfirmation(context.Context, store.RefreshConfirmation, store.RefreshConfirmation) (bool, error)
	DropConfirmation(context.Context, store.RefreshConfirmation) (bool, error)
	RetryReceipt(context.Context, store.Connection, string) (time.Time, error)
	SaveRetryReceipt(context.Context, store.Connection, string, time.Time) error
}

// Availability gates targeted refreshes and records their health outcomes.
type Availability interface {
	Available(context.Context, store.Connection) (bool, error)
	RecordRefresh(context.Context, store.Connection, error) error
}

// Option configures a dispatch service.
type Option func(*Service)

// WithAvailability replaces the media-server availability gate.
func WithAvailability(gate Availability) Option {
	return func(s *Service) { s.gate = gate }
}

// WithAnchorPath uses path to check that media storage is reachable.
func WithAnchorPath(path string) Option {
	return func(s *Service) { s.gate = health.New(s.db, path, s.log, s.transport) }
}

// WithClock sets the clock used for delivery receipts.
func WithClock(now func() time.Time) Option { return func(s *Service) { s.now = now } }

// WithPublicURL sets the application URL linked in mismatch notifications.
func WithPublicURL(publicURL string) Option {
	return func(s *Service) { s.publicURL = publicURL }
}

// WithPassInterval sets how often confirmation passes run.
func WithPassInterval(interval time.Duration) Option {
	return func(s *Service) { s.passInterval = interval }
}

// Service dispatches targeted refreshes and confirms their results.
type Service struct {
	db                Store
	quietPeriod       time.Duration
	log               zerolog.Logger
	transport         http.RoundTripper
	mu                sync.Mutex
	inFlight          map[refreshRevision]int
	gate              Availability
	heldFlight        map[string]bool
	heldNext          time.Time
	heldDue           map[string]time.Time
	now               func() time.Time
	passInterval      time.Duration
	passMu            sync.Mutex
	mismatchNotifiers map[string]*discord.Notifier
	retryLocks        map[string]*retryLock
	publicURL         string
	albums            AlbumReader
	albumWake         chan struct{}
}

// New creates a service that dispatches after each folder's trailing quiet period.
func New(db Store, quietPeriod time.Duration, log zerolog.Logger, transport http.RoundTripper, options ...Option) *Service {
	s := &Service{db: db, quietPeriod: quietPeriod, log: log, transport: transport, inFlight: make(map[refreshRevision]int), heldFlight: make(map[string]bool)}
	s.now, s.passInterval = time.Now, time.Hour
	s.retryLocks = make(map[string]*retryLock)
	s.albumWake = make(chan struct{}, 1)
	s.gate = health.New(db, "", log, transport)
	for _, option := range options {
		option(s)
	}
	return s
}

// Dispatch starts folders that are quiet at now and waits only for those attempts.
// Run uses the same scheduler while continuing to serve other folder deadlines.
func (s *Service) Dispatch(ctx context.Context, now time.Time) error {
	s.mu.Lock()
	s.heldNext = time.Time{}
	s.mu.Unlock()
	workCtx, cancel := context.WithCancel(ctx)
	var workers sync.WaitGroup
	defer func() { cancel(); workers.Wait() }()
	completed := make(chan refreshResult)
	count, _, err := s.schedule(workCtx, now, completed, &workers)
	if err != nil {
		return err
	}
	var result error
	for range count {
		select {
		case <-ctx.Done():
			return errors.Join(result, ctx.Err())
		case finished := <-completed:
			s.finish(finished)
			result = errors.Join(result, finished.requestErr, finished.storageErr)
		}
	}
	return result
}

type refreshRevision struct {
	source, folder, revision string
}

type refreshResult struct {
	rows       []store.PendingRefresh
	requestErr error
	storageErr error
	heldKey    string
	folder     string
}

// schedule reserves each observed revision vector until its result is consumed.
// A newer vector has its own deadline even while an older HTTP call is waiting.
func (s *Service) schedule(ctx context.Context, now time.Time, completed chan<- refreshResult, workers *sync.WaitGroup) (int, time.Time, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rt, err := s.db.Runtime(ctx)
	if err != nil || !rt.Ready(groups.Refreshes) {
		return 0, time.Time{}, err
	}
	rows, err := s.db.PendingRefreshes(ctx)
	if err != nil {
		return 0, time.Time{}, fmt.Errorf("read pending refreshes: %w", err)
	}
	servers, err := s.db.Connections(ctx)
	if err != nil {
		return 0, time.Time{}, fmt.Errorf("list media-server connections: %w", err)
	}
	held, err := s.db.HeldRefreshes(ctx)
	if err != nil {
		return 0, time.Time{}, fmt.Errorf("read held refreshes: %w", err)
	}
	count := 0
	var deadline time.Time
	// Independent Arr instances can share a folder. Only reserve active
	// revisions so completing this attempt cannot consume another use's work.
	rows = slices.DeleteFunc(rows, func(row store.PendingRefresh) bool { return !rt.AllowsPending(row) })
	for _, group := range folders(rows) {
		if s.covered(group.rows) {
			continue
		}
		due := group.latest.Add(s.quietPeriod)
		if due.After(now) {
			if deadline.IsZero() || due.Before(deadline) {
				deadline = due
			}
			continue
		}
		for _, row := range group.rows {
			s.inFlight[revisionOf(row)]++
		}
		count++
		workers.Add(1)
		go func() {
			defer workers.Done()
			requestErr, storageErr := s.refreshFolder(ctx, group, servers)
			finished := refreshResult{rows: group.rows, folder: group.folder, requestErr: requestErr, storageErr: storageErr}
			select {
			case completed <- finished:
			case <-ctx.Done():
				s.release(group.rows)
			}
		}()
	}
	// New source activity owns the folder's trailing quiet deadline. It merges
	// any older hold on that server when its normal dispatch becomes due.
	pendingFolders := make(map[string]bool)
	for _, row := range rows {
		pendingFolders[row.Folder] = true
	}
	if len(held) > 0 {
		checkHeld := s.heldNext.IsZero() || !now.Before(s.heldNext)
		if checkHeld {
			s.heldNext = now.Add(30 * time.Second)
		}
		quietDeadlines := make(map[string]time.Time)
		for _, h := range held {
			key := h.ServerID + ":" + h.Folder
			if !rt.AllowsHold(h) || pendingFolders[h.Folder] || s.heldFlight[key] {
				continue
			}
			due := h.ActivityAt.Add(s.quietPeriod)
			if h.Retry {
				due = h.ActivityAt
			}
			if due.After(now) {
				quietDeadlines[key] = due
				if deadline.IsZero() || due.Before(deadline) {
					deadline = due
				}
				continue
			}
			// A folder becoming quiet owns this wake-up independently of the
			// recovery cadence. Consume it once, then throttle further checks.
			if !checkHeld && !s.heldDue[key].Equal(due) {
				continue
			}
			s.heldFlight[key] = true
			count++
			workers.Add(1)
			go func() {
				defer workers.Done()
				requestErr, storageErr := s.refreshHeld(ctx, h, now)
				finished := refreshResult{heldKey: key, folder: h.Folder, requestErr: requestErr, storageErr: storageErr}
				select {
				case completed <- finished:
				case <-ctx.Done():
					s.finish(finished)
				}
			}()
		}
		s.heldDue = quietDeadlines
		if deadline.IsZero() || s.heldNext.Before(deadline) {
			deadline = s.heldNext
		}
	} else {
		s.heldDue = nil
	}
	return count, deadline, nil
}

func (s *Service) finish(result refreshResult) {
	if result.heldKey != "" {
		s.mu.Lock()
		delete(s.heldFlight, result.heldKey)
		s.mu.Unlock()
		return
	}
	s.release(result.rows)
}

// Completing an older vector can remove an unchanged source row from a newer
// vector. Its remaining rows are still reserved, so that subset is not sent twice.
func (s *Service) covered(rows []store.PendingRefresh) bool {
	for _, row := range rows {
		if s.inFlight[revisionOf(row)] == 0 {
			return false
		}
	}
	return true
}

func revisionOf(row store.PendingRefresh) refreshRevision {
	return refreshRevision{source: row.ConnectionID, folder: row.Folder, revision: row.Revision}
}

func (s *Service) release(rows []store.PendingRefresh) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, row := range rows {
		key := revisionOf(row)
		if s.inFlight[key] == 1 {
			delete(s.inFlight, key)
		} else {
			s.inFlight[key]--
		}
	}
}

type serverResult struct {
	connection *store.Connection
	requestErr error
	storageErr error
	stale      bool
}

func (s *Service) refreshFolder(ctx context.Context, group folderActivity, servers []store.Connection) (error, error) {
	results := make(chan serverResult, len(servers))
	var requests sync.WaitGroup
	for _, server := range servers {
		if !server.MediaServer() {
			continue
		}
		requests.Add(1)
		go func() {
			defer requests.Done()
			results <- s.refreshServer(ctx, group, server.ID)
		}()
	}
	requests.Wait()
	close(results)
	var requestErr, storageErr error
	stale := false
	var snapshots []store.Connection
	for result := range results {
		if result.connection != nil {
			snapshots = append(snapshots, *result.connection)
		}
		requestErr = errors.Join(requestErr, result.requestErr)
		storageErr = errors.Join(storageErr, result.storageErr)
		stale = stale || result.stale
	}
	if ctx.Err() != nil {
		return requestErr, ctx.Err()
	}
	if storageErr != nil || stale {
		return requestErr, storageErr
	}
	// Keep the durable queue until every attempt finishes. Conditional completion
	// checks every captured connection fence and preserves new activity in one
	// transaction; a crash after HTTP can still repeat an accepted call.
	if err := s.db.CompleteRefresh(ctx, group.rows, snapshots); err != nil {
		return requestErr, fmt.Errorf("complete refresh: %w", err)
	}
	return requestErr, nil
}

func (s *Service) refreshServer(ctx context.Context, group folderActivity, id string) (result serverResult) {
	if ctx.Err() != nil {
		return serverResult{storageErr: ctx.Err()}
	}
	// Endpoint, credential, mapping and selection belong to one committed snapshot.
	connection, credential, err := s.db.ConnectionWithCredential(ctx, id)
	if errors.Is(err, store.ErrConnectionNotFound) {
		return serverResult{}
	}
	if err != nil {
		return serverResult{storageErr: fmt.Errorf("read media-server connection %s: %w", id, err)}
	}
	defer func() { result.connection = &connection }()
	rt, err := s.db.RuntimeHistory(ctx)
	if err != nil {
		return serverResult{storageErr: err}
	}
	// The whole vector fences completion. Only sources owed to this
	// destination need receipts, including older work retained across a pause.
	var owed []store.PendingRefresh
	for _, row := range group.rows {
		if rt.Owed(id, row) {
			owed = append(owed, row)
		}
	}
	if len(owed) == 0 {
		return serverResult{}
	}
	connection = rt.RefreshServer(connection)
	mapped, eligible := connections.RefreshPath(connection, group.folder)
	if !eligible {
		return serverResult{}
	}
	unlock, err := s.lockDelivery(ctx, "delivery:"+connection.ID+":"+group.folder)
	if err != nil {
		return serverResult{storageErr: err}
	}
	defer unlock()
	targets, delivered, err := s.pendingTargets(ctx, connection, group, owed)
	if errors.Is(err, store.ErrRefreshChanged) {
		return serverResult{stale: true}
	}
	if err != nil {
		return serverResult{storageErr: err}
	}
	compareOnly := true
	for _, row := range group.rows {
		compareOnly = compareOnly && row.CompareOnly
	}
	if delivered || (compareOnly || connection.FileRefreshServer()) && len(targets) == 0 {
		return serverResult{}
	}
	if !rt.Allows(groups.Refreshes, id) || !pendingAllowed(rt.Runtime, group.rows) {
		return serverResult{storageErr: s.db.HoldPendingRefresh(ctx, connection, group.rows)}
	}
	available, err := s.gate.Available(ctx, connection)
	if err != nil {
		return serverResult{storageErr: fmt.Errorf("check media server %s: %w", id, err)}
	}
	if !available {
		if err := s.db.HoldPendingRefresh(ctx, connection, group.rows); err != nil {
			return serverResult{storageErr: fmt.Errorf("hold refresh for %s: %w", id, err)}
		}
		return serverResult{}
	}
	held, err := s.db.HeldRefresh(ctx, id, group.folder)
	if err != nil {
		return serverResult{storageErr: err}
	}
	targets, delivered, err = s.pendingTargets(ctx, connection, group, owed)
	if errors.Is(err, store.ErrRefreshChanged) {
		return serverResult{stale: true}
	}
	if err != nil {
		return serverResult{storageErr: err}
	}
	if delivered || (compareOnly || connection.FileRefreshServer()) && len(targets) == 0 {
		return serverResult{}
	}
	rt, err = s.db.RuntimeHistory(ctx)
	if err != nil {
		return serverResult{storageErr: err}
	}
	if !rt.Allows(groups.Refreshes, id) || !pendingAllowed(rt.Runtime, group.rows) {
		return serverResult{storageErr: s.db.HoldPendingRefresh(ctx, connection, group.rows)}
	}
	before := len(targets)
	targets, waiting, err := s.recheck(ctx, rt.Runtime, connection, targets, held, mapped)
	if err != nil {
		return serverResult{requestErr: err, storageErr: s.db.HoldPendingRefresh(ctx, connection, group.rows)}
	}
	if len(targets) == 0 {
		albums, err := s.db.PendingAlbums(ctx, connection, owed)
		if err != nil {
			return serverResult{storageErr: err}
		}
		if before != 0 && len(albums) == 0 {
			return serverResult{}
		}
		due, err := s.musicDue(ctx, rt, connection, group.folder, albums)
		if err != nil {
			return serverResult{requestErr: err, storageErr: s.db.HoldPendingRefresh(ctx, connection, group.rows)}
		}
		if !due {
			return serverResult{}
		}
		// Replacing Lidarr since the queue was read ends its queued work, so
		// this answer may rest on an album that is no longer owed.
		queued, err := s.db.PendingRefreshFolder(ctx, group.folder)
		if err != nil {
			return serverResult{storageErr: err}
		}
		if !observedActivity(queued, owed) {
			return serverResult{stale: true}
		}
	}
	targets = append(targets, waiting...)
	d := s.delivery(rt.Runtime)
	sentAt := s.now()
	var retriedAt time.Time
	guard := s.refreshRetryGuard(connection, group.folder, group.rows)
	if connection.FileRefreshServer() {
		targets, err = d.refreshFiles(ctx, connection, credential, targets, guard)
		if err == nil && len(targets) == 0 {
			if held != nil {
				return serverResult{storageErr: s.retireUnsentHeld(ctx, connection, *held)}
			}
			return serverResult{}
		}
	} else {
		retriedAt, err = d.refresh(ctx, connection, credential, mapped, guard)
	}
	if !retriedAt.IsZero() {
		sentAt = retriedAt
	}
	if d.blocked.Load() {
		return serverResult{storageErr: s.db.HoldPendingRefresh(ctx, connection, group.rows)}
	}
	if changed := s.currentRefreshConnection(ctx, connection); changed != nil {
		return serverResult{storageErr: changed}
	}
	ordinaryGone := errors.Is(err, silo.ErrPathNotFound)
	var confirmationErr error
	if ctx.Err() == nil && (err == nil || ordinaryGone) {
		confirmationErr = s.recordDelivery(ctx, rt.Runtime, connection, targets, sentAt, ordinaryGone, store.RefreshWork{Pending: owed, Held: held})
		if confirmationErr == nil {
			confirmationErr = s.finishDelivery(ctx, connection, group.folder, sentAt, ordinaryGone)
		}
	}
	// This physical refresh also covers an older held retry in the folder.
	// Retain its receipt until success so its next pass gets a full interval.
	var fallbacks map[string]store.RetryDelivery
	if held != nil && ordinaryGone && rt.Option(groups.Refreshes, groups.Retries) {
		fallbacks, err = d.retryFallback(ctx, connection, credential, *held, sentAt, err)
		if errors.Is(err, errRetryUnavailable) {
			// The existing hold owns the deferred fallback. Replacing it
			// would discard the old folder's committed receipt.
			return serverResult{storageErr: confirmationErr}
		}
		if receiptErr, ok := errors.AsType[*retryStorageError](err); ok {
			return serverResult{storageErr: errors.Join(confirmationErr, receiptErr)}
		}
	}
	if ctx.Err() == nil && confirmationErr == nil && held != nil {
		if err == nil || errors.Is(err, silo.ErrPathNotFound) {
			confirmationErr = s.db.RecordRetrySent(ctx, connection, *held, sentAt, ordinaryGone, fallbacks)
		} else if !transientRefreshFailure(err) {
			var restored bool
			restored, confirmationErr = s.restoreUIMismatch(ctx, connection, *held)
			if confirmationErr == nil && !restored {
				confirmationErr = s.db.CompleteHeldRefresh(ctx, connection, *held)
			}
		}
	}
	healthErr := s.gate.RecordRefresh(ctx, connection, err)
	if healthErr != nil {
		s.log.Warn().Err(healthErr).Str("connectionId", connection.ID).Msg("Refresh health observation failed")
	}
	log := s.log.Info()
	if err != nil {
		log = s.log.Warn().Err(err)
	}
	// Client errors contain categories and HTTP status, never credentials,
	// request URLs or upstream response bodies.
	log.Str("connectionId", connection.ID).Str("folder", group.folder).Str("mappedFolder", mapped).
		Bool("ok", err == nil).Time("sentAt", sentAt).Msg("Targeted refresh")
	if err != nil {
		var holdErr error
		// A transient failure after an old-folder 400 belongs to the
		// fallback on the existing hold, never to the original import.
		if !ordinaryGone && transientRefreshFailure(err) {
			holdErr = s.db.HoldPendingRefresh(ctx, connection, group.rows)
		}
		return serverResult{requestErr: errors.Join(fmt.Errorf("refresh %s: %w", connection.ID, err), healthErr), storageErr: errors.Join(holdErr, confirmationErr)}
	}
	// Health/notification bookkeeping cannot make a completed HTTP attempt due
	// again. Only queue completion errors retain activity for storage recovery.
	return serverResult{requestErr: healthErr, storageErr: confirmationErr}
}

// A delivery receipt belongs to the core refresh, even without a confirmation worker.
func (s *Service) recordDelivery(ctx context.Context, rt store.Runtime, server store.Connection, targets []store.RefreshConfirmation, sentAt time.Time, gone bool, work store.RefreshWork) error {
	if !rt.Option(groups.Refreshes, groups.Confirmation) {
		for i := range targets {
			targets[i].State = store.ConfirmationSent
		}
	}
	return s.db.RecordRefreshSent(ctx, server, targets, sentAt, gone, work)
}

func (s *Service) finishDelivery(ctx context.Context, server store.Connection, folder string, at time.Time, gone bool) error {
	if err := s.db.RecordUIRefreshSent(ctx, server, folder, at, gone); err != nil {
		return err
	}
	return s.recordAlbumsSent(ctx, server, folder, at)
}

func (s *Service) refreshHeld(ctx context.Context, h store.HeldRefresh, now time.Time) (error, error) {
	rt, err := s.db.RuntimeHistory(ctx)
	if err != nil || !rt.AllowsHold(h) {
		return nil, err
	}
	c, credential, err := s.db.ConnectionWithCredential(ctx, h.ServerID)
	c = rt.RefreshServer(c)
	if errors.Is(err, store.ErrConnectionNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	mapped, eligible := connections.RefreshPath(c, h.Folder)
	if !eligible {
		return nil, s.retireUnsentHeld(ctx, c, h)
	}
	if c.FileRefreshServer() || !h.Retry {
		unlock, err := s.lockDelivery(ctx, "delivery:"+c.ID+":"+h.Folder)
		if err != nil {
			return nil, err
		}
		defer unlock()
	}
	current, err := s.db.PendingRefreshFolder(ctx, h.Folder)
	if err != nil || len(current) > 0 {
		return nil, err
	}
	available, err := s.gate.Available(ctx, c)
	if err != nil || !available {
		return nil, err
	}
	claimed, err := s.db.ClaimHeldRefresh(ctx, h)
	if err != nil || claimed == nil {
		return nil, err
	}
	h = *claimed
	if receipt := h.Receipt; receipt != nil {
		if c.Kind == "plex" {
			h.MappedFolder = mapped
			h.RetryReceipt, err = s.db.RetryReceipt(ctx, c, mapped)
			if err != nil {
				return nil, err
			}
		}
		if receipt.Gone {
			err = silo.ErrPathNotFound
		}
		return s.finishHeld(ctx, rt.Runtime, c, credential, h, receipt.SentAt, now, err)
	}
	targets, err := s.db.RefreshTargets(ctx, c, h.Folder, nil)
	if errors.Is(err, store.ErrRefreshChanged) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	for _, row := range targets {
		if !rt.Allows(groups.Refreshes, row.ConnectionID) || (row.Redelivery && !rt.Option(groups.Refreshes, groups.Retries)) {
			return nil, nil
		}
	}
	before := len(targets)
	// Only a pure held retry uses retryRefresh and its own receipt.
	// A pending import can also deliver a retry, regardless of h.Retry.
	var shared *store.HeldRefresh
	if !h.Retry {
		shared = &h
	}
	targets, waiting, err := s.recheck(ctx, rt.Runtime, c, targets, shared, mapped)
	if err != nil {
		return err, nil
	}
	if len(targets) == 0 {
		if before != 0 && len(h.Albums) == 0 {
			if len(waiting) > 0 {
				return nil, nil
			}
			return nil, s.retireUnsentHeld(ctx, c, h)
		}
		due, err := s.musicDue(ctx, rt, c, h.Folder, h.Albums)
		if errors.Is(err, store.ErrPaused) {
			return nil, nil
		}
		if err != nil {
			return err, nil
		}
		if !due {
			if len(waiting) > 0 {
				return nil, nil
			}
			return nil, s.retireUnsentHeld(ctx, c, h)
		}
	}
	targets = append(targets, waiting...)
	if h.CompareOnly && !h.Retry && len(targets) == 0 {
		return nil, s.retireUnsentHeld(ctx, c, h)
	}
	d := s.delivery(rt.Runtime)
	sentAt := s.now()
	switch {
	case c.FileRefreshServer():
		targets, err = d.refreshFiles(ctx, c, credential, targets, s.refreshRetryGuard(c, h.Folder, nil))
		if err == nil && len(targets) == 0 {
			return nil, s.retireUnsentHeld(ctx, c, h)
		}
	case h.Retry:
		sentAt, err = d.retryRefresh(ctx, c, credential, h.Folder, mapped, h.ActivityAt, now)
	default:
		var retriedAt time.Time
		retriedAt, err = d.refresh(ctx, c, credential, mapped, s.refreshRetryGuard(c, h.Folder, nil))
		if !retriedAt.IsZero() {
			sentAt = retriedAt
		}
	}
	if d.blocked.Load() {
		return nil, nil
	}
	if changed := s.currentRefreshConnection(ctx, c); changed != nil {
		return err, changed
	}
	ordinaryGone := errors.Is(err, silo.ErrPathNotFound)
	// New compare targets and an older retry can share this hold.
	// Save both receipts before retiring the claimed delivery.
	if !h.Retry && ctx.Err() == nil && (err == nil || ordinaryGone) {
		if recordErr := s.recordDelivery(ctx, rt.Runtime, c, targets, sentAt, ordinaryGone, store.RefreshWork{Held: &h}); recordErr != nil {
			return err, recordErr
		}
	}
	return s.finishHeld(ctx, rt.Runtime, c, credential, h, sentAt, now, err)
}

func (s *Service) finishHeld(ctx context.Context, rt store.Runtime, c store.Connection, credential string, h store.HeldRefresh, sentAt, now time.Time, err error) (error, error) {
	ordinaryGone := errors.Is(err, silo.ErrPathNotFound)
	var completeErr error
	if !h.Retry && ctx.Err() == nil && (err == nil || ordinaryGone) {
		if completeErr = s.finishDelivery(ctx, c, h.Folder, sentAt, ordinaryGone); completeErr != nil {
			return err, completeErr
		}
	}
	var fallbacks map[string]store.RetryDelivery
	var fallbackAttempted bool
	if ordinaryGone && rt.Option(groups.Refreshes, groups.Retries) {
		fallback := s.delivery(rt)
		fallbacks, err = fallback.retryFallback(ctx, c, credential, h, now, err)
		fallbackAttempted = fallback.attempted.Load()
	}

	if ctx.Err() != nil {
		return err, ctx.Err()
	}
	if errors.Is(err, errRetryUnavailable) {
		return nil, nil
	}
	if receiptErr, ok := errors.AsType[*retryStorageError](err); ok {
		return nil, receiptErr
	}
	// An unreachable server still owes this delivery, even before health's
	// three-failure threshold.
	if err == nil || errors.Is(err, silo.ErrPathNotFound) {
		completeErr = s.db.RecordRetrySent(ctx, c, h, sentAt, ordinaryGone, fallbacks)
		if completeErr != nil {
			return err, completeErr
		}
	}
	if !transientRefreshFailure(err) {
		restored := false
		if err != nil && !errors.Is(err, silo.ErrPathNotFound) {
			restored, completeErr = s.restoreUIMismatch(ctx, c, h)
		}
		if completeErr == nil && !restored {
			completeErr = s.db.CompleteHeldRefresh(ctx, c, h)
		}
	}
	if h.Receipt != nil && !fallbackAttempted {
		// Settling a saved answer is not a fresh health observation.
		return err, completeErr
	}
	s.log.Info().Str("connectionId", c.ID).Str("folder", h.Folder).Bool("ok", err == nil).Msg("Held targeted refresh")
	healthErr := s.gate.RecordRefresh(ctx, c, err)
	if healthErr != nil {
		s.log.Warn().Err(healthErr).Str("connectionId", c.ID).Msg("Refresh health observation failed")
	}
	return errors.Join(err, healthErr), completeErr
}

// Rate limiting proves reachability but still leaves the refresh owed. Keep
// health's outage accounting separate from whether dispatch must retain work.
func transientRefreshFailure(err error) bool {
	var failure *silo.Error
	return fileRateLimited(err) || errors.Is(err, errRefreshDeferred) || (errors.As(err, &failure) && failure.StatusCode == http.StatusTooManyRequests) || health.ReachabilityFailure(err)
}

// Current rows may shrink when another completed refresh removes unchanged
// source activity. Every remaining row must still belong to this observation;
// new or changed activity needs its own quiet period, and no rows means no work.
func observedActivity(observed, current []store.PendingRefresh) bool {
	if len(current) == 0 {
		return false
	}
	for _, row := range current {
		found := false
		for _, previous := range observed {
			if row.ConnectionID == previous.ConnectionID && row.Revision == previous.Revision {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

type folderActivity struct {
	folder string
	latest time.Time
	rows   []store.PendingRefresh
}

func folders(rows []store.PendingRefresh) []folderActivity {
	groups := make([]folderActivity, 0)
	for _, row := range rows {
		if len(groups) == 0 || groups[len(groups)-1].folder != row.Folder {
			groups = append(groups, folderActivity{folder: row.Folder})
		}
		group := &groups[len(groups)-1]
		group.rows = append(group.rows, row)
		if row.ActivityAt.After(group.latest) {
			group.latest = row.ActivityAt
		}
	}
	return groups
}

func (s *delivery) refresh(ctx context.Context, connection store.Connection, credential, folder string, retryGuard func(context.Context) error) (time.Time, error) {
	// Match the existing application client callers' explicit 15-second timeout.
	// Rejected Silo requests may retry, with dispatch eligibility rechecked.
	if connection.Kind == "silo" {
		var retriedAt time.Time
		guard := func(ctx context.Context) error {
			if err := retryGuard(ctx); err != nil {
				return err
			}
			// A 429 accepted no work. Its eventual delivery gets the ordinary
			// recovery receipt, so waiting cannot consume confirmation grace.
			retriedAt = s.now()
			return nil
		}
		client, err := silo.New(connection, credential, 15*time.Second, s.log, s.transportFor(connection, ""), silo.WithRateLimitRetry(), silo.WithRetryGuard(guard))
		if err != nil {
			return time.Time{}, err
		}
		err = client.Refresh(ctx, folder)
		return retriedAt, err
	}
	client, err := plex.New(connection, credential, 15*time.Second, s.log, s.transportFor(connection, ""))
	if err != nil {
		return time.Time{}, err
	}
	return time.Time{}, client.Refresh(ctx, folder)
}
