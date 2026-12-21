// SPDX-License-Identifier: GPL-2.0-or-later

package groups

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestGroupCombinations(t *testing.T) {
	connections := map[string]Connection{"arr": {Kind: "radarr"}, "server": {Kind: "silo", Selected: true}}
	for mask := range 8 {
		t.Run(fmt.Sprintf("%03b", mask), func(t *testing.T) {
			s := Defaults()
			s.Connections["arr"] = Supported("radarr")
			s.Connections["server"] = Supported("silo")
			for bit, g := range []Group{Requests, Playback, Refreshes} {
				c := s.Groups[g]
				c.Enabled = mask&(1<<bit) != 0
				s.Groups[g] = c
			}
			r := s.Resolve(connections, Providers{TMDB: true, Fanart: true})
			require.Equal(t, mask&1 != 0, r.Allows(Requests, "arr"))
			require.False(t, r.Allows(Requests, "server"))
			require.Equal(t, mask&2 != 0, r.Allows(Playback, "server"))
			require.Equal(t, mask&2 != 0, r.Groups[Playback].Options[Recording] == Ready)
			require.Equal(t, mask&4 != 0, r.Allows(Refreshes, "arr"))
			require.Equal(t, mask&4 != 0, r.Allows(Refreshes, "server"))
			require.Len(t, r.Sources, 7)
			for _, v := range r.Sources {
				require.Equal(t, Off, v)
			}
			require.Empty(t, r.RecentlyAdded)
		})
	}
}

func TestAllGroupsOffSuppressesSavedSources(t *testing.T) {
	providers := Providers{TMDB: true, Fanart: true}
	s := Existing(providers)
	for g, choice := range s.Groups {
		choice.Enabled = false
		s.Groups[g] = choice
	}
	r := s.Resolve(nil, providers)
	require.Len(t, r.Sources, 7)
	for source, status := range r.Sources {
		require.True(t, s.Sources[source], source)
		require.Equal(t, Off, status, source)
	}
}

func TestSourceIndependence(t *testing.T) {
	s := Defaults()
	for _, source := range []Source{TMDBAPI, TMDBImages, TVDBImages, MusicBrainz, Fanart, CoverArtArchive, RemotePosters} {
		t.Run(string(source), func(t *testing.T) {
			s.Sources[source] = true
			defer func() { s.Sources[source] = false }()
			for name, value := range s.Resolve(nil, Providers{TMDB: true, Fanart: true}).Sources {
				require.Equal(t, source == name, value == Ready)
			}
			if source == Fanart || source == TMDBAPI {
				require.Equal(t, NeedsSetup, s.Resolve(nil, Providers{}).Sources[source])
			}
		})
	}
}

func TestDiscoverWithNoOutsideSources(t *testing.T) {
	s := Defaults(Requests)
	requests := s.Groups[Requests]
	connections := map[string]Connection{"movie": {Kind: "radarr"}, "music": {Kind: "lidarr"}}
	s.Connections["movie"] = Uses{Requests: true}
	s.Connections["music"] = Uses{Requests: true, Paused: true}
	r := s.Resolve(connections, Providers{TMDB: true})
	require.Equal(t, Ready, r.Groups[Requests].State)
	require.Equal(t, NeedsSetup, r.Groups[Requests].Options[Discover])
	s.Connections["music"] = Uses{Requests: true}
	r = s.Resolve(connections, Providers{})
	require.True(t, r.AlbumDiscovery)
	require.False(t, r.VideoDiscovery)
	require.Equal(t, Ready, r.Groups[Requests].Options[Discover])
	s.Sources[TMDBAPI] = true
	require.True(t, s.Resolve(connections, Providers{TMDB: true}).VideoDiscovery)
	requests.Options[Discover] = false
	r = s.Resolve(connections, Providers{TMDB: true})
	require.False(t, r.VideoDiscovery)
	require.False(t, r.AlbumDiscovery)
	require.Equal(t, Off, r.Groups[Requests].Options[Discover])
}

func TestRecentlyAddedHasItsOwnServerSelection(t *testing.T) {
	s := Defaults()
	s.Groups[Refreshes].Options[RecentlyAdded] = true
	connections := map[string]Connection{
		"only": {Kind: "plex", Selected: true}, "paused": {Kind: "silo", Selected: true},
		"unselected": {Kind: "silo"}, "other": {Kind: "jellyfin", Selected: true},
	}
	s.Connections["only"] = Uses{RecentlyAdded: true}
	s.Connections["paused"] = Uses{RecentlyAdded: true, Paused: true}
	s.Connections["unselected"] = Uses{RecentlyAdded: true}
	s.Connections["other"] = Uses{Refreshes: true}
	r := s.Resolve(connections, Providers{})
	require.Equal(t, map[string]bool{"only": true}, r.RecentlyAdded)
	require.Equal(t, Ready, r.Groups[Refreshes].Options[RecentlyAdded])
	require.Equal(t, NeedsSetup, r.Groups[Refreshes].State)
	require.False(t, r.Allows(Playback, "only"))
	require.False(t, r.Allows(Refreshes, "only"))
}

func TestRefreshPairs(t *testing.T) {
	for _, tc := range []struct {
		arr, server                     string
		hook, refresh, confirm, compare bool
	}{
		{"radarr", "jellyfin", false, true, true, false}, {"sonarr", "emby", false, true, true, false},
		{"sonarr", "silo", false, true, true, true}, {"radarr", "plex", false, true, true, true},
		{"lidarr", "plex", false, false, false, false}, {"lidarr", "plex", true, true, true, false},
		{"lidarr", "silo", true, true, false, false}, {"lidarr", "emby", true, false, false, false},
	} {
		t.Run(tc.arr+"-"+tc.server, func(t *testing.T) {
			s := Existing(Providers{})
			connections := map[string]Connection{"a": {Kind: tc.arr, Webhook: tc.hook}, "s": {Kind: tc.server, Selected: true}}
			s.Connections["a"] = Supported(tc.arr)
			s.Connections["s"] = Supported(tc.server)
			gate := s.Resolve(connections, Providers{}).Groups[Refreshes]
			require.Equal(t, tc.refresh, gate.State == Ready)
			require.Equal(t, tc.confirm, gate.Options[Confirmation] == Ready)
			require.Equal(t, tc.compare, gate.Options[Comparison] == Ready)
			s.Groups[Refreshes].Options[Confirmation] = false
			s.Groups[Refreshes].Options[Comparison] = false
			s.Groups[Refreshes].Options[ReportOnly] = true
			gate = s.Resolve(connections, Providers{}).Groups[Refreshes]
			require.NotEqual(t, Ready, gate.Options[Retries])
			require.NotEqual(t, Ready, gate.Options[ReportOnly])
		})
	}
}

func TestPlaybackRecordingAndImport(t *testing.T) {
	s := Existing(Providers{})
	connections := map[string]Connection{"p": {Kind: "plex"}, "t": {Kind: "tautulli"}}
	s.Connections["p"] = Uses{Playback: true}
	s.Connections["t"] = Uses{Playback: true}
	require.Equal(t, Ready, s.Resolve(connections, Providers{}).Groups[Playback].Options[Tautulli])
	s.Groups[Playback].Options[Recording] = false
	r := s.Resolve(connections, Providers{})
	require.True(t, r.Allows(Playback, "p"))
	require.False(t, r.Allows(Playback, "t"))
	require.Equal(t, Off, r.Groups[Playback].Options[Recording])
	require.NotEqual(t, Ready, r.Groups[Playback].Options[Tautulli])
}

func TestUsesAreScopedToTheSelectedGroup(t *testing.T) {
	s := Existing(Providers{})
	connections := map[string]Connection{
		"r": {Kind: "radarr"}, "s": {Kind: "silo", Selected: true, Mapped: true},
		"j": {Kind: "jellyfin", Selected: true}, "t": {Kind: "tautulli"}, "d": {Kind: "discord"},
	}
	s.Connections["r"] = Uses{Requests: true}
	s.Connections["s"] = Uses{Requests: true, Playback: true}
	s.Connections["j"] = Uses{Refreshes: true}
	s.Connections["t"] = Uses{Playback: true}
	s.Connections["d"] = Uses{Requests: true}
	r := s.Resolve(connections, Providers{})
	require.True(t, r.Allows(Requests, "s"))
	require.True(t, r.Allows(Requests, "d"))
	require.False(t, r.Allows(Playback, "d"))
	require.False(t, r.Allows(Playback, "j"))
	require.False(t, r.Allows(Playback, "t"))
	require.False(t, r.Allows(Refreshes, "j"))
	require.Equal(t, Ready, r.Groups[Requests].Options[Mapping])
	require.Equal(t, Ready, r.Groups[Requests].Options[Household])
	require.Equal(t, Off, r.Groups[Requests].Options[Anchor])
	require.Equal(t, NeedsSetup, r.Groups[Refreshes].State)
	s.Connections["s"] = Uses{Requests: true, Playback: true, Paused: true}
	r = s.Resolve(connections, Providers{})
	require.False(t, r.Allows(Requests, "s"))
	require.True(t, r.Allows(Requests, "r"))
	require.Equal(t, NeedsSetup, r.Groups[Requests].Options[Availability])
	require.Equal(t, NeedsSetup, r.Groups[Playback].State)
}
