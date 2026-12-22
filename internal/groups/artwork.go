// SPDX-License-Identifier: GPL-2.0-or-later

package groups

import (
	"net/url"
	"slices"
	"strings"
)

// SourceAccess applies resolved permissions to lookups and artwork.
type SourceAccess struct {
	Resolution
}

// Enabled reports whether the source has permission and its required setup.
func (a SourceAccess) Enabled(source Source) bool {
	return a.Sources[source] == Ready
}

// BrowserSources lists usable sources without connection or account details.
func (a SourceAccess) BrowserSources(household bool) string {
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
	if raw == "" {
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
