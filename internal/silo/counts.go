// SPDX-License-Identifier: GPL-2.0-or-later

package silo

import (
	"context"
	"net/http"
	"net/url"
)

// LibraryTotal reads only exact catalog totals. Silo requires a positive limit
// and has no season or music scope in its native catalog.
func (c *Client) LibraryTotal(ctx context.Context, library, mediaType string) (*int64, error) {
	switch mediaType {
	case "movie", "series", "episode":
	default:
		return nil, nil
	}
	query := url.Values{"library_id": {library}, "type": {mediaType}, "limit": {"1"}, "skip_total": {"false"}}
	var page struct {
		Total *int64 `json:"total"`
		Exact bool   `json:"total_exact"`
	}
	if err := c.requestQuery(ctx, http.MethodGet, "/api/v2/catalog", query, nil, &page); err != nil {
		return nil, err
	}
	if !page.Exact {
		return nil, nil
	}
	return page.Total, nil
}
