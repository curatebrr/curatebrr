// SPDX-License-Identifier: GPL-2.0-or-later

package dispatch

import (
	"context"
	"net/http"
	"slices"
	"sync/atomic"

	"github.com/curatebrr/curatebrr/internal/arr"
	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
)

func pendingAllowed(rt store.Runtime, rows []store.PendingRefresh) bool {
	for _, row := range rows {
		if !rt.AllowsPending(row) {
			return false
		}
	}
	return true
}

func (s *Service) recheck(ctx context.Context, rt store.Runtime, server store.Connection, targets []store.RefreshConfirmation, held *store.HeldRefresh, mapped string) ([]store.RefreshConfirmation, error) {
	// A retry remains in state retry until its next pass. When an owner
	// reservation shares that folder, only an undelivered retry can keep
	// the send alive if the owner's difference resolves.
	if held != nil && slices.ContainsFunc(targets, func(r store.RefreshConfirmation) bool { return r.CatalogRetry != nil }) &&
		slices.ContainsFunc(targets, func(r store.RefreshConfirmation) bool { return !r.AutomaticRetryAt.IsZero() }) {
		receipt, err := s.db.RetryReceipt(ctx, server, mapped)
		if err != nil {
			return nil, err
		}
		held.RetryReceipt = receipt
	}
	valid := targets[:0]
	for _, row := range targets {
		if held != nil && held.CoversRetry(row.AutomaticRetryAt) {
			continue
		}
		if (row.CoveredBeforePause && !row.Redelivery) || !rt.Allows(groups.Refreshes, row.ConnectionID) {
			continue
		}
		if row.CatalogRetry != nil {
			db, ok := s.db.(manualStore)
			if !ok {
				return nil, store.ErrNotMismatch
			}
			at, err := catalogMismatch(ctx, db, rt, server, *row.CatalogRetry)
			if err != nil {
				return nil, err
			}
			if at.IsZero() {
				continue
			}
		}
		if row.Recheck {
			source, key, err := s.db.ConnectionWithCredential(ctx, row.ConnectionID)
			if err != nil {
				return nil, err
			}
			transport := store.Guard(s.db, s.transport, func(now store.Runtime) bool {
				return now.Revisions[groups.Refreshes] == rt.Revisions[groups.Refreshes] && now.Allows(groups.Refreshes, server.ID) && now.Allows(groups.Refreshes, source.ID)
			})
			due, err := arr.RefreshStillDue(ctx, source, key, row, transport, s.log)
			if err != nil {
				return nil, err
			}
			if !due {
				continue
			}
		}
		valid = append(valid, row)
	}
	return valid, nil
}

func (s *Service) musicDue(ctx context.Context, rt store.RuntimeHistory, server store.Connection, folder string) (bool, error) {
	events, err := s.db.LidarrActivities(ctx, folder)
	if err != nil || len(events) == 0 {
		return true, err
	}
	for _, event := range events {
		if !rt.Allows(groups.Refreshes, event.ConnectionID) {
			return false, store.ErrPaused
		}
		if !event.At.Before(rt.Since(groups.Refreshes, event.ConnectionID)) && !event.At.Before(rt.Since(groups.Refreshes, server.ID)) {
			return true, nil
		}
		source, key, err := s.db.ConnectionWithCredential(ctx, event.ConnectionID)
		if err != nil {
			return false, err
		}
		due, err := arr.MusicStillDue(rt.PinRefresh(ctx), source, key, event, s.refreshTransport(server, ""), s.log)
		if err != nil || due {
			return due, err
		}
	}
	return false, nil
}

func (s *Service) refreshTransport(c store.Connection, option groups.Option) http.RoundTripper {
	return store.Guard(s.db, s.transport, func(rt store.Runtime) bool {
		return rt.Allows(groups.Refreshes, c.ID) && (option == "" || rt.Option(groups.Refreshes, option))
	})
}

// A delivery may take several requests. A settings change invalidates the
// unsent portion, even when a use was paused and resumed during a lookup.
type delivery struct {
	*Service
	revision int64
	blocked  atomic.Bool
}

func (s *Service) delivery(rt store.Runtime) *delivery {
	return &delivery{Service: s, revision: rt.Revisions[groups.Refreshes]}
}

func (d *delivery) transportFor(c store.Connection, option groups.Option) http.RoundTripper {
	return store.Guard(d.db, d.transport, func(rt store.Runtime) bool {
		if rt.Revisions[groups.Refreshes] == d.revision && rt.Allows(groups.Refreshes, c.ID) && (option == "" || rt.Option(groups.Refreshes, option)) {
			return true
		}
		d.blocked.Store(true)
		return false
	})
}
