// SPDX-License-Identifier: GPL-2.0-or-later

package silo

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"
)

// HistoryPageSize follows both build-1353 and current Silo's maximum of 200.
const HistoryPageSize = 200

// HistoryEntry accepts both build-1353 and current native history contracts.
type HistoryEntry struct {
	SessionID            string   `json:"session_id"`
	UserID               string   `json:"user_id"`
	Username             string   `json:"username"`
	ProfileID            string   `json:"profile_id"`
	ProfileName          string   `json:"profile_name"`
	LibraryID            string   `json:"library_id"`
	LibraryName          string   `json:"library_name"`
	MediaItemID          string   `json:"media_item_id"`
	MediaTitle           string   `json:"media_title"`
	MediaType            string   `json:"media_type"`
	PlayMethod           string   `json:"play_method"`
	StartedAt            string   `json:"started_at"`
	EndedAt              string   `json:"ended_at"`
	Measured             *bool    `json:"measured"`
	WatchedSeconds       *float64 `json:"watched_seconds"`
	PlayedSeconds        *float64 `json:"played_seconds"`
	PausedSeconds        *float64 `json:"paused_seconds"`
	DurationSeconds      *float64 `json:"duration_seconds"`
	StartPositionSeconds *float64 `json:"start_position_seconds"`
	EndPositionSeconds   *float64 `json:"end_position_seconds"`
	Completed            *bool    `json:"completed"`
	SeriesTitle          string   `json:"series_title"`
	SeasonNumber         *int64   `json:"season_number"`
	EpisodeNumber        *int64   `json:"episode_number"`
	ClientIP             *string  `json:"client_ip"`
	DevicePlatform       *string  `json:"device_platform"`
	ClientName           *string  `json:"client_name"`
	StreamLocation       *string  `json:"stream_location"`
}

// HistoryPage carries Silo's opaque continuation cursor.
type HistoryPage struct {
	Items []HistoryEntry `json:"items"`
	Page  *struct {
		NextCursor string `json:"next_cursor"`
		HasMore    bool   `json:"has_more"`
	} `json:"page"`
}

// Identity reads the installation identity, independently of curatebrr connections.
func (c *Client) Identity(ctx context.Context) (string, error) {
	var identity struct {
		ServerID string `json:"server_id"`
	}
	if err := c.request(ctx, http.MethodGet, "/api/v2/system/identity", nil, &identity); err != nil {
		return "", err
	}
	if identity.ServerID == "" {
		return "", &Error{Kind: ErrResponse}
	}
	return identity.ServerID, nil
}

// HistoryAvailable accepts build-1353's missing capabilities endpoint. The
// subsequent history read must succeed before any plays can be committed.
func (c *Client) HistoryAvailable(ctx context.Context) (bool, error) {
	var capabilities struct {
		Available *bool `json:"available"`
	}
	err := c.request(ctx, http.MethodGet, "/api/v2/admin/playback-history/capabilities", nil, &capabilities)
	if failure, ok := errors.AsType[*Error](err); ok && failure.StatusCode == http.StatusNotFound {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	if capabilities.Available == nil {
		return false, &Error{Kind: ErrResponse}
	}
	return *capabilities.Available, nil
}

// PlaybackHistory reads one bounded page through the client's pacing and retry policy.
func (c *Client) PlaybackHistory(ctx context.Context, cursor, endedAfter string) (HistoryPage, error) {
	query := url.Values{"limit": {strconv.Itoa(HistoryPageSize)}}
	if cursor != "" {
		query.Set("cursor", cursor)
	}
	if endedAfter != "" {
		query.Set("ended_after", endedAfter)
	}
	var page HistoryPage
	if err := c.requestQuery(ctx, http.MethodGet, "/api/v2/admin/playback-history", query, nil, &page); err != nil {
		return page, err
	}
	if page.Items == nil || page.Page == nil || (page.Page.HasMore && (page.Page.NextCursor == "" || page.Page.NextCursor == cursor)) {
		return page, &Error{Kind: ErrResponse}
	}
	return page, nil
}
