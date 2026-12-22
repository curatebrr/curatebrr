// SPDX-License-Identifier: GPL-2.0-or-later

package plex

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
)

// MusicItem holds one Plex artist, album or track.
type MusicItem struct {
	Thumb            string          `json:"thumb"`
	LibrarySectionID json.RawMessage `json:"librarySectionID"`
	RatingKey        string          `json:"ratingKey"`
	Title            string          `json:"title"`
	ParentTitle      string          `json:"parentTitle"`
	Type             string          `json:"type"`
	Index            int             `json:"index"`
	Disc             int             `json:"parentIndex"`
	GUID             string          `json:"guid"`
	GUIDs            []struct {
		ID string `json:"id"`
	} `json:"Guid"`
}

// MusicBrainzIDs returns the distinct IDs in current and legacy Plex GUIDs.
func (m MusicItem) MusicBrainzIDs() []string {
	guids := make([]string, 0, 1+len(m.GUIDs))
	guids = append(guids, m.GUID)
	for _, guid := range m.GUIDs {
		guids = append(guids, guid.ID)
	}
	ids := []string{}
	for _, guid := range guids {
		address, err := url.Parse(guid)
		if err != nil {
			continue
		}
		switch strings.ToLower(address.Scheme) {
		case "mbid", "musicbrainz", "musicbrainzartist", "musicbrainzalbum":
			id := address.Host
			if address.Path != "" && address.Path != "/" {
				id = strings.Trim(address.Path, "/")
			}
			if address.Opaque != "" {
				id = address.Opaque
			}
			ids = append(ids, strings.ToLower(id))
		case "com.plexapp.agents.lastfm":
			// Legacy artist GUIDs contain an MBID. Legacy album GUIDs can
			// instead contain artist/album names, which are not external IDs.
			if len(address.Host) == 36 && strings.Count(address.Host, "-") == 4 && address.Path == "" {
				ids = append(ids, strings.ToLower(address.Host))
			}
		}
	}
	return slices.Compact(slices.Sorted(slices.Values(ids)))
}

// PlayingTrack includes the album references reported for a playing item.
type PlayingTrack struct {
	WatchItem
	ParentGUID      string `json:"parentGuid"`
	ParentTitle     string `json:"parentTitle"`
	ParentRatingKey string `json:"parentRatingKey"`
	ParentThumb     string `json:"parentThumb"`
}

// PlayingTrack reads one item by its server-local key.
func (c *Client) PlayingTrack(ctx context.Context, key string) (PlayingTrack, error) {
	var result struct {
		Container struct {
			Items []PlayingTrack `json:"Metadata"`
		} `json:"MediaContainer"`
	}
	if err := c.request(ctx, http.MethodGet, "/library/metadata/"+url.PathEscape(key), url.Values{"includeGuids": {"1"}}, &result); err != nil {
		return PlayingTrack{}, err
	}
	if len(result.Container.Items) != 1 {
		return PlayingTrack{}, &Error{Kind: ErrResponse}
	}
	return result.Container.Items[0], nil
}

// MusicAlbum reads album metadata for a parent key.
func (c *Client) MusicAlbum(ctx context.Context, key string) ([]MusicItem, error) {
	return c.musicMetadata(ctx, "/library/metadata/"+url.PathEscape(key), url.Values{"includeGuids": {"1"}}, "album", nil)
}

// MusicChildren reads the albums of an artist or the tracks of an album.
func (c *Client) MusicChildren(ctx context.Context, key, kind string, budget *AlbumBudget) ([]MusicItem, error) {
	return c.musicMetadata(ctx, "/library/metadata/"+url.PathEscape(key)+"/children", url.Values{"includeGuids": {"1"}}, kind, budget)
}

// MusicArtists reads artists in one library, optionally filtered by title.
func (c *Client) MusicArtists(ctx context.Context, library, title string) ([]MusicItem, error) {
	query := url.Values{"type": {"8"}, "includeGuids": {"1"}}
	if title != "" {
		query.Set("title", title)
	}
	return c.musicMetadata(ctx, "/library/sections/"+url.PathEscape(library)+"/all", query, "artist", nil)
}

// MusicAlbums filters one library by exact artist when supplied, otherwise by album title.
func (c *Client) MusicAlbums(ctx context.Context, library, title, artist string, budget *AlbumBudget) ([]MusicItem, error) {
	query := url.Values{"type": {"9"}, "includeGuids": {"1"}}
	if artist != "" {
		query.Set("artist.title=", artist)
	} else {
		query.Set("title", title)
	}
	return c.musicMetadata(ctx, "/library/sections/"+url.PathEscape(library)+"/all", query, "album", budget)
}

// AlbumBudget limits a single imported release lookup across album and track pages.
type AlbumBudget struct {
	remaining  int
	releaseIDs []string
}

// NewAlbumBudget reserves reads for one release group and its known editions.
func NewAlbumBudget(reads int, group string, editions []string) *AlbumBudget {
	return &AlbumBudget{remaining: reads, releaseIDs: append([]string{group}, editions...)}
}

// Matches reports whether Plex identifies this release group or one of its editions.
func (b *AlbumBudget) Matches(album MusicItem) bool {
	return slices.ContainsFunc(album.MusicBrainzIDs(), func(id string) bool {
		return slices.ContainsFunc(b.releaseIDs, func(wanted string) bool { return strings.EqualFold(id, wanted) })
	})
}

func (c *Client) musicMetadata(ctx context.Context, endpoint string, query url.Values, kind string, budget *AlbumBudget) ([]MusicItem, error) {
	if budget != nil {
		query.Set("X-Plex-Container-Size", "500")
	}
	items := []MusicItem{}
	seen := map[string]bool{}
	start, pageSize := 0, 0
	for {
		var response struct {
			Container *struct {
				Size   *int        `json:"size"`
				Offset *int        `json:"offset"`
				Total  *int        `json:"totalSize"`
				Items  []MusicItem `json:"Metadata"`
			} `json:"MediaContainer"`
		}
		if budget != nil {
			if budget.remaining == 0 {
				return nil, &Error{Kind: ErrResponse}
			}
			budget.remaining--
		}
		if err := c.request(ctx, http.MethodGet, endpoint, query, &response); err != nil {
			return nil, err
		}
		page := response.Container
		if page == nil || (page.Items == nil && page.Size == nil && page.Total == nil) || (page.Size != nil && *page.Size != len(page.Items)) || (page.Offset != nil && *page.Offset != start) || (start > 0 && page.Offset == nil) || (page.Total != nil && *page.Total < start+len(page.Items)) {
			return nil, &Error{Kind: ErrResponse}
		}
		for _, item := range page.Items {
			if item.RatingKey == "" || item.Type != kind {
				return nil, &Error{Kind: ErrResponse}
			}
			if !seen[item.RatingKey] {
				items = append(items, item)
				seen[item.RatingKey] = true
			}
		}
		if budget != nil && kind == "album" && slices.ContainsFunc(items, budget.Matches) {
			return items, nil
		}
		start += len(page.Items)
		if page.Total != nil {
			if start >= *page.Total {
				return items, nil
			}
			if len(page.Items) == 0 {
				return nil, &Error{Kind: ErrResponse}
			}
		} else if page.Size != nil || len(page.Items) == 0 || (pageSize > 0 && len(page.Items) < pageSize) {
			return items, nil
		}
		if budget != nil && kind == "album" {
			return nil, &Error{Kind: ErrResponse}
		}
		pageSize = len(page.Items)
		query.Set("X-Plex-Container-Start", strconv.Itoa(start))
		query.Set("X-Plex-Container-Size", strconv.Itoa(pageSize))
	}
}
