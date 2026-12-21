// SPDX-License-Identifier: GPL-2.0-or-later

package watch

import (
	"regexp"
	"strconv"
	"strings"

	"github.com/curatebrr/curatebrr/internal/plex"
	"github.com/curatebrr/curatebrr/internal/store"
)

var musicBrainzGUID = regexp.MustCompile(`^[[:xdigit:]]{8}-[[:xdigit:]]{4}-[[:xdigit:]]{4}-[[:xdigit:]]{4}-[[:xdigit:]]{12}$`)

func plexIdentity(item plex.WatchItem, series plex.WatchItem) store.Play {
	p := store.Play{MediaType: new("other"), Title: optional(item.Title), SeriesTitle: optional(item.GrandparentTitle)}
	if item.Type == "movie" || item.Type == "episode" || item.Type == "track" {
		p.MediaType = new(item.Type)
	}
	p.PlexGUID = optional(item.GUID)
	guids := make([]string, 0, 1+len(item.GUIDs))
	guids = append(guids, item.GUID)
	for _, guid := range item.GUIDs {
		guids = append(guids, guid.ID)
		if p.PlexGUID == nil {
			p.PlexGUID = optional(guid.ID)
		}
	}
	for _, guid := range guids {
		applyGUID(&p, item.Type, guid, false)
	}
	if item.Type == "episode" {
		if item.ParentIndex != nil {
			p.SeasonNumber = item.ParentIndex
		}
		if item.Index != nil {
			p.EpisodeNumber = item.Index
		}
		for _, guid := range append([]string{series.GUID}, guidStrings(series)...) {
			applyGUID(&p, "episode", guid, true)
		}
	}
	if p.PlexGUID == nil {
		p.NativeItemID = optional(item.RatingKey)
	}

	return p
}

func guidStrings(item plex.WatchItem) []string {
	result := make([]string, 0, len(item.GUIDs))
	for _, guid := range item.GUIDs {
		result = append(result, guid.ID)
	}
	return result
}

func applyGUID(p *store.Play, kind, guid string, series bool) {
	clean, _, _ := strings.Cut(guid, "?")
	provider, id, ok := strings.Cut(clean, "://")
	if !ok || id == "" {
		return
	}
	switch provider {
	case "tmdb", "com.plexapp.agents.themoviedb":
		if kind == "movie" {
			if n, err := strconv.ParseInt(id, 10, 64); err == nil && n > 0 {
				p.TMDBID = &n
			}
		}
	case "tvdb", "com.plexapp.agents.thetvdb":
		parts := strings.Split(id, "/")
		if series || (kind == "episode" && provider == "com.plexapp.agents.thetvdb") {
			if n, err := strconv.ParseInt(parts[0], 10, 64); err == nil && n > 0 {
				p.TVDBID = &n
			}
			if len(parts) >= 3 {
				if n, err := strconv.ParseInt(parts[1], 10, 64); err == nil {
					p.SeasonNumber = &n
				}
				if n, err := strconv.ParseInt(parts[2], 10, 64); err == nil {
					p.EpisodeNumber = &n
				}
			}
		}
	case "mbid":
		if kind == "track" {
			p.MusicBrainzID = &id
		}
	case "com.plexapp.agents.plexmusic":
		if kind != "track" {
			return
		}
		if mbid, ok := strings.CutPrefix(id, "mbid/"); ok && mbid != "" {
			p.MusicBrainzID = &mbid
			return
		}
		if mbid, ok := strings.CutPrefix(id, "mbid://"); ok && mbid != "" {
			p.MusicBrainzID = &mbid
			return
		}
		for _, part := range strings.Split(id, "/") {
			if musicBrainzGUID.MatchString(part) {
				p.MusicBrainzID = &part
				return
			}
		}
	}
}
