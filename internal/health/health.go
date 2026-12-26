// SPDX-License-Identifier: GPL-2.0-or-later

// Package health gates targeted refreshes on the optional mount anchor and each
// media server's reachability. Outage identities survive process restarts.
package health

import (
	"context"
	"crypto/rand"
	"errors"
	"net"
	"net/http"
	"os"
	"sync"
	"time"

	"github.com/rs/zerolog"

	"github.com/curatebrr/curatebrr/internal/discord"
	"github.com/curatebrr/curatebrr/internal/emby"
	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/jellyfin"
	"github.com/curatebrr/curatebrr/internal/mediasession"
	"github.com/curatebrr/curatebrr/internal/plex"
	"github.com/curatebrr/curatebrr/internal/silo"
	"github.com/curatebrr/curatebrr/internal/store"
)

const (
	anchorTimeout  = 5 * time.Second
	checkInterval  = 30 * time.Second
	maxRetryDelay  = 15 * time.Minute
	recoveryPeriod = 2 * time.Minute
	requestTimeout = 15 * time.Second
)

// Store persists revision-fenced health observations and outage deliveries.
type Store interface {
	store.RuntimeReader
	Connections(context.Context) ([]store.Connection, error)
	ConnectionWithCredential(context.Context, string) (store.Connection, string, error)
	ServerHealth(context.Context, string) (store.ServerHealth, error)
	SaveServerHealth(context.Context, store.Connection, store.ServerHealth) error
	RecordAccount(context.Context, store.Connection, store.Account) error
	OutageDeliveries(context.Context, store.Connection, string) ([]store.OutageDelivery, error)
	SaveOutageDelivery(context.Context, store.Connection, store.OutageDelivery) error
	HeldRefreshes(context.Context) ([]store.HeldRefresh, error)
}

// Clock controls the anchor deadline, monitoring cadence and recovery period.
type Clock interface {
	Now() time.Time
	After(time.Duration) <-chan time.Time
}

type wallClock struct{}

func (wallClock) Now() time.Time                         { return time.Now() }
func (wallClock) After(d time.Duration) <-chan time.Time { return time.After(d) }

// Option configures the health monitor.
type Option func(*Service)

// WithClock supplies the monitoring clock.
func WithClock(clock Clock) Option { return func(s *Service) { s.clock = clock } }

// WithStat supplies the storage sentinel check.
func WithStat(stat func(string) (os.FileInfo, error)) Option {
	return func(s *Service) { s.stat = stat }
}

type statCall struct {
	done      chan struct{}
	invalid   chan struct{}
	timeout   <-chan time.Time
	started   time.Time
	err       error
	abandoned bool
}

// Service gates refreshes on storage availability and server health.
type Service struct {
	db         Store
	anchorPath string
	log        zerolog.Logger
	transport  http.RoundTripper
	clock      Clock
	stat       func(string) (os.FileInfo, error)
	statMu     sync.Mutex
	statCall   *statCall
	mu         sync.Mutex
	servers    map[string]chan struct{}
	notifiers  map[string]*discord.Notifier
	notifying  map[string]string
	probed     map[string]string
	checking   map[string]bool
}

// New creates a health monitor. An empty anchorPath disables the storage check.
func New(db Store, anchorPath string, log zerolog.Logger, transport http.RoundTripper, opts ...Option) *Service {
	if transport == nil {
		transport = http.DefaultTransport
	}
	s := &Service{db: db, anchorPath: anchorPath, log: log, transport: transport,
		clock: wallClock{}, stat: os.Stat, servers: make(map[string]chan struct{}), notifiers: make(map[string]*discord.Notifier), notifying: make(map[string]string), probed: make(map[string]string), checking: make(map[string]bool)}
	for _, opt := range opts {
		opt(s)
	}
	return s
}

// AnchorState shares a running stat, but never a completed result. A timed-out or
// cancelled stat retains its slot until the syscall actually returns. Its old
// result cannot authorize any later refresh, even when it eventually succeeds.
func (s *Service) AnchorState(ctx context.Context) (bool, error) { return s.anchor(ctx) }

func (s *Service) anchor(ctx context.Context) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if s.anchorPath == "" {
		return true, nil
	}
	rt, err := s.db.Runtime(ctx)
	if err != nil || !rt.Ready(groups.Refreshes) || !rt.Option(groups.Refreshes, groups.Anchor) {
		return err == nil, err
	}
	s.statMu.Lock()
	call := s.statCall
	if call != nil {
		select {
		case <-call.done:
			call = nil
		default:
			if call.abandoned {
				s.statMu.Unlock()
				return false, nil
			}
		}
	}
	if call == nil {
		call = &statCall{done: make(chan struct{}), invalid: make(chan struct{}), timeout: s.clock.After(anchorTimeout), started: s.clock.Now()}
		s.statCall = call
		go func(call *statCall) {
			_, err := s.stat(s.anchorPath)
			s.statMu.Lock()
			call.err = err
			close(call.done)
			s.statMu.Unlock()
		}(call)
	}
	s.statMu.Unlock()
	select {
	case <-ctx.Done():
		s.statMu.Lock()
		invalidate(call)
		s.statMu.Unlock()
		return false, ctx.Err()
	case <-call.timeout:
		s.statMu.Lock()
		invalidate(call)
		s.statMu.Unlock()
		return false, nil
	case <-call.invalid:
		if err := ctx.Err(); err != nil {
			return false, err
		}
		return false, nil
	case <-call.done:
		s.statMu.Lock()
		available := !call.abandoned && call.err == nil && s.clock.Now().Before(call.started.Add(anchorTimeout))
		s.statMu.Unlock()
		if err := ctx.Err(); err != nil {
			return false, err
		}
		return available, nil
	}
}

func invalidate(call *statCall) {
	if !call.abandoned {
		call.abandoned = true
		close(call.invalid)
	}
}

func (s *Service) serverAnchor(ctx context.Context, c store.Connection) (bool, error) {
	if c.FileRefreshServer() {
		return true, ctx.Err()
	}
	return s.anchor(ctx)
}

// Available checks server health and any configured anchor before each refresh.
// Work resumes immediately. Recovery announcements require two minutes of availability.
func (s *Service) Available(ctx context.Context, c store.Connection) (bool, error) {
	anchor, err := s.anchor(ctx)
	if err != nil {
		return false, err
	}
	return s.update(ctx, c, anchor, nil)
}

// Observe records one completed media-server call. HTTP 4xx responses prove
// reachability; path-not-found must never hold unrelated refreshes.
func (s *Service) Observe(ctx context.Context, c store.Connection, callErr error) error {
	if c.FileRefreshServer() && (emby.AccessDenied(callErr) || jellyfin.AccessDenied(callErr)) {
		return s.RecordRefresh(ctx, c, callErr)
	}
	return s.record(ctx, c, callErr, nil)
}

// RecordProbe retains the build and capabilities, including partial results,
// while applying the same reachability rules as refresh and library calls.
func (s *Service) RecordProbe(ctx context.Context, c store.Connection, probe silo.ProbeResult, callErr error) error {
	return s.record(ctx, c, callErr, func(h *store.ServerHealth) {
		if probe.Build != "" {
			h.Build = probe.Build
		}
		switch {
		case probe.ItemFiles:
			h.ItemFiles, h.ItemFilesStatus = true, "proven"
		case errors.Is(callErr, silo.ErrMissingCapability):
			h.ItemFiles, h.ItemFilesStatus = false, "missing"
		case callErr == nil || (probe.Build != "" && errors.Is(callErr, silo.ErrNotFound)):
			h.ItemFiles, h.ItemFilesStatus = false, "unproven"
			if errors.Is(callErr, silo.ErrNotFound) {
				h.ProbeTitleID = ""
			}
		}
	})
}

// RecordRefresh records capability from an actual requested refresh, never a
// synthetic scan. A missing folder still proves that the scan route exists.
func (s *Service) RecordRefresh(ctx context.Context, c store.Connection, callErr error) error {
	return s.record(ctx, c, callErr, func(h *store.ServerHealth) {
		if c.FileRefreshServer() {
			switch {
			case callErr == nil:
				h.LastError = ""
			case emby.AccessDenied(callErr) || jellyfin.AccessDenied(callErr):
				h.LastError = "File refresh denied"
			default:
				h.LastError = "File refresh failed"
			}
			h.RefreshCapable = callErr == nil
			h.RefreshStatus = "unproven"
			if h.RefreshCapable {
				h.RefreshStatus = "proven"
			}
			return
		}
		if callErr == nil || errors.Is(callErr, silo.ErrPathNotFound) {
			h.RefreshCapable, h.RefreshStatus = true, "proven"
			return
		}
		var typed *silo.Error
		if errors.As(callErr, &typed) && (typed.StatusCode == 404 || typed.StatusCode == 405) {
			h.RefreshCapable, h.RefreshStatus = false, "missing"
		}
	})
}

func (s *Service) recordIdentity(ctx context.Context, c store.Connection, product, version string, account mediasession.Account, callErr error) error {
	observeErr := s.record(ctx, c, callErr, func(h *store.ServerHealth) {
		switch {
		case callErr == nil:
			h.Build = version
			if h.LastError != "File refresh denied" && h.LastError != "File refresh failed" {
				h.LastError = ""
			}
		case emby.AccessDenied(callErr) || jellyfin.AccessDenied(callErr):
			h.LastError = product + " denied access"
		default:
			h.LastError = product + " check failed"
		}
	})
	if callErr == nil && account.ID != "" {
		observeErr = errors.Join(observeErr, s.db.RecordAccount(ctx, c, store.Account{Name: account.Name, Administrator: account.Administrator, EveryProfile: account.Everyone}))
	}
	return errors.Join(callErr, observeErr)
}

// Probe is the shared read-only connect/Test and monitor hook. A known sample
// title is optional; no sample leaves item file visibility unproven.
func (s *Service) Probe(ctx context.Context, c store.Connection, credential string) error {
	return s.probe(ctx, c, credential, s.transport)
}
func (s *Service) probe(ctx context.Context, c store.Connection, credential string, transport http.RoundTripper) error {
	if c.Kind == "emby" {
		client, err := emby.New(c, credential, requestTimeout, transport)
		if err != nil {
			return err
		}
		server, account, callErr := client.Account(ctx)
		return s.recordIdentity(ctx, c, "Emby", server.Version, account, callErr)
	}
	if c.Kind == "jellyfin" {
		client, err := jellyfin.New(c, credential, requestTimeout, transport)
		if err != nil {
			return err
		}
		server, account, callErr := client.Account(ctx)
		return s.recordIdentity(ctx, c, "Jellyfin", server.Version, account, callErr)
	}
	if c.Kind == "plex" {
		client, err := plex.New(c, credential, requestTimeout, s.log, transport)
		if err != nil {
			return err
		}
		_, callErr := client.Libraries(ctx)
		return errors.Join(callErr, s.Observe(ctx, c, callErr))
	}
	h, err := s.db.ServerHealth(ctx, c.ID)
	if err != nil {
		return err
	}
	client, err := silo.New(c, credential, requestTimeout, s.log, transport)
	if err != nil {
		return err
	}
	result, callErr := client.Probe(ctx, h.ProbeTitleID)
	if result.Build != "" && h.ProbeTitleID != "" && ReachabilityFailure(callErr) {
		// System info succeeded. The sample could not prove file visibility.
		return s.RecordProbe(ctx, c, result, nil)
	}
	observeErr := s.RecordProbe(ctx, c, result, callErr)
	if result.Build != "" && h.ProbeTitleID != "" && errors.Is(callErr, silo.ErrNotFound) {
		// A saved sample can disappear independently of server connectivity.
		// RecordProbe clears it and leaves file visibility unproven.
		return observeErr
	}
	return errors.Join(callErr, observeErr)
}

// Files is the Silo read used by confirmation callers. Successful path/size
// reads retain a sample title for subsequent read-only capability probes.
func (s *Service) Files(ctx context.Context, c store.Connection, titleID string) ([]silo.File, error) {
	current, credential, err := s.db.ConnectionWithCredential(ctx, c.ID)
	if err != nil {
		return nil, err
	}
	if current.Revision != c.Revision || current.CredentialRevision != c.CredentialRevision {
		return nil, store.ErrConnectionChanged
	}
	if current.Kind != "silo" {
		return nil, silo.ErrMissingCapability
	}
	client, err := silo.New(current, credential, requestTimeout, s.log, store.Guard(s.db, s.transport, func(rt store.Runtime) bool {
		return rt.Allows(groups.Refreshes, c.ID) && rt.Option(groups.Refreshes, groups.Confirmation)
	}), silo.WithRateLimitRetry())
	if err != nil {
		return nil, err
	}
	files, callErr := client.Files(ctx, titleID)
	if ReachabilityFailure(callErr) {
		return nil, callErr
	}
	recordErr := s.record(ctx, current, callErr, func(h *store.ServerHealth) {
		switch {
		case callErr == nil:
			h.ProbeTitleID = titleID
			h.ItemFiles, h.ItemFilesStatus = len(files) > 0, "unproven"
			if len(files) > 0 {
				h.ItemFilesStatus = "proven"
			}
		case errors.Is(callErr, silo.ErrNotFound) && h.ProbeTitleID == titleID:
			h.ItemFiles, h.ItemFilesStatus, h.ProbeTitleID = false, "unproven", ""
		case errors.Is(callErr, silo.ErrMissingCapability):
			h.ItemFiles, h.ItemFilesStatus = false, "missing"
		}
	})
	return files, errors.Join(callErr, recordErr)
}

func (s *Service) record(ctx context.Context, c store.Connection, callErr error, capability func(*store.ServerHealth)) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if errors.Is(callErr, context.Canceled) {
		return nil
	}
	anchor, err := s.serverAnchor(ctx, c)
	if err != nil {
		return err
	}
	_, err = s.update(ctx, c, anchor, func(h *store.ServerHealth) {
		if ReachabilityFailure(callErr) {
			h.Failures = min(h.Failures+1, 3)
			h.Unhealthy = h.Failures >= 3
		} else if reachedServer(callErr) {
			h.Failures, h.Unhealthy = 0, false
		}
		if capability != nil {
			capability(h)
		}
	})
	return err
}

func reachedServer(err error) bool {
	if err == nil {
		return true
	}
	var siloErr *silo.Error
	if errors.As(err, &siloErr) {
		return siloErr.StatusCode > 0
	}
	var embyErr *emby.Error
	if errors.As(err, &embyErr) || errors.Is(err, emby.ErrPolicy) {
		return true
	}
	var jellyfinErr *jellyfin.Error
	if errors.As(err, &jellyfinErr) {
		return jellyfinErr.StatusCode > 0
	}
	var plexErr *plex.Error
	return errors.As(err, &plexErr) && plexErr.StatusCode > 0
}

// ReachabilityFailure reports transport errors, timeouts and HTTP 5xx failures.
// HTTP 4xx responses prove reachability, and caller cancellation is not a failure.
func ReachabilityFailure(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) {
		return false
	}
	var siloErr *silo.Error
	if errors.As(err, &siloErr) {
		if siloErr.StatusCode >= 400 && siloErr.StatusCode < 500 {
			return false
		}
		return siloErr.StatusCode >= 500 || errors.Is(err, silo.ErrUnreachable)
	}
	var plexErr *plex.Error
	if errors.As(err, &plexErr) {
		if plexErr.StatusCode >= 400 && plexErr.StatusCode < 500 {
			return false
		}
		return plexErr.StatusCode >= 500 || errors.Is(err, plex.ErrUnreachable)
	}
	var embyErr *emby.Error
	if errors.As(err, &embyErr) {
		return embyErr.StatusCode >= 500
	}
	var jellyfinErr *jellyfin.Error
	if errors.As(err, &jellyfinErr) {
		return jellyfinErr.StatusCode >= 500
	}
	if errors.Is(err, jellyfin.ErrUnreachable) || errors.Is(err, emby.ErrUnreachable) {
		return true
	}
	var networkErr net.Error
	return errors.Is(err, context.DeadlineExceeded) || errors.As(err, &networkErr)
}

type notification struct {
	outageID  string
	downID    string
	recovered bool
}

func (s *Service) lockServer(ctx context.Context, id string) (func(), error) {
	s.mu.Lock()
	gate := s.servers[id]
	if gate == nil {
		gate = make(chan struct{}, 1)
		s.servers[id] = gate
	}
	s.mu.Unlock()
	select {
	case gate <- struct{}{}:
		return func() { <-gate }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (s *Service) update(ctx context.Context, c store.Connection, anchor bool, observe func(*store.ServerHealth)) (bool, error) {
	unlock, err := s.lockServer(ctx, c.ID)
	if err != nil {
		return false, err
	}
	available, notice, err := s.save(ctx, c, anchor, observe)
	if err != nil || notice.outageID == "" {
		unlock()
		return available, err
	}
	// Reserve under the state gate, but release it before HTTP. A caller must
	// not wait behind Discord after observing an anchor that can disappear.
	s.mu.Lock()
	pending := s.notifying[c.ID] != ""
	if !pending {
		s.notifying[c.ID] = notice.outageID
	}
	s.mu.Unlock()
	unlock()
	if pending {
		return available, nil
	}
	defer func() { s.mu.Lock(); delete(s.notifying, c.ID); s.mu.Unlock() }()
	receiptErr := s.notify(ctx, c, notice)
	if notice.recovered {
		// Recovery delivery can wait long enough for the mount to disappear.
		// Recheck before this caller is allowed to send a refresh.
		available, err := s.Available(ctx, c)
		return available, errors.Join(receiptErr, err)
	}
	return available, receiptErr
}

func (s *Service) saveDelivery(ctx context.Context, c store.Connection, delivery store.OutageDelivery) error {
	unlock, err := s.lockServer(ctx, c.ID)
	if err != nil {
		return err
	}
	defer unlock()
	return s.db.SaveOutageDelivery(ctx, c, delivery)
}

// Each server's gate protects state changes and notification reservations.
// HTTP stays outside the gate; delivery receipts re-enter it after success.
func (s *Service) save(ctx context.Context, c store.Connection, anchor bool, observe func(*store.ServerHealth)) (bool, notification, error) {
	h, err := s.db.ServerHealth(ctx, c.ID)
	if err != nil {
		return false, notification{}, err
	}
	previous := h
	if h.Revision != "" && h.Revision != c.Revision {
		return false, notification{}, store.ErrConnectionChanged
	}
	h.ConnectionID, h.Revision = c.ID, c.Revision
	if h.RefreshStatus == "" {
		h.RefreshStatus = "unproven"
	}
	if h.ItemFilesStatus == "" {
		h.ItemFilesStatus = "unproven"
	}
	if observe != nil {
		observe(&h)
	}
	available := anchor && !h.Unhealthy
	var notice notification
	if !available {
		if h.OutageID == "" {
			h.OutageID = rand.Text()
		}
		h.AvailableSince = time.Time{}
		notice.outageID, notice.downID = h.OutageID, h.OutageID
	} else if h.OutageID != "" {
		now := s.clock.Now()
		if h.AvailableSince.IsZero() {
			h.AvailableSince = now
		}
		if !now.Before(h.AvailableSince.Add(recoveryPeriod)) {
			s.mu.Lock()
			pending := s.notifying[c.ID] != ""
			s.mu.Unlock()
			if !pending {
				if h.DownEmitted {
					notice = notification{outageID: h.OutageID, recovered: true}
				}
				h.OutageID, h.DownEmitted, h.AvailableSince = "", false, time.Time{}
			}
		}
	}
	if h != previous {
		if err := s.db.SaveServerHealth(ctx, c, h); err != nil {
			return false, notification{}, err
		}
	}
	// Present completed recoveries oldest first, even during a newer outage.
	// Its Down stays eligible after the retained Recovered is acknowledged.
	if h.PendingRecovered != "" {
		notice.outageID, notice.recovered = h.PendingRecovered, true
	}
	return available, notice, nil
}

func (s *Service) notify(ctx context.Context, c store.Connection, event notification) error {
	rt, err := s.db.Runtime(ctx)
	if err != nil || !rt.Active(c.ID) {
		return err
	}
	all, err := s.db.OutageDeliveries(ctx, c, event.downID)
	if err != nil {
		return err
	}
	var result error
	var mu sync.Mutex
	var workers sync.WaitGroup
	// Each destination can attempt its oldest Recovered and current due Down
	// independently. Neither event can starve the other, or another destination.
	type selection struct {
		destination string
		recovered   bool
	}
	selected := make(map[selection]bool)
	groups := make(map[string][]store.OutageDelivery)
	for _, delivery := range all {
		if !rt.Notify(c.ID, delivery.DestinationID) {
			continue
		}
		key := selection{delivery.DestinationID, delivery.Recovered}
		if selected[key] {
			continue
		}
		// An older Recovered keeps its place while waiting for its deadline.
		selected[key] = true
		if s.clock.Now().Before(delivery.RetryAt) {
			continue
		}
		groups[delivery.DestinationID] = append(groups[delivery.DestinationID], delivery)
	}
	for _, deliveries := range groups {
		target := deliveries[0]
		key := c.ID + ":" + target.DestinationID + ":" + target.DestinationRevision + ":" + target.DestinationCredentialRevision
		s.mu.Lock()
		n := s.notifiers[key]
		if n == nil {
			n = discord.New(s.db, target.DestinationID, store.Guard(s.db, s.transport, func(rt store.Runtime) bool { return rt.Notify(c.ID, target.DestinationID) }), discord.WithConnectionRevision(target.DestinationRevision, target.DestinationCredentialRevision))
			s.notifiers[key] = n
		}
		s.mu.Unlock()
		workers.Go(func() {
			server := discord.MediaServer{ID: c.ID, Name: c.Name}
			for _, delivery := range deliveries {
				var err error
				if delivery.Recovered {
					err = n.Recovered(ctx, server, delivery.OutageID)
				} else {
					err = n.Down(ctx, server, delivery.OutageID)
				}
				switch {
				case err != nil:
					s.log.Warn().Str("connectionId", c.ID).Str("destinationId", delivery.DestinationID).Msg("Server outage notification failed")
					delivery.RetryDelay = nextRetryDelay(delivery.RetryDelay)
					now := s.clock.Now()
					delivery.RetryAt = now.Add(delivery.RetryDelay)
					var failure *discord.DeliveryError
					if errors.As(err, &failure) {
						if retryAt := failure.RetryAt(now); retryAt.After(delivery.RetryAt) {
							delivery.RetryAt = retryAt
						}
					}
				case delivery.Recovered:
					delivery.RecoveredDelivered = true
				default:
					delivery.DownDelivered = true
				}
				err = s.saveDelivery(ctx, c, delivery)
				mu.Lock()
				result = errors.Join(result, err)
				mu.Unlock()
			}
		})
	}
	workers.Wait()
	return result
}

// nextRetryDelay doubles failed-delivery gaps from the health cadence up to
// fifteen minutes. A later Discord Retry-After deadline is applied separately.
func nextRetryDelay(previous time.Duration) time.Duration {
	if previous < checkInterval {
		return checkInterval
	}
	if previous >= maxRetryDelay/2 {
		return maxRetryDelay
	}
	return previous * 2
}
