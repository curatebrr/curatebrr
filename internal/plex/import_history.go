// SPDX-License-Identifier: GPL-2.0-or-later

package plex

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

// ImportHistoryPageLimit bounds completion lookups to 4,000 views per source page.
const ImportHistoryPageLimit = 4

// ErrImportHistoryLimit leaves completion unknown when bulk history exceeds its budget.
var ErrImportHistoryLimit = errors.New("plex import history exceeds the completion lookup budget")

type importViewRows []View

func (items *importViewRows) UnmarshalJSON(data []byte) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	token, err := decoder.Token()
	if err != nil {
		return err
	}
	if token != json.Delim('[') {
		return ErrResponse
	}
	for decoder.More() {
		if len(*items) >= 1000 {
			return ErrImportHistoryLimit
		}
		var item View
		if err = decoder.Decode(&item); err != nil {
			return err
		}
		*items = append(*items, item)
	}
	_, err = decoder.Token()
	return err
}

type importViewTransport struct{ base http.RoundTripper }

func (t importViewTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	response, err := t.base.RoundTrip(r)
	if err != nil {
		return nil, err
	}
	bounded := *response
	bounded.Body = struct {
		io.Reader
		io.Closer
	}{io.LimitReader(response.Body, 2<<20), response.Body}
	return &bounded, nil
}

// View is a media-server completion witness belonging to one account and item.
type View struct {
	RatingKey string      `json:"ratingKey"`
	AccountID json.Number `json:"accountID"`
	ViewedAt  *int64      `json:"viewedAt"`
}

// ImportViews reads bulk per-account history for a page's time range, sequentially.
func (c *Client) ImportViews(ctx context.Context, start, end time.Time) ([]View, error) {
	result := make([]View, 0, ImportHistoryPageLimit*1000)
	reader := *c
	reader.transport = importViewTransport{base: c.transport}
	for offset, pages := 0, 0; ; {
		if pages >= ImportHistoryPageLimit {
			return nil, ErrImportHistoryLimit
		}
		pages++
		var response struct {
			Container *struct {
				Size   *int           `json:"size"`
				Total  *int           `json:"totalSize"`
				Offset *int           `json:"offset"`
				Items  importViewRows `json:"Metadata"`
			} `json:"MediaContainer"`
		}
		query := url.Values{"viewedAt>": {strconv.FormatInt(start.Unix()-1, 10)}, "viewedAt<": {strconv.FormatInt(end.Add(2*time.Minute).Unix()+1, 10)}, "sort": {"viewedAt:asc"}, "X-Plex-Container-Start": {strconv.Itoa(offset)}, "X-Plex-Container-Size": {"1000"}}
		if err := reader.request(ctx, http.MethodGet, "/status/sessions/history/all", query, &response); err != nil {
			return nil, err
		}
		page := response.Container
		if page == nil || (page.Size != nil && *page.Size != len(page.Items)) || (page.Items == nil && (page.Size == nil || *page.Size != 0)) || (page.Offset != nil && *page.Offset != offset) || (offset > 0 && page.Offset == nil) {
			return nil, &Error{Kind: ErrResponse}
		}
		for _, v := range page.Items {
			if v.ViewedAt == nil || v.RatingKey == "" || v.AccountID.String() == "" {
				return nil, &Error{Kind: ErrResponse}
			}
		}
		result = append(result, page.Items...)
		next := offset + len(page.Items)
		if page.Total != nil {
			if *page.Total < next || next < *page.Total && len(page.Items) == 0 {
				return nil, &Error{Kind: ErrResponse}
			}
			if next >= *page.Total {
				return result, nil
			}
		} else if len(page.Items) < 1000 {
			return result, nil
		}
		offset = next
	}
}

// ImportItems reads items in batches; a failed batch leaves existence and identity unknown.
func (c *Client) ImportItems(ctx context.Context, keys []string) (map[string]WatchItem, error) {
	existing := map[string]WatchItem{}
	for offset := 0; offset < len(keys); offset += 500 {
		batch := keys[offset:min(len(keys), offset+500)]
		var response struct {
			Container *struct {
				Items []WatchItem `json:"Metadata"`
			} `json:"MediaContainer"`
		}
		if err := c.request(ctx, http.MethodGet, "/library/metadata/"+strings.Join(batch, ","), url.Values{"includeGuids": {"1"}}, &response); err != nil {
			return nil, err
		}
		if response.Container == nil {
			return nil, &Error{Kind: ErrResponse}
		}
		for _, item := range response.Container.Items {
			if slices.Contains(batch, item.RatingKey) {
				existing[item.RatingKey] = item
			}
		}
	}
	return existing, nil
}
