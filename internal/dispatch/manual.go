// SPDX-License-Identifier: GPL-2.0-or-later

package dispatch

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/curatebrr/curatebrr/internal/connections"
	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
)

type manualStore interface {
	connections.CatalogReader
	Connection(context.Context, string) (store.Connection, error)
	ManualRefreshTarget(context.Context, string, string) (store.RefreshConfirmation, error)
	ResetMismatch(context.Context, store.RefreshConfirmation, time.Time) (*store.HeldRefresh, error)
}

// RefreshNow starts a new confirmation cycle for one terminal mismatch. The
// opaque title ID identifies its source, containing folder and source title ID.
// The existing held-delivery path still checks activity, selection and anchors.
func (s *Service) RefreshNow(ctx context.Context, serverID, titleID string) error {
	db, ok := s.db.(manualStore)
	if !ok {
		return errors.New("manual refresh storage is unavailable")
	}
	s.mu.Lock()
	row, err := db.ManualRefreshTarget(ctx, serverID, titleID)
	if err != nil {
		s.mu.Unlock()
		return err
	}
	server, err := db.Connection(ctx, serverID)
	if err != nil {
		s.mu.Unlock()
		return err
	}
	rt, err := s.db.Runtime(ctx)
	if err != nil {
		s.mu.Unlock()
		return err
	}
	server = rt.RefreshServer(server)
	var comparedAt time.Time
	switch connections.DisplayState(server, row) {
	case store.ConfirmationMismatch:
	case "unknown":
		comparedAt, err = catalogMismatch(ctx, db, rt, server, row)
		if err != nil {
			s.mu.Unlock()
			return err
		}
		if comparedAt.IsZero() {
			s.mu.Unlock()
			return store.ErrNotMismatch
		}
	default:
		s.mu.Unlock()
		return store.ErrNotMismatch
	}
	key := serverID + ":" + row.Folder
	if s.heldFlight[key] {
		s.mu.Unlock()
		return nil
	}
	h, err := db.ResetMismatch(rt.PinRefresh(ctx), row, comparedAt)
	if err != nil {
		s.mu.Unlock()
		return err
	}
	s.heldFlight[key] = true
	s.mu.Unlock()
	defer s.finish(refreshResult{heldKey: key})
	if s.now().Before(h.ActivityAt.Add(s.quietPeriod)) {
		return nil
	}
	requestErr, storageErr := s.refreshHeld(ctx, *h, s.now())
	return errors.Join(requestErr, storageErr)
}

// catalogMismatch is checked at both reservation and delivery. A delayed
// manual attempt cannot send once its only evidence has expired or resolved.
func catalogMismatch(ctx context.Context, db manualStore, rt store.Runtime, server store.Connection, row store.RefreshConfirmation) (time.Time, error) {
	if row.Origin != "" || server.Kind != "plex" || !rt.CompareWrites() ||
		!rt.Option(groups.Refreshes, groups.Retries) || !rt.Option(groups.Refreshes, groups.Confirmation) ||
		!rt.Allows(groups.Refreshes, row.ConnectionID) || !rt.Allows(groups.Refreshes, server.ID) {
		return time.Time{}, nil
	}
	source, err := db.Connection(ctx, row.ConnectionID)
	if err != nil {
		return time.Time{}, err
	}
	if row.State == store.ConfirmationConfirmed && connections.RecordedState(server, row) != "unknown" {
		return time.Time{}, nil
	}
	row.State = "unknown"
	view := []store.RefreshConfirmation{row}
	if err := connections.CurrentConfirmations(ctx, db, map[string]store.Connection{server.ID: server, source.ID: source}, view); err != nil {
		return time.Time{}, err
	}
	if view[0].State != store.ConfirmationMismatch {
		return time.Time{}, nil
	}
	return view[0].FinishedAt, nil
}

// SendHeldNow checks one media server's held folders through the same quiet
// deadlines, in-flight reservations and availability checks as dispatch.
func (s *Service) SendHeldNow(ctx context.Context, serverID string) error {
	rt, err := s.db.Runtime(ctx)
	if err != nil {
		return err
	}
	if !rt.Allows(groups.Refreshes, serverID) {
		return store.ErrConnectionNotFound
	}
	now := s.now()
	s.mu.Lock()
	held, err := s.db.HeldRefreshes(ctx)
	if err != nil {
		s.mu.Unlock()
		return err
	}
	var ready []store.HeldRefresh
	for _, h := range held {
		key := h.ServerID + ":" + h.Folder
		due := h.ActivityAt.Add(s.quietPeriod)
		if h.Retry {
			due = h.ActivityAt
		}
		if !rt.AllowsHold(h) || h.ServerID != serverID || s.heldFlight[key] || due.After(now) {
			continue
		}
		s.heldFlight[key] = true
		ready = append(ready, h)
	}
	s.mu.Unlock()
	var workers sync.WaitGroup
	var resultMu sync.Mutex
	var result error
	for _, h := range ready {
		workers.Go(func() {
			defer s.finish(refreshResult{heldKey: h.ServerID + ":" + h.Folder})
			requestErr, storageErr := s.refreshHeld(ctx, h, now)
			resultMu.Lock()
			result = errors.Join(result, requestErr, storageErr)
			resultMu.Unlock()
		})
	}
	workers.Wait()
	return result
}

func (s *Service) recordUISent(ctx context.Context, c store.Connection, folder string, at time.Time, gone bool) error {
	if db, ok := s.db.(interface {
		RecordUIRefreshSent(context.Context, store.Connection, string, time.Time, bool) error
	}); ok {
		return db.RecordUIRefreshSent(ctx, c, folder, at, gone)
	}
	return nil
}

func (s *Service) restoreUIMismatch(ctx context.Context, c store.Connection, held store.HeldRefresh) (bool, error) {
	if db, ok := s.db.(interface {
		RestoreManualMismatch(context.Context, store.Connection, store.HeldRefresh) (bool, error)
	}); ok {
		return db.RestoreManualMismatch(ctx, c, held)
	}
	return false, nil
}

// A completed hold without a request must retain any original manual mismatch.
func (s *Service) retireUnsentHeld(ctx context.Context, c store.Connection, held store.HeldRefresh) error {
	restored, err := s.restoreUIMismatch(ctx, c, held)
	if err != nil || restored {
		return err
	}
	return s.db.CompleteHeldRefresh(ctx, c, held)
}
