// SPDX-License-Identifier: GPL-2.0-or-later

package groups

// State describes setup, independent of temporary outages.
type State string

// Only Ready permits work.
const (
	Off        State = "off"
	NeedsSetup State = "needsSetup"
	Ready      State = "ready"
)

// Gate describes a group, its options and the connections available for its core work.
type Gate struct {
	State       State            `json:"state"`
	Options     map[Option]State `json:"options"`
	Connections map[string]bool  `json:"connections"`
}

// Resolution separates source permission from each feature that may use it.
type Resolution struct {
	Groups            map[Group]Gate   `json:"groups"`
	Sources           map[Source]State `json:"sources"`
	RecentlyAdded     map[string]bool  `json:"recentlyAdded"`
	VideoDiscovery    bool             `json:"videoDiscovery"`
	AlbumDiscovery    bool             `json:"albumDiscovery"`
	AlbumConfirmation bool             `json:"albumConfirmation"`
}

// Allows checks a connection for work that requires the group's core setup.
func (r Resolution) Allows(g Group, id string) bool {
	gate := r.Groups[g]
	return gate.State == Ready && gate.Connections[id]
}

func state(enabled, configured bool) State {
	if !enabled {
		return Off
	}
	if !configured {
		return NeedsSetup
	}
	return Ready
}

type inventory map[string][]string

func (s Settings) inventory(g Group, connections map[string]Connection) inventory {
	selected := make(inventory)
	if !s.Groups[g].Enabled {
		return selected
	}
	for id, c := range connections {
		u := s.Connections[id]
		if u.Paused || !u.selected(g) || !Supported(c.Kind).selected(g) {
			continue
		}
		switch c.Kind {
		case "lidarr":
			if g == Refreshes && !c.Webhook {
				continue
			}
		case "plex", "silo":
			if g != Playback && !c.Selected {
				continue
			}
		case "jellyfin", "emby":
			if !c.Selected {
				continue
			}
		}
		selected[c.Kind] = append(selected[c.Kind], id)
	}
	return selected
}

func (i inventory) permits(kind string, g Group, gate Gate) bool {
	video := len(i["radarr"])+len(i["sonarr"]) > 0
	switch kind {
	case "discord":
		return gate.Options[Discord] == Ready
	case "tautulli":
		return gate.Options[Tautulli] == Ready
	case "plex", "silo", "jellyfin", "emby":
		switch g {
		case Requests:
			return gate.Options[Availability] == Ready && (video || kind == "plex")
		case Refreshes:
			return video || kind == "plex" || kind == "silo"
		}
	}
	return true
}

// Resolve uses the current local connection inventory. It makes no provider calls.
func (s Settings) Resolve(connections map[string]Connection, p Providers) Resolution {
	r := Resolution{Groups: make(map[Group]Gate), Sources: make(map[Source]State), RecentlyAdded: make(map[string]bool)}
	anyEnabled := s.Groups[Requests].Enabled || s.Groups[Playback].Enabled || s.Groups[Refreshes].Enabled
	for _, src := range sources {
		configured := (src != TMDBAPI || p.TMDB) && (src != Fanart || p.Fanart)
		r.Sources[src] = state(anyEnabled && s.Sources[src], configured)
	}
	for g := range options {
		choice := s.Groups[g]
		gate := Gate{Options: make(map[Option]State), Connections: make(map[string]bool)}
		set := func(opt Option, configured bool) {
			gate.Options[opt] = state(choice.Enabled && choice.Options[opt], configured)
		}
		if choice.Enabled && choice.Options[RecentlyAdded] {
			for id, c := range connections {
				u := s.Connections[id]
				if u.RecentlyAdded && !u.Paused && Supported(c.Kind).RecentlyAdded && c.Selected {
					r.RecentlyAdded[id] = true
				}
			}
		}
		set(RecentlyAdded, len(r.RecentlyAdded) > 0)
		selected := s.inventory(g, connections)
		video := len(selected["radarr"])+len(selected["sonarr"]) > 0
		music := len(selected["lidarr"]) > 0
		plex := len(selected["plex"]) > 0
		catalog := plex || len(selected["silo"]) > 0
		server := catalog || len(selected["jellyfin"])+len(selected["emby"]) > 0
		switch g {
		case Requests:
			gate.State = state(choice.Enabled, video || music)
			r.VideoDiscovery = choice.Options[Discover] && video && r.Sources[TMDBAPI] == Ready
			r.AlbumDiscovery = choice.Options[Discover] && music
			set(Discover, r.VideoDiscovery || r.AlbumDiscovery)
			set(Availability, video && server || music && plex)
			set(Household, video)
			set(Tags, video || music)
			set(Rules, video || music)
		case Playback:
			gate.State = state(choice.Enabled, server)
			set(Recording, server)
			set(Tautulli, len(selected["tautulli"]) > 0 && plex && choice.Options[Recording])
		case Refreshes:
			gate.State = state(choice.Enabled, video && server || music && catalog)
			r.AlbumConfirmation = choice.Options[Confirmation] && music && plex
			set(Confirmation, video && server || r.AlbumConfirmation)
			set(Retries, gate.Options[Confirmation] == Ready)
			set(Comparison, video && catalog)
			set(ReportOnly, gate.Options[Comparison] == Ready)
		}
		set(Discord, len(selected["discord"]) > 0 && gate.State == Ready)
		mapped := false
		for kind, ids := range selected {
			if !selected.permits(kind, g, gate) {
				continue
			}
			for _, id := range ids {
				gate.Connections[id] = true
				mapped = mapped || connections[id].Mapped
			}
		}
		set(Anchor, p.Anchor)
		set(Mapping, mapped)
		r.Groups[g] = gate
	}
	return r
}
