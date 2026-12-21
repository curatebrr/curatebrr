// SPDX-License-Identifier: GPL-2.0-or-later

package groups

import (
	"net/url"
	"slices"
	"strings"
)

// SourceAccess keeps the pre-chooser behavior until the owner saves a selection.
type SourceAccess struct {
	Resolution
	Legacy bool
}

// Enabled permits legacy lookups until a selection makes source readiness mandatory.
func (a SourceAccess) Enabled(source Source) bool {
	return a.Legacy || a.Sources[source] == Ready
}

// Allows preserves legacy connection use until the owner chooses groups.
func (a SourceAccess) Allows(group Group, id string) bool {
	return a.Legacy || a.Resolution.Allows(group, id)
}

// BrowserSources lists usable sources without connection or account details.
func (a SourceAccess) BrowserSources(household bool) string {
	if a.Legacy {
		return ""
	}
	var ready []string
	for _, s := range sources {
		if household && s != TMDBAPI && s != TMDBImages {
			continue
		}
		if a.Enabled(s) {
			ready = append(ready, string(s))
		}
	}
	if !household && a.Groups[Requests].Options[Availability] == Ready {
		ready = append(ready, "library")
	}
	slices.Sort(ready)
	return strings.Join(append([]string{"selected"}, ready...), ",")
}

// ImageSource assigns a poster to its host, regardless of which catalog supplied it.
func ImageSource(host string) Source {
	host = strings.TrimRight(strings.ToLower(host), ".")
	if host == "api.themoviedb.org" {
		return TMDBAPI
	}
	for domain, source := range imageDomains {
		if host == domain || strings.HasSuffix(host, "."+domain) {
			return source
		}
	}
	return RemotePosters
}

var imageDomains = map[string]Source{
	"tmdb.org":            TMDBImages,
	"themoviedb.org":      TMDBImages,
	"thetvdb.com":         TVDBImages,
	"tvdb.com":            TVDBImages,
	"musicbrainz.org":     MusicBrainz,
	"fanart.tv":           Fanart,
	"coverartarchive.org": CoverArtArchive,
	"archive.org":         CoverArtArchive,
}

// Poster applies current permission to both stored posters and new lookup results.
func (a SourceAccess) Poster(raw string) string {
	if raw == "" || a.Legacy {
		return raw
	}
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || (u.Scheme != "https" && u.Scheme != "http") || u.User != nil {
		return ""
	}
	if source := ImageSource(u.Hostname()); source == TMDBAPI || !a.Enabled(source) {
		return ""
	}
	return raw
}
