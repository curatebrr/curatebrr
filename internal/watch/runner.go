// SPDX-License-Identifier: GPL-2.0-or-later

package watch

import (
	"context"
	"sync"
	"time"

	"github.com/rs/zerolog"

	"github.com/curatebrr/curatebrr/internal/groups"
)

// Wake coalesces a connection nudge; an empty ID requests every media server connection.
func (s *Service) Wake(id string) {
	s.cacheMu.Lock()
	if id == "" {
		s.plexEpoch++
	} else {
		s.plexEpochs[id]++
	}
	s.cacheMu.Unlock()
	s.pendingMu.Lock()
	s.pending[id] = struct{}{}
	s.pendingMu.Unlock()
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// Run syncs on startup, ticks and wakes, then waits for its workers on cancellation.
func (s *Service) Run(ctx context.Context, ticks <-chan time.Time, plexTick <-chan time.Time) {
	ctx, cancel := context.WithCancel(ctx)
	var workers sync.WaitGroup
	defer func() { cancel(); workers.Wait() }()
	running := make(map[string]bool)
	queued := make(map[string]bool)
	completed := make(chan string)
	start := func(id string) {
		if running[id] {
			queued[id] = true
			return
		}
		running[id] = true
		workers.Go(func() {
			s.pollLogged(ctx, id)
			select {
			case completed <- id:
			case <-ctx.Done():
			}
		})
	}
	libraryDue := map[string]bool{}
	startWithLibraries := func(id string) {
		libraryDue[id] = true
		start(id)
	}
	passes := map[string]*libraryPass{}
	libraryDone := make(chan string)
	busy, rerun := map[string]bool{}, map[string]bool{}
	startLibraries := func(id string) {
		if busy[id] {
			rerun[id] = true
			return
		}
		pass := passes[id]
		if pass == nil {
			pass = &libraryPass{}
			passes[id] = pass
		}
		busy[id] = true
		workers.Go(func() {
			if err := s.fillPlayLibraries(ctx, id, pass); err != nil && ctx.Err() == nil {
				s.log.Warn().Err(err).Str("connectionId", id).Msg("Play library lookup failed")
			}
			select {
			case libraryDone <- id:
			case <-ctx.Done():
			}
		})
	}
	s.pollAll(ctx, startWithLibraries, "")
	for {
		select {
		case <-ctx.Done():
			return
		case _, ok := <-ticks:
			if !ok {
				return
			}
			s.pollAll(ctx, startWithLibraries, "history")
			s.pollAll(ctx, startLibraries, "plex")
		case _, ok := <-plexTick:
			if !ok {
				return
			}
			s.pollAll(ctx, start, "sessions")
		case id := <-libraryDone:
			delete(busy, id)
			if rerun[id] {
				delete(rerun, id)
				startLibraries(id)
			}
		case id := <-completed:
			if libraryDue[id] {
				delete(libraryDue, id)
				startLibraries(id)
			}
			delete(running, id)
			if queued[id] {
				delete(queued, id)
				start(id)
			}
		case <-s.wake:
			s.pendingMu.Lock()
			pending := s.pending
			s.pending = make(map[string]struct{})
			s.pendingMu.Unlock()
			for id := range pending {
				if id == "" {
					s.pollAll(ctx, startWithLibraries, "")
					continue
				}
				if ctx.Err() != nil {
					return
				}
				startWithLibraries(id)
			}
		}
	}
}

func (s *Service) pollAll(ctx context.Context, start func(string), kind string) {
	connections, err := s.db.Connections(ctx)
	if err != nil {
		s.log.Error().Err(err).Msg("Watch connections unavailable")
		return
	}
	rt, err := s.db.Runtime(ctx)
	if err != nil {
		s.log.Error().Err(err).Msg("Watch settings unavailable")
		return
	}
	for _, c := range connections {
		if !pollingAllowed(rt, c) || kind == "plex" && !rt.Option(groups.Playback, groups.Recording) {
			continue
		}
		if ctx.Err() != nil {
			return
		}
		live := c.Kind == "plex" || c.Kind == "jellyfin" || c.Kind == "emby"
		history := c.Kind == "silo" || rt.Chosen && c.Kind == "tautulli"
		if kind == "" || c.Kind == kind || kind == "sessions" && live || kind == "history" && history {
			start(c.ID)
		}
	}
}

// pollLogged logs routine successes at debug level, so a 10-second Plex poll
// does not flood the log. A first failure warns and a recovery is logged once.
// A poll cut short by shutdown is neither logged nor remembered.
func (s *Service) pollLogged(ctx context.Context, id string) {
	err := s.Poll(ctx, id)
	if ctx.Err() != nil {
		return
	}
	ok := err == nil
	previous, seen := s.pollOK.Swap(id, ok)
	s.log.WithLevel(pollLogLevel(seen && previous.(bool), seen, ok)).
		Str("connectionId", id).Err(err).Bool("ok", ok).Msg("Watch poll")
}

func pollLogLevel(previousOK, seen, ok bool) zerolog.Level {
	switch {
	case !ok && (!seen || previousOK):
		return zerolog.WarnLevel
	case ok && seen && !previousOK:
		return zerolog.InfoLevel
	}
	return zerolog.DebugLevel
}
