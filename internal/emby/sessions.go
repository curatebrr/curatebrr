// SPDX-License-Identifier: GPL-2.0-or-later

package emby

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"slices"

	"github.com/curatebrr/curatebrr/internal/mediasession"
	"github.com/curatebrr/curatebrr/internal/store"
)

// Sessions reads the restricted profile’s devices in permitted, selected folders.
func (c *Client) Sessions(ctx context.Context, selected []string, sampled func([]mediasession.Session)) (mediasession.Snapshot, error) {
	var rows []mediasession.Session
	if err := c.read(ctx, "Sessions", &rows); err != nil {
		return mediasession.Snapshot{}, err
	}
	sampled(rows)
	if len(rows) == 0 && rows != nil {
		return mediasession.Snapshot{}, nil
	}
	server, folders, err := c.verify(ctx)
	if err != nil {
		return mediasession.Snapshot{}, err
	}
	var allowed map[string]store.Library
	reader := mediasession.Reader{Server: server.ID, Profile: c.profileID, ValidItem: itemID.MatchString, ItemPath: "Users/" + c.profileID + "/Items/"}
	reader.Read = func(ctx context.Context, path string, target any) error {
		return sessionItemError(c.read(ctx, path, target))
	}
	reader.Library = func(ctx context.Context, id string) (store.Library, error) {
		if allowed == nil {
			libs, err := c.libraries(ctx, server, folders)
			if err != nil {
				return store.Library{}, err
			}
			allowed = map[string]store.Library{}
			for _, lib := range libs {
				if slices.Contains(selected, lib.ID) {
					allowed[lib.ID] = lib
				}
			}
		}
		var ancestors []mediasession.Ancestor
		if err := c.request(ctx, http.MethodGet, "Items/"+id+"/Ancestors", url.Values{"UserId": {c.profileID}}, nil, &ancestors); err != nil {
			return store.Library{}, sessionItemError(err)
		}
		return mediasession.Selected(ancestors, server.ID, allowed, func(a mediasession.Ancestor) string {
			return librarySelection(server.ID, a.ID, a.GUID)
		})
	}
	snap, err := reader.Snapshot(ctx, rows)
	// Emby advances running positions without client reports and exposes
	// no separate check-in clock. Paused reports hold the supplied position
	// and an omitted position on pause clears any previous estimate.
	for i := range snap.Sessions {
		state := &snap.Sessions[i].PlayState
		if state.IsPaused == nil || !*state.IsPaused {
			state.PositionTicks = nil
		}
	}
	return snap, err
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
