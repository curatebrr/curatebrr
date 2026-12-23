// SPDX-License-Identifier: GPL-2.0-or-later

// Package watch retains Silo history and records Plex streams as ended plays.
package watch

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"sync"
	"time"

	"github.com/rs/zerolog"

	"github.com/curatebrr/curatebrr/internal/silo"
	"github.com/curatebrr/curatebrr/internal/store"
	"github.com/curatebrr/curatebrr/internal/tautulli"
)

// Service serializes each connection's sync and schedules independent connections.
type Service struct {
	db           *store.Store
	log          zerolog.Logger
	transport    http.RoundTripper
	mu           sync.Mutex
	polling      map[string]chan struct{}
	pendingMu    sync.Mutex
	pending      map[string]struct{}
	wake         chan struct{}
	cacheMu      sync.Mutex
	countsCache  map[libraryCacheKey]LibraryCounts
	plexTitles   map[string]plexTitleEntry
	observations observationState
	plexServers  map[string]plexServerState
	plexEpochs   map[string]uint64
	plexEpoch    uint64
	plexInterval time.Duration
	now          func() time.Time
	pollOK       sync.Map // connection ID -> bool, last poll result for log levels
	live         streamWatch

	tautulliInterval time.Duration
	siloInterval     time.Duration
	siloWait         time.Duration // stream lists; see siloStreamWait
}

// New uses the default HTTP transport when transport is nil.
func New(db *store.Store, log zerolog.Logger, transport http.RoundTripper, options ...func(*Service)) *Service {
	s := &Service{db: db, log: log, transport: transport, polling: make(map[string]chan struct{}), pending: make(map[string]struct{}), wake: make(chan struct{}, 1), countsCache: make(map[libraryCacheKey]LibraryCounts), plexTitles: make(map[string]plexTitleEntry), plexServers: make(map[string]plexServerState), plexEpochs: make(map[string]uint64), plexInterval: 10 * time.Second, tautulliInterval: tautulli.RequestInterval, siloInterval: silo.CompareReadInterval, siloWait: siloStreamWait, now: time.Now}
	ctx, cancel := context.WithCancel(context.Background())
	s.live = streamWatch{ctx: ctx, cancel: cancel}
	for _, option := range options {
		option(s)
	}
	return s
}

func (s *Service) lock(ctx context.Context, id string) error {
	for {
		s.mu.Lock()
		done, busy := s.polling[id]
		if !busy {
			s.polling[id] = make(chan struct{})
			s.mu.Unlock()
			return nil
		}
		s.mu.Unlock()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-done:
		}
	}
}

func (s *Service) unlock(id string) {
	s.mu.Lock()
	close(s.polling[id])
	delete(s.polling, id)
	s.mu.Unlock()
}

// Poll records a single connection under its own lock.
func (s *Service) Poll(ctx context.Context, id string) (err error) {
	if err := s.lock(ctx, id); err != nil {
		return err
	}
	defer s.unlock(id)
	connection, credential, err := s.db.ConnectionWithCredential(ctx, id)
	if err != nil {
		return err
	}
	if connection.Kind == "plex" || connection.Kind == "tautulli" {
		history, err := s.db.RuntimeHistory(ctx)
		if err != nil || !pollingAllowed(history.Runtime, connection) {
			return err
		}
		ctx = history.PlaybackContext(ctx)
		if connection.Kind == "tautulli" {
			return s.importTautulli(ctx, connection, credential, history)
		}
		return s.pollPlex(ctx, connection, credential, history)
	}
	rt, err := s.db.Runtime(ctx)
	if err != nil || !pollingAllowed(rt, connection) {
		return err
	}
	ctx = rt.PlaybackContext(ctx)
	if connection.Kind == "jellyfin" || connection.Kind == "emby" {
		return s.pollObservations(ctx, connection, credential, rt)
	}
	defer func() {
		if err != nil && ctx.Err() == nil && !errors.Is(err, store.ErrConnectionChanged) && !errors.Is(err, store.ErrPaused) {
			message := "Silo history sync failed"
			err = errors.Join(err, s.db.SaveWatchStatus(ctx, connection, "Error", &message))
		}
	}()
	client, err := silo.New(connection, credential, 15*time.Second, s.log, s.playbackTransport(rt, id), silo.WithRequestInterval(s.siloInterval), silo.WithRateLimitRetry())
	if err != nil {
		return err
	}
	serverID, err := client.Identity(ctx)
	if err != nil {
		return err
	}
	if err = s.db.BeginWatchSync(ctx, connection, serverID); err != nil {
		return err
	}
	available, err := client.HistoryAvailable(ctx)
	if err != nil {
		return err
	}
	if !available {
		return s.db.SaveWatchStatus(ctx, connection, "Silo history unavailable", nil)
	}
	state, err := s.db.WatchSync(ctx, id)
	if err != nil {
		return err
	}
	endedAfter := ""
	if state.BackfilledAt != nil && state.Cursor != nil {
		cursor, err := time.Parse(time.RFC3339Nano, *state.Cursor)
		if err != nil {
			return err
		}
		endedAfter = cursor.Add(-10 * time.Minute).UTC().Format(time.RFC3339Nano)
	}
	skipped := 0
	next := ""
	maximum := state.Cursor
	for {
		page, err := client.PlaybackHistory(ctx, next, endedAfter)
		if err != nil {
			return err
		}
		plays := make([]store.ViewerPlay, 0, len(page.Items))
		for _, entry := range page.Items {
			play, include, err := siloPlay(serverID, entry)
			if err != nil {
				skipped++
				s.log.Warn().Err(err).Str("session_id", entry.SessionID).Msg("Skipping malformed Silo history row")
				continue
			}
			if include {
				at := play.Play.EndedAt
				if maximum == nil || at > *maximum {
					maximum = &at
				}
				plays = append(plays, play)
			}
		}
		if err := s.db.SaveWatchPage(ctx, connection, serverID, plays, maximum, !page.Page.HasMore); err != nil {
			return err
		}
		if !page.Page.HasMore {
			status := "OK"
			if skipped == 1 {
				status = "OK, 1 malformed row skipped"
			} else if skipped > 1 {
				status = fmt.Sprintf("OK, %d malformed rows skipped", skipped)
			}
			return s.db.SaveWatchStatus(ctx, connection, status, nil)
		}
		next = page.Page.NextCursor
	}
}

var contentIDs = []struct {
	pattern   *regexp.Regexp
	mediaType string
}{
	{regexp.MustCompile(`^movie-tmdb-([1-9][0-9]*)$`), "movie"},
	{regexp.MustCompile(`^episode-tvdb-([1-9][0-9]*)-([0-9]+)-([0-9]+)$`), "episode"},
	{regexp.MustCompile(`^series-tvdb-([1-9][0-9]*)$`), ""},
}

func titleIdentity(id, mediaType string) (store.Play, bool) {
	p := store.Play{}
	if mediaType != "" {
		p.MediaType = new("other")
	}
	switch mediaType {
	case "movie", "episode":
		p.MediaType = &mediaType
	case "track", "audio":
		p.MediaType = new("track")
	}
	if id != "" {
		p.NativeItemID = &id
	}
	for _, rule := range contentIDs {
		match := rule.pattern.FindStringSubmatch(id)
		if match == nil {
			continue
		}
		numbers := make([]int64, len(match)-1)
		for i, value := range match[1:] {
			n, err := strconv.ParseInt(value, 10, 64)
			if err != nil {
				return p, true
			}
			numbers[i] = n
		}
		if rule.mediaType != "" {
			p.MediaType = new(rule.mediaType)
		}
		if rule.mediaType == "movie" {
			p.TMDBID = &numbers[0]
		} else {
			p.TVDBID = &numbers[0]
			if len(numbers) == 3 {
				p.SeasonNumber = &numbers[1]
				p.EpisodeNumber = &numbers[2]
			}
		}
		break
	}
	return p, true
}

func optional(value string) *string {
	if value == "" {
		return nil
	}
	return &value
}

func siloPlay(serverID string, e silo.HistoryEntry) (store.ViewerPlay, bool, error) {
	p, include := titleIdentity(e.MediaItemID, e.MediaType)
	if !include {
		return store.ViewerPlay{}, false, nil
	}
	if e.SessionID == "" || e.UserID == "" {
		return store.ViewerPlay{}, false, silo.ErrResponse
	}
	started, err := time.Parse(time.RFC3339Nano, e.StartedAt)
	if err != nil {
		return store.ViewerPlay{}, false, silo.ErrResponse
	}
	ended, err := time.Parse(time.RFC3339Nano, e.EndedAt)
	if err != nil || ended.Before(started) {
		return store.ViewerPlay{}, false, silo.ErrResponse
	}
	p.ServerKind, p.ServerID, p.NativeID, p.Source = "silo", serverID, e.SessionID, "silo"
	p.LibraryID, p.LibraryName = optional(e.LibraryID), optional(e.LibraryName)
	p.Title, p.SeriesTitle = optional(e.MediaTitle), optional(e.SeriesTitle)
	p.StartedAt, p.EndedAt = started.UTC().Format(store.WatchTimeFormat), ended.UTC().Format(store.WatchTimeFormat)
	p.Measured = e.Measured
	if e.Measured != nil && *e.Measured {
		p.WatchedSeconds = e.PlayedSeconds
	}
	p.PausedSeconds, p.DurationSeconds = e.PausedSeconds, e.DurationSeconds
	p.StartPositionSeconds = e.StartPositionSeconds
	p.EndPositionSeconds = cmp.Or(e.EndPositionSeconds, e.WatchedSeconds)
	p.Completed = e.Completed
	p.Player, p.Platform, p.ClientIP = e.ClientName, e.DevicePlatform, e.ClientIP
	if p.SeasonNumber == nil {
		p.SeasonNumber = e.SeasonNumber
	}
	if p.EpisodeNumber == nil {
		p.EpisodeNumber = e.EpisodeNumber
	}
	switch e.PlayMethod {
	case "direct", "direct_play":
		p.PlayMethod = new("direct_play")
	case "remux", "direct_stream":
		p.PlayMethod = new("direct_stream")
	case "transcode":
		p.PlayMethod = new("transcode")
	}
	if e.StreamLocation != nil && (*e.StreamLocation == "local" || *e.StreamLocation == "remote") {
		p.StreamLocation = e.StreamLocation
	}
	return store.ViewerPlay{Viewer: store.Viewer{NativeID: e.UserID + "/" + e.ProfileID, Name: cmp.Or(e.ProfileName, e.Username)}, Play: p}, true, nil
}
