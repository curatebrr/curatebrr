// SPDX-License-Identifier: GPL-2.0-or-later

// Package groups resolves owner choices against local configuration without contacting providers.
package groups

import (
	"errors"
	"maps"
	"slices"
)

// Group identifies an independent feature set.
type Group string

// The three groups may be enabled in any combination.
const (
	Requests  Group = "requests"
	Playback  Group = "playback"
	Refreshes Group = "refreshes"
)

// Option is a switch scoped to one group.
type Option string

// Options retain their saved value when a prerequisite is off.
const (
	Discover      Option = "discover"
	Availability  Option = "availability"
	Household     Option = "household"
	Tags          Option = "tags"
	Rules         Option = "rules"
	Recording     Option = "recording"
	Tautulli      Option = "tautulli"
	Confirmation  Option = "confirmation"
	Retries       Option = "retries"
	Comparison    Option = "comparison"
	ReportOnly    Option = "reportOnly"
	RecentlyAdded Option = "recentlyAdded"
	Discord       Option = "discord"
	Anchor        Option = "anchor"
	Mapping       Option = "mapping"
)

// Source identifies a separately controlled outside service.
type Source string

// An API switch never grants permission to load images.
const (
	TMDBAPI         Source = "tmdbApi"
	TMDBImages      Source = "tmdbImages"
	TVDBImages      Source = "tvdbImages"
	MusicBrainz     Source = "musicBrainz"
	Fanart          Source = "fanart"
	CoverArtArchive Source = "coverArtArchive"
	RemotePosters   Source = "remotePosters"
)

var options = map[Group][]Option{
	Requests:  {Discover, Availability, Household, Tags, Rules},
	Playback:  {Recording, Tautulli},
	Refreshes: {Confirmation, Retries, Comparison, ReportOnly},
}

var sources = []Source{TMDBAPI, TMDBImages, TVDBImages, MusicBrainz, Fanart, CoverArtArchive, RemotePosters}

// Choice holds the owner's settings, independent of readiness.
type Choice struct {
	Enabled bool            `json:"enabled"`
	Options map[Option]bool `json:"options"`
}

// Uses selects work for one connection. Pause retains the selections.
type Uses struct {
	Requests      bool `json:"requests"`
	Playback      bool `json:"playback"`
	Refreshes     bool `json:"refreshes"`
	RecentlyAdded bool `json:"recentlyAdded"`
	Paused        bool `json:"paused"`
}

// Supported returns all possible selections, including uses with missing setup.
func Supported(kind string) Uses {
	switch kind {
	case "radarr", "sonarr", "lidarr":
		return Uses{Requests: true, Refreshes: true}
	case "plex", "silo", "jellyfin", "emby", "discord":
		return Uses{Requests: true, Playback: true, Refreshes: true, RecentlyAdded: kind == "plex" || kind == "silo"}
	case "tautulli":
		return Uses{Playback: true}
	}
	return Uses{}
}

// ValidFor checks the requested uses against the connection's capabilities.
func (u Uses) ValidFor(kind string) bool {
	allowed := Supported(kind)
	return (!u.Requests || allowed.Requests) && (!u.Playback || allowed.Playback) && (!u.Refreshes || allowed.Refreshes) && (!u.RecentlyAdded || allowed.RecentlyAdded)
}

// Settings is a complete replacement, including explicit opt-outs.
type Settings struct {
	Groups      map[Group]Choice `json:"groups"`
	Sources     map[Source]bool  `json:"sources"`
	Connections map[string]Uses  `json:"connections"`
}

// Defaults prepares an unsaved chooser. Discover may use Lidarr without TMDB.
func Defaults(enabled ...Group) Settings {
	if len(enabled) == 0 {
		enabled = []Group{Refreshes}
	}
	s := Settings{Groups: make(map[Group]Choice), Sources: make(map[Source]bool), Connections: make(map[string]Uses)}
	for g, names := range options {
		opts := map[Option]bool{RecentlyAdded: false, Discord: false, Anchor: false, Mapping: false}
		for _, o := range names {
			opts[o] = o == Recording || o == Discover && len(enabled) == 1 && enabled[0] == Requests
		}
		s.Groups[g] = Choice{Enabled: slices.Contains(enabled, g), Options: opts}
	}
	for _, src := range sources {
		s.Sources[src] = false
	}
	return s
}

// Providers describes configured dependencies, never their health or credentials.
type Providers struct {
	TMDB, Fanart, Anchor bool
}

// Connection holds local evidence for a connection without its credentials.
type Connection struct {
	Kind     string
	Selected bool
	Webhook  bool
	Mapped   bool
}

// Validate rejects partial settings and selections that don't belong to the saved connections.
func (s Settings) Validate(connections map[string]Connection) error {
	template := Defaults()
	if len(s.Groups) != len(template.Groups) || len(s.Connections) != len(connections) || !sameKeys(s.Sources, template.Sources) {
		return errors.New("incomplete group settings")
	}
	for g, c := range template.Groups {
		if !sameKeys(s.Groups[g].Options, c.Options) {
			return errors.New("invalid group options")
		}
	}
	for id, c := range connections {
		u, ok := s.Connections[id]
		if !ok || !u.ValidFor(c.Kind) {
			return errors.New("invalid connection use")
		}
	}
	return nil
}

func sameKeys[K comparable](a, b map[K]bool) bool {
	return maps.EqualFunc(a, b, func(bool, bool) bool { return true })
}

// Changed reports whether a group needs a new revision, including pauses of its uses.
func (s Settings) Changed(next Settings, g Group) bool {
	a, b := s.Groups[g], next.Groups[g]
	if a.Enabled != b.Enabled || !maps.Equal(a.Options, b.Options) {
		return true
	}
	for id, u := range next.Connections {
		if _, exists := s.Connections[id]; !exists && (u.selected(g) || b.Options[RecentlyAdded] && u.RecentlyAdded) {
			return true
		}
	}
	for id, old := range s.Connections {
		u := next.Connections[id]
		if old.selected(g) != u.selected(g) || old.Paused != u.Paused && u.selected(g) {
			return true
		}
		if b.Options[RecentlyAdded] && (old.RecentlyAdded != u.RecentlyAdded || old.Paused != u.Paused && u.RecentlyAdded) {
			return true
		}
	}
	return false
}

func (u Uses) selected(g Group) bool {
	switch g {
	case Requests:
		return u.Requests
	case Playback:
		return u.Playback
	case Refreshes:
		return u.Refreshes
	}
	return false
}

// Existing preserves pre-chooser behavior, including explicitly empty provider keys.
func Existing(p Providers) Settings {
	s := Defaults()
	for g, choice := range s.Groups {
		choice.Enabled = true
		for o := range choice.Options {
			choice.Options[o] = o != ReportOnly && (o != Anchor || p.Anchor)
		}
		s.Groups[g] = choice
	}
	for src := range s.Sources {
		s.Sources[src] = true
	}
	s.Sources[TMDBAPI] = p.TMDB
	s.Sources[Fanart] = p.Fanart
	return s
}
