// SPDX-License-Identifier: GPL-2.0-or-later

package plex

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
)

// Addition carries the album artist or episode's series alongside the item's own metadata.
type Addition struct {
	WatchItem
	LibrarySectionID json.Number `json:"librarySectionID"`
	AddedAt          *int64      `json:"addedAt"`
	ParentTitle      string      `json:"parentTitle"`
	GrandparentGUID  string      `json:"grandparentGuid"`
}

// RecentlyAdded reads one bounded section page without grouping episodes into seasons.
func (c *Client) RecentlyAdded(ctx context.Context, library, mediaType string, limit int) ([]Addition, error) {
	query := url.Values{"sort": {"addedAt:desc"}}
	if kind := map[string]string{"movie": "1", "episode": "4", "album": "9"}[mediaType]; kind != "" {
		query.Set("type", kind)
	}
	return c.additions(ctx, library, query, limit)
}

// AdditionCandidates reads a single filtered page for a movie or one episode.
func (c *Client) AdditionCandidates(ctx context.Context, library, guid, title string, season, episode *int64) ([]Addition, error) {
	query := url.Values{"type": {"1"}}
	prefix := ""
	if season != nil && episode != nil {
		query.Set("type", "4")
		query.Set("season.index", strconv.FormatInt(*season, 10))
		query.Set("episode.index", strconv.FormatInt(*episode, 10))
		prefix = "show."
	}
	if guid != "" {
		query.Set(prefix+"guid", guid)
	} else {
		query.Set(prefix+"title", title)
	}
	return c.additions(ctx, library, query, 2)
}

func (c *Client) additions(ctx context.Context, library string, query url.Values, limit int) ([]Addition, error) {
	query.Set("X-Plex-Container-Start", "0")
	query.Set("X-Plex-Container-Size", strconv.Itoa(limit))
	query.Set("includeGuids", "1")
	var result struct {
		Container *struct {
			Items []Addition `json:"Metadata"`
			Size  *int       `json:"size"`
		} `json:"MediaContainer"`
	}
	endpoint := "/library/all"
	if library != "" {
		endpoint = "/library/sections/" + url.PathEscape(library) + "/all"
	}
	if err := c.request(ctx, http.MethodGet, endpoint, query, &result); err != nil {
		return nil, err
	}
	page := result.Container
	if page == nil || (page.Size == nil && page.Items == nil) || (page.Size != nil && *page.Size != len(page.Items)) {
		return nil, &Error{Kind: ErrResponse}
	}
	return page.Items[:min(limit, len(page.Items))], nil
}
