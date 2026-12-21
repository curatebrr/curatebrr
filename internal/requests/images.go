// SPDX-License-Identifier: GPL-2.0-or-later

package requests

import (
	"encoding/json"
	"net/url"

	"github.com/curatebrr/curatebrr/internal/groups"
)

type lookupImage struct {
	CoverType string `json:"coverType"`
	RemoteURL string `json:"remoteUrl"`
}

func publicURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return ""
	}
	u.User, u.RawQuery, u.Fragment, u.RawFragment = nil, "", "", ""
	u.ForceQuery = false
	return u.String()
}

func lookupPoster(images []lookupImage, saved string) string {
	for _, image := range images {
		if image.CoverType == "poster" || image.CoverType == "cover" {
			if address := publicURL(image.RemoteURL); address != "" {
				return address
			}
		}
	}
	return publicURL(saved)
}

// UnmarshalJSON decodes a movie and selects a remote poster without URL credentials, queries or fragments.
func (m *Movie) UnmarshalJSON(data []byte) error {
	type plain Movie
	var value struct {
		plain
		Images []lookupImage `json:"images"`
	}
	if err := json.Unmarshal(data, &value); err != nil {
		return err
	}
	*m = Movie(value.plain)
	m.PosterURL = lookupPoster(value.Images, m.PosterURL)
	return nil
}

// UnmarshalJSON decodes a series with a sanitized remote poster and discards
// season statistics when the series has no managed Sonarr ID.
func (s *Series) UnmarshalJSON(data []byte) error {
	type plain Series
	var value struct {
		plain
		Images []lookupImage `json:"images"`
	}
	if err := json.Unmarshal(data, &value); err != nil {
		return err
	}
	*s = Series(value.plain)
	s.PosterURL = lookupPoster(value.Images, s.PosterURL)
	if s.ID <= 0 {
		for i := range s.Seasons {
			s.Seasons[i].Statistics = nil
		}
	}
	return nil
}

// UnmarshalJSON decodes an artist and selects a remote poster without URL credentials, queries or fragments.
func (a *Artist) UnmarshalJSON(data []byte) error {
	type plain Artist
	var value struct {
		plain
		Images []lookupImage `json:"images"`
	}
	if err := json.Unmarshal(data, &value); err != nil {
		return err
	}
	*a = Artist(value.plain)
	a.PosterURL = lookupPoster(value.Images, a.PosterURL)
	return nil
}

// UnmarshalJSON decodes an album and selects remote cover art without URL credentials, queries or fragments.
func (a *Album) UnmarshalJSON(data []byte) error {
	type plain Album
	var value struct {
		plain
		Images []lookupImage `json:"images"`
	}
	if err := json.Unmarshal(data, &value); err != nil {
		return err
	}
	*a = Album(value.plain)
	a.PosterURL = lookupPoster(value.Images, a.PosterURL)
	return nil
}

func (a *Album) filterArt(access groups.SourceAccess) {
	a.PosterURL = access.Poster(a.PosterURL)
	a.Artist.PosterURL = access.Poster(a.Artist.PosterURL)
}
