// SPDX-License-Identifier: GPL-2.0-or-later

package watch

import (
	"net/http"

	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
)

func pollingAllowed(rt store.Runtime, c store.Connection) bool {
	if !rt.Allows(groups.Playback, c.ID) {
		return false
	}
	switch c.Kind {
	case "silo":
		return rt.Option(groups.Playback, groups.Recording)
	case "tautulli":
		return rt.Option(groups.Playback, groups.Tautulli)
	case "jellyfin", "emby", "plex":
		return true
	}
	return false
}

func (s *Service) playbackTransport(rt store.Runtime, ids ...string) http.RoundTripper {
	return store.Guard(s.db, s.transport, func(current store.Runtime) bool {
		if current.Revisions[groups.Playback] != rt.Revisions[groups.Playback] {
			return false
		}
		for _, id := range ids {
			if !current.Allows(groups.Playback, id) {
				return false
			}
		}
		return true
	})
}

func (s *Service) recentTransport(id string) http.RoundTripper {
	return store.Guard(s.db, s.transport, func(rt store.Runtime) bool { return !rt.Chosen || rt.Resolution.RecentlyAdded[id] })
}
