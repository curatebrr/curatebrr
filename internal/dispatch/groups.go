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

func (s *Service) pendingTargets(ctx context.Context, server store.Connection, group folderActivity, owed []store.PendingRefresh) ([]store.RefreshConfirmation, bool, error) {
	targets, err := s.db.RefreshTargets(ctx, server, group.folder, group.rows)
	if err != nil {
		return nil, false, err
	}
	receipt, err := s.db.PendingReceipt(ctx, server, owed)
	if err != nil {
		return nil, false, err
	}
	if receipt != nil {
		return nil, true, s.finishDelivery(ctx, server, group.folder, receipt.SentAt, receipt.Gone)
	}
	// An upgrade can leave older video confirmations without a queue
	// receipt. Require an exact target for every source, including mixed folders.
	for _, target := range targets {
		if !target.Delivered || target.Redelivery {
			return targets, false, nil
		}
	}
	for _, row := range owed {
		if row.CompareOnly || !slices.ContainsFunc(targets, func(target store.RefreshConfirmation) bool {
			return target.ConnectionID == row.ConnectionID
		}) {
			return targets, false, nil
		}
	}
	return targets, true, nil
}

func pendingAllowed(rt store.Runtime, rows []store.PendingRefresh) bool {
	for _, row := range rows {
		if !rt.AllowsPending(row) {
			return false
		}
	}
	return true
}

func (s *Service) recheck(ctx context.Context, rt store.Runtime, server store.Connection, targets []store.RefreshConfirmation, held *store.HeldRefresh, mapped string) ([]store.RefreshConfirmation, error) {
	// A comparison can omit an automatic retry from its targets while
	// delivering the same folder. Check the mapped receipt on shared
	// Plex holds so an accepted retry keeps its original pass time.
	if held != nil && server.Kind == "plex" {
		receipt, err := s.db.RetryReceipt(ctx, server, mapped)
		if err != nil {
			return nil, err
		}
		held.MappedFolder, held.RetryReceipt = mapped, receipt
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

func (s *Service) musicDue(ctx context.Context, rt store.RuntimeHistory, server store.Connection, folder string, sources []string) (bool, error) {
	events, err := s.db.LidarrActivities(ctx, folder)
	if err != nil || len(events) == 0 {
		return true, err
	}
	// A held refresh belongs to the media server. Removing or replacing
	// Lidarr leaves no current album to recheck for that source, even
	// when another installation still reports events in the same folder.
	for _, id := range sources {
		if !slices.ContainsFunc(events, func(e store.LidarrActivity) bool { return e.ConnectionID == id }) {
			return true, nil
		}
	}
	for _, event := range events {
		if len(sources) > 0 && !slices.Contains(sources, event.ConnectionID) {
			continue
		}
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
	revision  int64
	blocked   atomic.Bool
	attempted atomic.Bool
}

func (s *Service) delivery(rt store.Runtime) *delivery {
	return &delivery{Service: s, revision: rt.Revisions[groups.Refreshes]}
}

func (d *delivery) transportFor(c store.Connection, option groups.Option) http.RoundTripper {
	return store.Guard(d.db, d.transport, func(rt store.Runtime) bool {
		if rt.Revisions[groups.Refreshes] == d.revision && rt.Allows(groups.Refreshes, c.ID) && (option == "" || rt.Option(groups.Refreshes, option)) {
			d.attempted.Store(true)
			return true
		}
		d.blocked.Store(true)
		return false
	})
}
