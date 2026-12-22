// SPDX-License-Identifier: GPL-2.0-or-later

package arr

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"sync"
	"time"

	"github.com/rs/zerolog"

	"github.com/curatebrr/curatebrr/internal/auth"
	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/requests"
	"github.com/curatebrr/curatebrr/internal/store"
)

// Service imports arr library state and processes history and webhook events.
type Service struct {
	verifyPassword    func(string, string) bool
	dummyPasswordHash string
	db                *store.Store
	log               zerolog.Logger
	transport         http.RoundTripper
	requestTimeout    time.Duration
	pollMu            sync.Mutex
	polling           map[string]chan struct{}
	pendingMu         sync.Mutex
	pending           map[string]struct{}
	wake              chan struct{}
	requests          *requests.Service
}

// Option configures an arr service before it starts processing events.
type Option func(*Service)

// WithRequests shares request serialization between submissions and polling.
func WithRequests(service *requests.Service) Option {
	return func(s *Service) { s.requests = service }
}

// New constructs an arr service, using the default HTTP transport when transport is nil.
func New(db *store.Store, log zerolog.Logger, transport http.RoundTripper, options ...Option) *Service {
	if transport == nil {
		transport = http.DefaultTransport
	}
	s := &Service{
		db: db, log: log, transport: transport, requestTimeout: requestTimeout,
		verifyPassword: auth.VerifyPassword, dummyPasswordHash: auth.DummyPasswordHash(),
		polling: make(map[string]chan struct{}),
		pending: make(map[string]struct{}), wake: make(chan struct{}, 1),
		requests: requests.New(db, log, transport),
	}
	for _, option := range options {
		option(s)
	}
	return s
}

// Poll imports a new connection's current library before polling its history.
// Each connection serializes its own timer, webhook and connection-add work.
func (s *Service) Poll(ctx context.Context, id string) (err error) {
	if err := s.lockPoll(ctx, id); err != nil {
		return err
	}
	defer s.unlockPoll(id)
	inventory := func(rt store.Runtime) bool { return rt.Allows(groups.Refreshes, id) || rt.Allows(groups.Requests, id) }
	rt, err := s.db.Runtime(ctx)
	if err != nil || !inventory(rt) {
		return err
	}
	connection, credential, err := s.db.ConnectionWithCredential(ctx, id)
	if err != nil {
		return err
	}
	if connection.Kind != "radarr" && connection.Kind != "sonarr" {
		return nil
	}
	defer func() {
		// Shutdown and replaced sources do not describe this connection's health.
		if ctx.Err() != nil || errors.Is(err, store.ErrConnectionChanged) || errors.Is(err, store.ErrPaused) {
			return
		}
		health := store.ServerHealth{Unhealthy: err != nil, RefreshStatus: "unproven", ItemFilesStatus: "unproven"}
		if err != nil {
			health.LastError = "arr poll failed"
			var upstream *Error
			if errors.As(err, &upstream) {
				health.LastError = upstream.Error()
			}
		}
		err = errors.Join(err, s.db.SaveServerHealth(ctx, connection, health))
	}()
	c := client{connection: connection, credential: credential, transport: store.Guard(s.db, s.transport, inventory), log: s.log, requestTimeout: s.requestTimeout, retainActivity: true}
	cursor, ready, err := s.db.ArrCursor(ctx, id)
	if err != nil {
		return err
	}
	if ready {
		due, readErr := s.db.InventoryDue(ctx, id)
		if readErr != nil {
			return readErr
		}
		if due {
			observed, err := s.db.RuntimeHistory(ctx)
			if err != nil {
				return err
			}
			if observed.Revisions[groups.Requests] != rt.Revisions[groups.Requests] || observed.Revisions[groups.Refreshes] != rt.Revisions[groups.Refreshes] {
				return store.ErrArrPollStale
			}
			titles, err := c.currentTitles(ctx)
			if err != nil {
				return err
			}
			if err := s.db.RestoreInventory(ctx, connection, titles, observed); err != nil {
				return err
			}
		}
		err = s.pollSince(ctx, c, cursor)
	} else {
		err = s.initialImport(ctx, c)
	}
	if err != nil {
		return err
	}
	rt, err = s.db.Runtime(ctx)
	if err != nil || !rt.Allows(groups.Requests, id) {
		return err
	}
	return s.requests.Reconcile(ctx, id)
}

// Waiting callers release the registry lock so an HTTP read only holds up its
// own connection. Entries live until that poll completes, including on failure.
func (s *Service) lockPoll(ctx context.Context, id string) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		s.pollMu.Lock()
		done, busy := s.polling[id]
		if !busy {
			s.polling[id] = make(chan struct{})
			s.pollMu.Unlock()
			return nil
		}
		s.pollMu.Unlock()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-done:
		}
	}
}

func (s *Service) unlockPoll(id string) {
	s.pollMu.Lock()
	defer s.pollMu.Unlock()
	close(s.polling[id])
	delete(s.polling, id)
}

func (s *Service) initialImport(ctx context.Context, c client) error {
	// Start the cursor before reading so changes arriving during a multi-request
	// snapshot remain eligible for the next history poll. Failed reads commit
	// neither progress nor a partial library and are retried as initial imports.
	snapshotAt := time.Now().UTC()
	titles, err := c.currentTitles(ctx)
	if err != nil {
		return err
	}
	return s.db.SaveArrPoll(ctx, c.connection, snapshotAt, nil, titles, true)
}

func (s *Service) pollSince(ctx context.Context, c client, cursor time.Time) error {
	id := c.connection.ID
	// Arr history can arrive late; history IDs deduplicate the overlap.
	since := cursor
	if !since.IsZero() {
		since = since.Add(-5 * time.Minute)
	}
	query := url.Values{"date": {since.UTC().Format(time.RFC3339Nano)}}
	if c.connection.Kind == "radarr" {
		query.Set("includeMovie", "true")
	} else {
		query.Set("includeSeries", "true")
	}
	var records []json.RawMessage
	if err := c.read(ctx, "/api/v3/history/since", query, &records); err != nil {
		return err
	}
	if records == nil {
		return &Error{Kind: ErrResponse}
	}
	batch, newest, err := decodeHistory(c.connection.Kind, records)
	if err != nil {
		return err
	}
	if newest.After(cursor) {
		cursor = newest
	}
	events := make([]store.ArrEvent, 0, len(batch))
	seen := make(map[string]bool)
	changed := make(map[int64]store.ArrTitle)
	for _, event := range batch {
		if seen[event.Key] {
			continue
		}
		seen[event.Key] = true
		exists, err := s.db.ArrHasHistoryID(ctx, id, event.HistoryID)
		if err != nil {
			return err
		}
		if exists {
			continue
		}
		events = append(events, event)
		switch event.Type {
		case "downloadFolderImported", "movieFolderImported", "seriesFolderImported", "movieFileDeleted", "episodeFileDeleted", "movieFileRenamed", "episodeFileRenamed":
			changed[event.TitleID] = store.ArrTitle{ID: event.TitleID, Key: event.TitleKey}
		}
	}
	missing, err := s.db.MissingActivityMetadata(ctx, c.connection)
	if err != nil {
		return err
	}
	for _, titleID := range missing {
		if _, exists := changed[titleID]; !exists {
			changed[titleID] = store.ArrTitle{ID: titleID}
		}
	}
	titles := make([]store.ArrTitle, 0, len(changed))
	for titleID, previous := range changed {
		endpoint := "/api/v3/movie/"
		if c.connection.Kind == "sonarr" {
			endpoint = "/api/v3/series/"
		}
		var resource titleResource
		err := c.read(ctx, endpoint+strconv.FormatInt(titleID, 10), nil, &resource)
		if errors.Is(err, ErrNotFound) {
			previous.Removed = true
			changed[titleID] = previous
			titles = append(titles, previous)
			continue
		}
		if err != nil {
			return err
		}
		title, err := c.files(ctx, resource)
		if err != nil {
			return err
		}
		changed[titleID] = title
		titles = append(titles, title)
	}
	for i := range events {
		if events[i].TitleKey == "" {
			events[i].TitleKey = changed[events[i].TitleID].Key
		}
	}
	return s.db.SaveArrPoll(ctx, c.connection, cursor, events, titles, false)
}
