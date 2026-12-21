// SPDX-License-Identifier: GPL-2.0-or-later

package silo

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"time"
)

// Addition contains only the catalog fields needed by Home.
type Addition struct {
	ID            string     `json:"content_id"`
	Type          string     `json:"type"`
	Title         string     `json:"title"`
	AddedAt       *time.Time `json:"added_at"`
	TMDBID        string     `json:"tmdb_id"`
	SeriesID      string     `json:"series_id"`
	SeriesTitle   string     `json:"series_title"`
	SeasonNumber  *int64     `json:"season_number"`
	EpisodeNumber *int64     `json:"episode_number"`
}

// RecentlyAdded requests a single native catalog page, without fetching item details.
func (c *Client) RecentlyAdded(ctx context.Context, library, mediaType string, limit int) ([]Addition, error) {
	query := url.Values{"library_id": {library}, "type": {mediaType}, "sort": {"-added_at"}, "limit": {strconv.Itoa(limit)}, "skip_total": {"true"}}
	var page struct {
		Items []Addition `json:"items"`
	}
	if err := c.requestQuery(ctx, http.MethodGet, "/api/v2/catalog", query, nil, &page); err != nil {
		return nil, err
	}
	if page.Items == nil {
		return nil, &Error{Kind: ErrResponse}
	}
	return page.Items[:min(limit, len(page.Items))], nil
}

// HasVideo checks a native movie or episode against selected library paths in one catalog read.
func (c *Client) HasVideo(ctx context.Context, id string) (bool, error) {
	var item struct {
		catalogTitle
		ID string `json:"content_id"`
	}
	err := c.request(ctx, http.MethodGet, "/api/v2/catalog/items/"+url.PathEscape(id), nil, &item)
	if errors.Is(err, ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if item.ID != id {
		return false, nil
	}
	for _, library := range c.connection.Libraries {
		if !slices.Contains(c.connection.SelectedLibraries, library.ID) {
			continue
		}
		for _, version := range item.Versions {
			if c.inLibrary(version.Path, library) {
				return true, nil
			}
		}
	}
	return false, nil
}
