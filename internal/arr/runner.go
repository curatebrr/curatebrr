// SPDX-License-Identifier: GPL-2.0-or-later

package arr

import (
	"context"
	"sync"
	"time"

	"github.com/curatebrr/curatebrr/internal/groups"
)

// Wake coalesces nudges without losing a connection. A single notification can
// represent any number of connection IDs; it is not a work-queue limit.
func (s *Service) Wake(id string) {
	s.pendingMu.Lock()
	s.pending[id] = struct{}{}
	s.pendingMu.Unlock()
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// Run resumes unfinished initial imports at startup. The application supplies the
// configured timer; tests can drive the same loop with an injected clock.
func (s *Service) Run(ctx context.Context, ticks <-chan time.Time) {
	ctx, cancel := context.WithCancel(ctx)
	var workers sync.WaitGroup
	defer func() { cancel(); workers.Wait() }()

	// Only this loop owns scheduling state. Keep one worker per active
	// connection and one coalesced follow-up, even if a read never returns.
	running := make(map[string]bool)
	queued := make(map[string]bool)
	completed := make(chan string)
	start := func(id string) {
		if running[id] {
			queued[id] = true
			return
		}
		running[id] = true
		workers.Add(1)
		go func() {
			defer workers.Done()
			s.pollLogged(ctx, id)
			select {
			case completed <- id:
			case <-ctx.Done():
			}
		}()
	}
	s.pollAll(ctx, start)
	for {
		select {
		case <-ctx.Done():
			return
		case _, ok := <-ticks:
			if !ok {
				return
			}
			s.pollAll(ctx, start)
		case id := <-completed:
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
				if ctx.Err() != nil {
					return
				}
				start(id)
			}
		}
	}
}

func (s *Service) pollAll(ctx context.Context, start func(string)) {
	rt, err := s.db.Runtime(ctx)
	if err != nil {
		s.log.Error().Err(err).Msg("Arr settings unavailable")
		return
	}
	if !rt.Ready(groups.Requests) && !rt.Ready(groups.Refreshes) {
		return
	}
	connections, err := s.db.Connections(ctx)
	if err != nil {
		s.log.Error().Err(err).Msg("Arr connections unavailable")
		return
	}
	for _, c := range connections {
		if ctx.Err() != nil {
			return
		}
		if (c.Kind == "radarr" || c.Kind == "sonarr") && (rt.Allows(groups.Requests, c.ID) || rt.Allows(groups.Refreshes, c.ID)) {
			start(c.ID)
		}
	}
}

func (s *Service) pollLogged(ctx context.Context, id string) {
	err := s.Poll(ctx, id)
	// Poll sanitizes upstream failures through Error before they reach this log.
	s.log.Info().Str("connectionId", id).Err(err).Bool("ok", err == nil).Msg("Arr poll")
}
