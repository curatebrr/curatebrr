// SPDX-License-Identifier: GPL-2.0-or-later

package plex

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
)

// WatchItem contains only reported playback and title metadata; nil means unknown.
type WatchItem struct {
	RatingKey string `json:"ratingKey"`
	GUID      string `json:"guid"`
	GUIDs     []struct {
		ID string `json:"id"`
	} `json:"Guid"`
	LibrarySectionID     json.RawMessage `json:"librarySectionID"`
	LibrarySectionTitle  string          `json:"librarySectionTitle"`
	Type                 string          `json:"type"`
	Title                string          `json:"title"`
	GrandparentTitle     string          `json:"grandparentTitle"`
	GrandparentRatingKey string          `json:"grandparentRatingKey"`
	ParentIndex          *int64          `json:"parentIndex"`
	Index                *int64          `json:"index"`
	Duration             *float64        `json:"duration"`
	ViewOffset           *float64        `json:"viewOffset"`
	SessionKey           string          `json:"sessionKey"`
	User                 struct {
		ID    json.Number `json:"id"`
		Title string      `json:"title"`
	} `json:"User"`
	Session struct {
		ID       string `json:"id"`
		Location string `json:"location"`
	} `json:"Session"`
	Player struct {
		State             string `json:"state"`
		Title             string `json:"title"`
		Product           string `json:"product"`
		Platform          string `json:"platform"`
		Address           string `json:"address"`
		MachineIdentifier string `json:"machineIdentifier"`
		Local             *bool  `json:"local"`
	} `json:"Player"`
	TranscodeSession *struct {
		VideoDecision string `json:"videoDecision"`
		AudioDecision string `json:"audioDecision"`
	} `json:"TranscodeSession"`
}

// LibraryID accepts numeric and quoted section IDs. An empty or invalid
// optional ID must not discard the session or its metadata batch.
func (item WatchItem) LibraryID() string {
	var id json.Number
	if json.Unmarshal(item.LibrarySectionID, &id) != nil {
		return ""
	}
	return id.String()
}

// Identity reads Plex's installation identity, independent of the saved connection.
func (c *Client) Identity(ctx context.Context) (string, error) {
	var response struct {
		Container *struct {
			ID string `json:"machineIdentifier"`
		} `json:"MediaContainer"`
	}
	if err := c.request(ctx, http.MethodGet, "/identity", nil, &response); err != nil {
		return "", err
	}
	if response.Container == nil || response.Container.ID == "" {
		return "", &Error{Kind: ErrResponse}
	}
	return response.Container.ID, nil
}

// SessionPoll keeps malformed rows separate from observed absences.
type SessionPoll struct {
	Items       []WatchItem
	SkippedKeys map[string]bool
	Skipped     int
}

// Sessions reads all streams visible to the connection owner's token.
func (c *Client) Sessions(ctx context.Context) (SessionPoll, error) {
	var response struct {
		Container *struct {
			Size  *int              `json:"size"`
			Items []json.RawMessage `json:"Metadata"`
		} `json:"MediaContainer"`
	}
	failed := SessionPoll{}
	if err := c.request(ctx, http.MethodGet, "/status/sessions", nil, &response); err != nil {
		return failed, err
	}
	page := response.Container
	if page == nil || (page.Size != nil && *page.Size != len(page.Items)) || (page.Items == nil && (page.Size == nil || *page.Size != 0)) {
		return failed, &Error{Kind: ErrResponse}
	}
	poll := SessionPoll{SkippedKeys: make(map[string]bool)}
	seen := make(map[string]bool)
	for _, raw := range page.Items {
		var item WatchItem
		err := json.Unmarshal(raw, &item)
		if err != nil || item.SessionKey == "" || item.RatingKey == "" || item.User.ID.String() == "" || seen[item.SessionKey] {
			poll.Skipped++
			if item.SessionKey != "" {
				poll.SkippedKeys[item.SessionKey] = true
			}
			c.log.Warn().Str("sessionKey", item.SessionKey).Msg("Skipping malformed Plex stream")
			continue
		}
		seen[item.SessionKey] = true
		poll.Items = append(poll.Items, item)
	}
	kept := poll.Items[:0]
	for _, item := range poll.Items {
		if !poll.SkippedKeys[item.SessionKey] {
			kept = append(kept, item)
		}
	}
	poll.Items = kept
	return poll, nil
}

// WatchMetadata reads exactly one item, including provider GUIDs, without a scan.
func (c *Client) WatchMetadata(ctx context.Context, key string) (WatchItem, error) {
	var response struct {
		Container *struct {
			Items []WatchItem `json:"Metadata"`
		} `json:"MediaContainer"`
	}
	if err := c.request(ctx, http.MethodGet, "/library/metadata/"+url.PathEscape(key), url.Values{"includeGuids": {"1"}}, &response); err != nil {
		return WatchItem{}, err
	}
	if response.Container == nil || len(response.Container.Items) != 1 {
		return WatchItem{}, &Error{Kind: ErrNotFound}
	}
	return response.Container.Items[0], nil
}
