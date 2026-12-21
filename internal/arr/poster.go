// SPDX-License-Identifier: GPL-2.0-or-later

package arr

import (
	"net/url"
	"strings"
)

// arrImage is one entry of a Radarr or Sonarr title's images.
type arrImage struct {
	CoverType string `json:"coverType"`
	RemoteURL string `json:"remoteUrl"`
}

// posterHosts are the public image hosts Radarr and Sonarr take posters from. The arr's own
// MediaCover URL is never kept: reading it needs the arr's API key.
var posterHosts = map[string]bool{
	"image.tmdb.org":       true,
	"artworks.thetvdb.com": true,
	"thetvdb.com":          true,
	"www.thetvdb.com":      true,
}

// remotePoster returns the first poster on a public TMDB or TVDB host, without credentials,
// query or fragment, or "" when there is none. A full-size TMDB poster is asked for at w342,
// the size title pages use.
func remotePoster(images []arrImage) string {
	for _, image := range images {
		if image.CoverType != "poster" {
			continue
		}
		u, err := url.Parse(image.RemoteURL)
		if err != nil || u.Scheme != "https" || u.User != nil || !posterHosts[strings.ToLower(u.Hostname())] || u.Port() != "" || u.Path == "" {
			continue
		}
		if strings.EqualFold(u.Hostname(), "image.tmdb.org") {
			if rest, ok := strings.CutPrefix(u.Path, "/t/p/original/"); ok {
				u.Path = "/t/p/w342/" + rest
			}
		}
		u.RawQuery, u.Fragment, u.RawFragment, u.ForceQuery, u.RawPath = "", "", "", false, ""
		return u.String()
	}
	return ""
}
