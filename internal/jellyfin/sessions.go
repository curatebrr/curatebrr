// SPDX-License-Identifier: GPL-2.0-or-later

package jellyfin

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/curatebrr/curatebrr/internal/mediasession"
	"github.com/curatebrr/curatebrr/internal/store"
)

// Sessions reads the restricted profile’s devices in permitted, selected folders.
// Before each session request, beginRead returns a callback for its receipt.
// Item errors can preserve independent stops. A failed progress confirmation
// can preserve sightings. Neither can establish time or live status.
func (c *Client) Sessions(ctx context.Context, selected []string, beginRead func() func([]mediasession.Session)) (mediasession.Snapshot, error) {
	var rows []mediasession.Session
	sampled := beginRead()
	if err := c.read(ctx, "Sessions", &rows); err != nil {
		return mediasession.Snapshot{}, err
	}
	sampled(rows)
	if len(rows) == 0 && rows != nil {
		return mediasession.Snapshot{}, nil
	}
	server, err := c.Identity(ctx)
	if err != nil {
		return mediasession.Snapshot{}, err
	}
	var profile struct {
		ID, ServerID string
		Policy       struct {
			IsAdministrator, EnableAllFolders *bool
			EnabledFolders                    []string
		}
	}
	if err := c.read(ctx, "Users/Me", &profile); err != nil {
		return mediasession.Snapshot{}, err
	}
	p := profile.Policy
	if !strings.EqualFold(profile.ServerID, server.ID) || p.IsAdministrator == nil || *p.IsAdministrator || p.EnableAllFolders == nil || *p.EnableAllFolders {
		return mediasession.Snapshot{}, ErrResponse
	}
	var allowed map[string]store.Library
	reader := mediasession.Reader{Server: server.ID, Profile: profile.ID, ValidItem: itemID.MatchString, ItemPath: "Items/"}
	reader.Read = func(ctx context.Context, path string, target any) error {
		return sessionItemError(c.read(ctx, path, target))
	}
	reader.Library = func(ctx context.Context, id string) (store.Library, error) {
		if allowed == nil {
			libs, err := c.libraries(ctx, server)
			if err != nil {
				return store.Library{}, err
			}
			allowed = map[string]store.Library{}
			for _, lib := range libs {
				if slices.Contains(selected, lib.ID) && slices.Contains(p.EnabledFolders, lib.ID) {
					allowed[lib.ID] = lib
				}
			}
		}
		var ancestors []mediasession.Ancestor
		if err := c.request(ctx, http.MethodGet, "Items/"+id+"/Ancestors", url.Values{"UserId": {profile.ID}}, nil, &ancestors); err != nil {
			return store.Library{}, sessionItemError(err)
		}
		return mediasession.Selected(ancestors, server.ID, allowed, func(a mediasession.Ancestor) string { return a.ID })
	}
	snap, err := reader.Snapshot(ctx, rows)
	if err != nil {
		return snap, err
	}
	return c.confirmPositions(ctx, reader, snap, beginRead)
}

// Jellyfin advances running positions every second. Only client reports
// set the check-in clock immediately after activity.
func clientPosition(row mediasession.Session) bool {
	pos := row.PlayState.PositionTicks
	if pos == nil || *pos < 0 || row.PlayState.IsPaused == nil || strings.TrimSpace(row.ID) == "" || row.NowPlayingItem == nil {
		return false
	}
	if runtime := row.ReportedRuntime; runtime != nil && *pos > *runtime {
		return false
	}
	activity, errActivity := time.Parse(time.RFC3339Nano, row.LastActivityDate)
	checkIn, errCheckIn := time.Parse(time.RFC3339Nano, row.LastPlaybackCheckIn)
	return errActivity == nil && errCheckIn == nil && !activity.IsZero() && !checkIn.Before(activity) && checkIn.Sub(activity) < time.Second
}

// Jellyfin copies both clocks into its response but retains a reference
// to the mutable player state. A timer tick during serialization can pair
// the old clocks with a new position. Confirm all devices with one read.
func (c *Client) confirmPositions(ctx context.Context, reader mediasession.Reader, snap mediasession.Snapshot, beginRead func() func([]mediasession.Session)) (mediasession.Snapshot, error) {
	candidates := make(map[string]*mediasession.Session)
	for i := range snap.Sessions {
		row := &snap.Sessions[i]
		if clientPosition(*row) {
			candidates[row.DeviceID] = row
		} else {
			row.PlayState.PositionTicks = nil
		}
	}
	if len(candidates) == 0 {
		return snap, nil
	}
	var reports []mediasession.Session
	sampled := beginRead()
	err := c.read(ctx, "Sessions", &reports)
	if err == nil && reports == nil {
		err = ErrResponse
	}
	if err != nil {
		if AccessDenied(err) || ctx.Err() != nil {
			return mediasession.Snapshot{}, err
		}
		for _, row := range candidates {
			row.PlayState.PositionTicks = nil
		}
		return snap, err
	}
	sampled(reports)
	devices, err := reader.Devices(reports)
	if err != nil {
		return mediasession.Snapshot{}, err
	}
	// Only the first read has verified metadata. A second report can
	// confirm progress or end a play, never create one on its own.
	snap.Confirmation = make(map[string]string, len(devices))
	for _, device := range devices {
		if device.DeviceID == "" {
			continue
		}
		item := device.NowPlayingItem
		var id string
		if item != nil {
			if !reader.ValidItem(item.ID) || item.ServerID != "" && !strings.EqualFold(item.ServerID, reader.Server) {
				continue
			}
			id = item.ID
		} else if device.PlayState.PositionTicks != nil {
			continue // Incomplete report, not an idle device.
		}
		snap.Confirmation[device.DeviceID] = id
		if first := candidates[device.DeviceID]; first != nil && item != nil && sameCheckIn(*first, device) {
			delete(candidates, device.DeviceID)
		}
	}
	for _, row := range candidates {
		row.PlayState.PositionTicks = nil
	}
	return snap, nil
}

func sameCheckIn(first, next mediasession.Session) bool {
	a, b := first.NowPlayingItem, next.NowPlayingItem
	return a.ID == b.ID &&
		first.ID == next.ID && first.LastPlaybackCheckIn == next.LastPlaybackCheckIn && first.LastActivityDate == next.LastActivityDate &&
		next.PlayState.IsPaused != nil && *first.PlayState.IsPaused == *next.PlayState.IsPaused &&
		next.PlayState.PositionTicks != nil && *first.PlayState.PositionTicks == *next.PlayState.PositionTicks &&
		(first.ReportedRuntime == nil && b.RunTimeTicks == nil || first.ReportedRuntime != nil && b.RunTimeTicks != nil && *first.ReportedRuntime == *b.RunTimeTicks)
}

func sessionItemError(err error) error {
	if status, ok := errors.AsType[*Error](err); ok && (status.StatusCode == http.StatusForbidden || status.StatusCode == http.StatusNotFound) {
		return mediasession.ErrItemUnavailable
	}
	if err == nil || AccessDenied(err) {
		return err
	}
	return errors.Join(mediasession.ErrItemLookup, err)
}
