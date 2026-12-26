// SPDX-License-Identifier: GPL-2.0-or-later

package health

import (
	"context"
	"errors"
	"sync"

	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
)

// Run monitors held refreshes and unfinished outages, including an outage with
// no held folders left while its recovery announcement is settling or unsent.
func (s *Service) Run(ctx context.Context) error {
	workCtx, cancel := context.WithCancel(ctx)
	var workers sync.WaitGroup
	defer func() { cancel(); workers.Wait() }()
	report := func(err error) {
		if err != nil && workCtx.Err() == nil {
			s.log.Warn().Err(err).Msg("Server health check failed")
		}
	}
	reportConnection := func(c store.Connection, err error) {
		if err != nil && workCtx.Err() == nil {
			s.log.Warn().Str("connectionId", c.ID).Str("kind", c.Kind).Err(err).Msg("Server health check failed")
		}
	}
	for {
		if ctx.Err() != nil {
			return nil
		}
		tick := s.clock.After(checkInterval)
		report(s.startChecks(workCtx, &workers, reportConnection))
		select {
		case <-ctx.Done():
			return nil
		case <-tick:
		}
	}
}

// Check joins one read-only monitoring pass. Jellyfin and Emby check identity,
// Plex lists libraries and Silo probes its capabilities.
func (s *Service) Check(ctx context.Context) error {
	var result error
	var mu sync.Mutex
	var workers sync.WaitGroup
	err := s.startChecks(ctx, &workers, func(_ store.Connection, err error) { mu.Lock(); result = errors.Join(result, err); mu.Unlock() })
	workers.Wait()
	return errors.Join(err, result)
}

// Each server owns at most one monitor worker across passes. Slow requests or
// Discord posts cannot defer another server's next thirty-second check.
func (s *Service) startChecks(ctx context.Context, workers *sync.WaitGroup, report func(store.Connection, error)) error {
	all, err := s.db.Connections(ctx)
	if err != nil {
		return err
	}
	rt, err := s.db.Runtime(ctx)
	if err != nil {
		return err
	}
	var held []store.HeldRefresh
	if rt.Ready(groups.Refreshes) {
		held, err = s.db.HeldRefreshes(ctx)
	}
	if err != nil {
		return err
	}
	needed := make(map[string]bool)
	for _, h := range held {
		if rt.AllowsHold(h) {
			needed[h.ServerID] = true
		}
	}
	for _, c := range all {
		if !c.MediaServer() || !rt.Active(c.ID) {
			continue
		}
		s.mu.Lock()
		if s.checking[c.ID] {
			s.mu.Unlock()
			continue
		}
		s.checking[c.ID] = true
		previous, seen := s.probed[c.ID]
		first := c.Kind == "silo" && (!seen || previous != c.CredentialRevision)
		s.mu.Unlock()
		workers.Go(func() {
			defer func() { s.mu.Lock(); delete(s.checking, c.ID); s.mu.Unlock() }()
			h, err := s.db.ServerHealth(ctx, c.ID)
			if err == nil && h.Failures > 0 && (!h.Unhealthy || c.Kind == "silo") {
				err = s.checkReachability(ctx, c, func(rt store.Runtime) bool { return rt.Active(c.ID) })
			} else if err == nil && (first || needed[c.ID] || h.OutageID != "" || h.Unhealthy || h.PendingRecovered != "") {
				err = s.checkServer(ctx, c, h)
				if first && err == nil {
					s.mu.Lock()
					s.probed[c.ID] = c.CredentialRevision
					s.mu.Unlock()
				}
			}
			report(c, err)
		})
	}
	return nil
}

func (s *Service) checkServer(ctx context.Context, c store.Connection, h store.ServerHealth) error {
	if h.Unhealthy || c.Kind == "silo" {
		current, credential, err := s.db.ConnectionWithCredential(ctx, c.ID)
		if err != nil {
			return err
		}
		if current.Revision != c.Revision || current.CredentialRevision != c.CredentialRevision {
			return store.ErrConnectionChanged
		}
		return s.probe(ctx, current, credential, store.Guard(s.db, s.transport, func(rt store.Runtime) bool { return rt.Active(c.ID) }))
	}
	_, err := s.Available(ctx, c)
	return err
}
