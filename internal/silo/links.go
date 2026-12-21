// SPDX-License-Identifier: GPL-2.0-or-later

package silo

import (
	"context"
	"net/http"
	"net/url"
	"slices"
	"strings"
)

// VideoID validates the current native title in the selected library.
func (c *Client) VideoID(ctx context.Context, library, identity string, series bool) (string, error) {
	if !slices.Contains(c.connection.SelectedLibraries, library) {
		return "", &Error{Kind: ErrNotFound}
	}
	kind := "movie"
	if series {
		kind = "series"
	}
	id := kind + "-" + strings.ReplaceAll(identity, ":", "-")
	var title struct {
		ID   string `json:"content_id"`
		Type string `json:"type"`
	}
	if err := c.requestQuery(ctx, http.MethodGet, "/api/v2/catalog/items/"+url.PathEscape(id), url.Values{"library_id": {library}}, nil, &title); err != nil {
		return "", err
	}
	if title.ID != id || title.Type != kind {
		return "", &Error{Kind: ErrResponse}
	}
	return title.ID, nil
}
