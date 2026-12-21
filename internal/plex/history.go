// SPDX-License-Identifier: GPL-2.0-or-later

package plex

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

// Viewed reads the admin-visible, per-account history documented by developer.plex.tv/pms.
// The returned flag belongs to this viewer, never to the token owner's item metadata.
func (c *Client) Viewed(ctx context.Context, key, account string, start, end time.Time) (bool, error) {
	const pageSize = 200
	grace := end.Add(2 * time.Minute)
	for offset := 0; ; {
		var response struct {
			Container *struct {
				Size   *int `json:"size"`
				Total  *int `json:"totalSize"`
				Offset *int `json:"offset"`
				Items  []struct {
					RatingKey string      `json:"ratingKey"`
					AccountID json.Number `json:"accountID"`
					ViewedAt  *int64      `json:"viewedAt"`
				} `json:"Metadata"`
			} `json:"MediaContainer"`
		}
		query := url.Values{"metadataItemID": {key}, "accountID": {account}, "viewedAt>": {strconv.FormatInt(start.Unix()-1, 10)}, "viewedAt<": {strconv.FormatInt(grace.Unix()+1, 10)}, "sort": {"viewedAt:desc"}, "X-Plex-Container-Start": {strconv.Itoa(offset)}, "X-Plex-Container-Size": {strconv.Itoa(pageSize)}}
		if err := c.request(ctx, http.MethodGet, "/status/sessions/history/all", query, &response); err != nil {
			return false, err
		}
		page := response.Container
		if page == nil || (page.Size != nil && *page.Size != len(page.Items)) || (page.Items == nil && (page.Size == nil || *page.Size != 0)) || (page.Offset != nil && *page.Offset != offset) || (offset > 0 && page.Offset == nil) {
			return false, &Error{Kind: ErrResponse}
		}
		for _, item := range page.Items {
			if item.ViewedAt == nil || item.AccountID.String() == "" || item.RatingKey == "" {
				return false, &Error{Kind: ErrResponse}
			}
			at := time.Unix(*item.ViewedAt, 0)
			if item.RatingKey == key && item.AccountID.String() == account && !at.Before(start) && !at.After(grace) {
				return true, nil
			}
		}
		next := offset + len(page.Items)
		if page.Total != nil {
			if *page.Total < next || (next < *page.Total && len(page.Items) == 0) {
				return false, &Error{Kind: ErrResponse}
			}
			if next >= *page.Total {
				return false, nil
			}
		} else if len(page.Items) < pageSize {
			return false, nil
		}
		offset = next
	}
}
