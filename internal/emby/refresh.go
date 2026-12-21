// SPDX-License-Identifier: GPL-2.0-or-later

package emby

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"

	"github.com/curatebrr/curatebrr/internal/mediafile"
)

// Lookup rechecks visible libraries before matching mapped files.
func (c *Client) Lookup(ctx context.Context, selected, paths []string) ([]mediafile.Match, error) {
	server, folders, err := c.verify(ctx)
	if err != nil {
		return nil, err
	}
	libraries, err := c.libraries(ctx, server, folders)
	if err != nil {
		return nil, err
	}
	views := make(map[string]string, len(libraries))
	for _, library := range libraries {
		if _, duplicate := views[library.ID]; duplicate {
			return nil, ErrResponse
		}
		id, _, _ := strings.Cut(library.ID, ":")
		views[library.ID] = id
	}
	catalog := mediafile.Catalog{
		ServerID: server.ID, Views: views, ValidID: itemID.MatchString, Invalid: ErrResponse,
		Items: "Users/" + c.profileID + "/Items",
		Read: func(ctx context.Context, endpoint string, query url.Values, target any) error {
			return c.request(ctx, http.MethodGet, endpoint, query, nil, target)
		},
	}
	return catalog.Lookup(ctx, selected, paths)
}

// RefreshItem refreshes one indexed leaf without replacing existing metadata or images.
func (c *Client) RefreshItem(ctx context.Context, id string) error {
	if !itemID.MatchString(id) {
		return errors.New("invalid Emby item ID")
	}
	return c.request(ctx, http.MethodPost, "Items/"+id+"/Refresh", mediafile.RefreshQuery(), nil, nil)
}

// Modified reports exact mapped paths to the server's media monitor.
func (c *Client) Modified(ctx context.Context, paths []string) error {
	body, err := mediafile.ModifiedBody(paths)
	if err != nil {
		return err
	}
	return c.request(ctx, http.MethodPost, "Library/Media/Updated", nil, bytes.NewReader(body), nil)
}
