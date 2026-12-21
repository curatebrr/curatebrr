// SPDX-License-Identifier: GPL-2.0-or-later

package silo

import (
	"context"
	"net/http"
	"net/url"
)

// PlexImportedHistory counts Silo-created Plex history, not a guessed row match.
func (c *Client) PlexImportedHistory(ctx context.Context) (int, error) {
	count := 0
	cursor := ""
	for {
		var page struct {
			Items []struct {
				Source  string `json:"source_type"`
				Created int    `json:"history_created"`
			} `json:"items"`
			Page *struct {
				More bool   `json:"has_more"`
				Next string `json:"next_cursor"`
			} `json:"page"`
		}
		err := c.requestQuery(ctx, http.MethodGet, "/api/v2/admin/history-imports/runs", url.Values{"limit": {"200"}, "cursor": {cursor}}, nil, &page)
		if err != nil {
			return 0, err
		}
		if page.Items == nil || page.Page == nil {
			return 0, &Error{Kind: ErrResponse}
		}
		for _, r := range page.Items {
			if r.Source == "plex" {
				count += r.Created
			}
		}
		if !page.Page.More {
			return count, nil
		}
		if page.Page.Next == "" || page.Page.Next == cursor {
			return 0, &Error{Kind: ErrResponse}
		}
		cursor = page.Page.Next
	}
}
