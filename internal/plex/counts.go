// SPDX-License-Identifier: GPL-2.0-or-later

package plex

import (
	"context"
	"net/http"
	"net/url"
)

// LibraryTotal asks Plex for the size of a section's result without any metadata rows.
func (c *Client) LibraryTotal(ctx context.Context, library, mediaType string) (*int64, error) {
	kind := map[string]string{"movie": "1", "series": "2", "season": "3", "episode": "4", "artist": "8", "album": "9", "track": "10"}[mediaType]
	if kind == "" {
		return nil, nil
	}
	query := url.Values{"type": {kind}, "X-Plex-Container-Start": {"0"}, "X-Plex-Container-Size": {"0"}}
	var result struct {
		Container *struct {
			Total *int64 `json:"totalSize"`
		} `json:"MediaContainer"`
	}
	if err := c.request(ctx, http.MethodGet, "/library/sections/"+url.PathEscape(library)+"/all", query, &result); err != nil {
		return nil, err
	}
	if result.Container == nil {
		return nil, &Error{Kind: ErrResponse}
	}
	return result.Container.Total, nil
}
