// SPDX-License-Identifier: GPL-2.0-or-later

package jellyfin

import (
	"bytes"
	"context"
	"net/http"
	"net/url"

	"github.com/curatebrr/curatebrr/internal/mediafile"
)

// Lookup rechecks visible libraries before matching mapped files.
func (c *Client) Lookup(ctx context.Context, selected, paths []string) ([]mediafile.Match, error) {
	server, err := c.Identity(ctx)
	if err != nil {
		return nil, err
	}
	libraries, err := c.libraries(ctx, server)
	if err != nil {
		return nil, err
	}
	views := make(map[string]string, len(libraries))
	for _, library := range libraries {
		if _, duplicate := views[library.ID]; duplicate {
			return nil, ErrResponse
		}
		views[library.ID] = library.ID
	}
	catalog := mediafile.Catalog{
		ServerID: server.ID, Views: views, ValidID: itemID.MatchString, Invalid: ErrResponse,
		Items: "Items",
		Read: func(ctx context.Context, endpoint string, query url.Values, target any) error {
			return c.request(ctx, http.MethodGet, endpoint, query, nil, target)
		},
	}
	return catalog.Lookup(ctx, selected, paths)
}

// Modified reports exact mapped paths to the server's media monitor.
func (c *Client) Modified(ctx context.Context, paths []string) error {
	body, err := mediafile.ModifiedBody(paths)
	if err != nil {
		return err
	}
	return c.request(ctx, http.MethodPost, "Library/Media/Updated", nil, bytes.NewReader(body), nil)
}
