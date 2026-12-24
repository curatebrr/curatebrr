// SPDX-License-Identifier: GPL-2.0-or-later

// Package mediasession reads the shared session wire format of Jellyfin and Emby.
package mediasession

import (
	"context"
	"errors"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/curatebrr/curatebrr/internal/store"
)

// Item carries native runtime and optional title identifiers.
type Item struct {
	ID, ServerID, Type, Name, SeriesName, SeriesID, AlbumArtist string
	ParentIndexNumber, IndexNumber, RunTimeTicks                *int64
	ProviderIDs                                                 map[string]string
}

// Session describes a single observed device. For unavailable or unselected items only the
// device and item identifiers are needed to distinguish a change from a gap.
type Session struct {
	ID, ServerID, UserID, UserName, DeviceID, DeviceName, Client string
	LastActivityDate, LastPlaybackCheckIn                        string
	NowPlayingItem                                               *Item
	PlayState                                                    struct {
		PositionTicks *int64
		IsPaused      *bool
		PlayMethod    string
	}
	ReportedRuntime *int64        `json:"-"` // Original session evidence before comparison with item detail.
	Library         store.Library `json:"-"`
	ExcludedItemID  string        `json:"-"`
	Ended           bool          `json:"-"` // The device went idle or changed items during confirmation.
}

// Snapshot includes the profiles one account can observe on one installation.
type Snapshot struct {
	Server   string
	Account  Account
	Sessions []Session
	// Confirmation carries only device and item IDs. An empty item
	// means idle. These can end a play, but never establish one.
	Confirmation map[Device]string
}

// Reader resolves library membership and item metadata using one native client.
type Reader struct {
	Server    string
	Account   Account
	Read      func(context.Context, string, any) error
	ValidItem func(string) bool
	Library   func(context.Context, string) (store.Library, error)
	ItemPath  string
}

var guid = regexp.MustCompile("^[a-fA-F0-9]{32}$")
var errIdentity = errors.New("inconsistent media session identity")

// ErrItemUnavailable marks a denied or missing item, never a profile or server failure.
var ErrItemUnavailable = errors.New("session item unavailable")

// ErrItemLookup marks an item read failure after the profile and view
// were verified. Authentication and installation errors never qualify.
var ErrItemLookup = errors.New("session item lookup failed")

func (r Reader) observes(userID string) bool {
	if r.Account.Everyone {
		return guid.MatchString(userID) && strings.Trim(userID, "0") != ""
	}
	return strings.EqualFold(userID, r.Account.ID)
}

// Devices selects unambiguous devices of the profiles this account observes.
func (r Reader) Devices(rows []Session) ([]Session, error) {
	var devices []Session
	index := map[Device]int{}
	for _, row := range rows {
		if !r.observes(row.UserID) || strings.TrimSpace(row.DeviceID) == "" {
			continue
		}
		if !strings.EqualFold(row.ServerID, r.Server) {
			return nil, errIdentity
		}
		i, seen := index[row.Device()]
		if !seen {
			index[row.Device()] = len(devices)
			devices = append(devices, row)
			continue
		}
		// Clients may share a device ID. Prefer a single active client to
		// idle clients, but never choose between concurrent active clients.
		prev := &devices[i]
		if row.NowPlayingItem != nil && prev.NowPlayingItem != nil {
			prev.DeviceID = ""
		} else if prev.NowPlayingItem == nil && (row.NowPlayingItem != nil || row.PlayState.PositionTicks != nil) {
			*prev = row
		}
	}
	return devices, nil
}

func (r Reader) lookup(ctx context.Context, id string) (Session, error) {
	lib, err := r.Library(ctx, id)
	if err != nil || lib.ID == "" {
		return Session{}, err
	}
	item, err := r.detail(ctx, id)
	return Session{Library: lib, NowPlayingItem: item}, err
}

// Snapshot verifies the session scope and reads each distinct title once.
func (r Reader) Snapshot(ctx context.Context, rows []Session) (Snapshot, error) {
	if !guid.MatchString(r.Server) || !guid.MatchString(r.Account.ID) || rows == nil {
		return Snapshot{}, errIdentity
	}
	result := Snapshot{Server: strings.ToLower(r.Server), Account: r.Account}
	devices, err := r.Devices(rows)
	if err != nil {
		return Snapshot{}, err
	}
	// Validate the whole list before looking up any item.
	items := map[string]Session{}
	verified := devices[:0]
	for _, row := range devices {
		if row.DeviceID == "" {
			continue
		}
		if row.NowPlayingItem == nil && row.PlayState.PositionTicks != nil {
			// A partial playing row is not proof that this device went idle.
			continue
		}
		if item := row.NowPlayingItem; item != nil {
			if item.ServerID != "" && !strings.EqualFold(item.ServerID, r.Server) {
				return Snapshot{}, errIdentity
			}
			if !r.ValidItem(item.ID) {
				continue
			}
			items[item.ID] = Session{}
		}
		verified = append(verified, row)
	}
	// Stop at the first lookup failure. A stable order keeps the same
	// item as a gap even when the server reorders its session list.
	for _, id := range slices.Sorted(maps.Keys(items)) {
		known, err := r.lookup(ctx, id)
		if err != nil && !errors.Is(err, ErrItemUnavailable) {
			if errors.Is(err, ErrItemLookup) && ctx.Err() == nil {
				result.Sessions = independentStops(verified, id)
				return result, err
			}
			return Snapshot{}, err
		}
		items[id] = known
	}
	for _, row := range verified {
		if item := row.NowPlayingItem; item != nil {
			known := items[item.ID]
			if known.NowPlayingItem == nil {
				result.Sessions = append(result.Sessions, Session{UserID: row.UserID, DeviceID: row.DeviceID, ExcludedItemID: item.ID})
				continue
			}
			row.Library = known.Library
			// The session can be playing a version with a different runtime.
			// A missing or contradictory duration cannot establish completion.
			row.ReportedRuntime = item.RunTimeTicks
			detail := *known.NowPlayingItem
			if item.RunTimeTicks == nil || detail.RunTimeTicks != nil && *item.RunTimeTicks != *detail.RunTimeTicks {
				detail.RunTimeTicks = nil
			} else {
				detail.RunTimeTicks = item.RunTimeTicks
			}
			row.NowPlayingItem = &detail
		}
		result.Sessions = append(result.Sessions, row)
	}
	return result, nil
}

// A failed poll can end an older play on another device. Keep only
// verified IDs, never progress, title metadata or the failed item.
func independentStops(devices []Session, failedItem string) []Session {
	var stops []Session
	for _, row := range devices {
		stop := Session{UserID: row.UserID, DeviceID: row.DeviceID}
		if item := row.NowPlayingItem; item != nil {
			if item.ID == failedItem {
				continue
			}
			stop.ExcludedItemID = item.ID
		}
		stops = append(stops, stop)
	}
	return stops
}

func (r Reader) detail(ctx context.Context, id string) (*Item, error) {
	var item Item
	if err := r.Read(ctx, r.ItemPath+id, &item); err != nil {
		return nil, err
	}
	if item.ID != id || !strings.EqualFold(item.ServerID, r.Server) {
		return nil, errIdentity
	}
	if item.Type == "Episode" {
		item.ProviderIDs = nil
		if r.ValidItem(item.SeriesID) {
			var series Item
			if err := r.Read(ctx, r.ItemPath+item.SeriesID, &series); err != nil {
				return nil, err
			}
			if series.ID != item.SeriesID || series.Type != "Series" || !strings.EqualFold(series.ServerID, r.Server) {
				return nil, errIdentity
			}
			item.ProviderIDs = series.ProviderIDs
		}
	}
	return &item, nil
}

// Ancestor identifies the collection folder containing an item.
type Ancestor struct{ ID, ServerID, Type, GUID string }

// Selected matches a single collection folder to the permitted selection.
func Selected(ancestors []Ancestor, server string, allowed map[string]store.Library, selection func(Ancestor) string) (store.Library, error) {
	var match store.Library
	found := false
	for _, a := range ancestors {
		if a.Type != "CollectionFolder" {
			continue
		}
		if !strings.EqualFold(a.ServerID, server) || found {
			return store.Library{}, errIdentity
		}
		found = true
		match = allowed[selection(a)]
	}
	return match, nil
}
