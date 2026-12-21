// SPDX-License-Identifier: GPL-2.0-or-later

package silo

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
)

// sessionPageLimit bounds one live read; a household never has 1,000 streams.
const sessionPageLimit = 5

// Session is one live playback observation from Silo's admin sessions list.
// Fields older Silo builds omit decode as empty or nil.
type Session struct {
	SessionID           string   `json:"session_id"`
	UserID              string   `json:"user_id"`
	Username            string   `json:"username"`
	ProfileID           string   `json:"profile_id"`
	ProfileName         string   `json:"profile_name"`
	MediaItemID         string   `json:"media_item_id"`
	MediaTitle          string   `json:"media_title"`
	MediaType           string   `json:"media_type"`
	SeriesTitle         string   `json:"series_title"`
	SeasonNumber        *int64   `json:"season_number"`
	EpisodeNumber       *int64   `json:"episode_number"`
	PlayMethod          string   `json:"play_method"`
	EffectivePlayMethod string   `json:"effective_play_method"`
	FileDuration        *float64 `json:"file_duration"`
	StartedAt           string   `json:"started_at"`
	UpdatedAt           string   `json:"updated_at"`
	PositionSeconds     *float64 `json:"position_seconds"`
	IsPaused            *bool    `json:"is_paused"`
	ClientIP            string   `json:"client_ip"`
	StreamLocation      string   `json:"stream_location"`
	ClientName          string   `json:"client_name"`
	DevicePlatform      string   `json:"device_platform"`
}

// Sessions reads every live stream, following Silo's cursor for a bounded number of pages.
func (c *Client) Sessions(ctx context.Context) ([]Session, error) {
	sessions := []Session{}
	cursor := ""
	for range sessionPageLimit {
		query := url.Values{"limit": {strconv.Itoa(HistoryPageSize)}}
		if cursor != "" {
			query.Set("cursor", cursor)
		}
		var page struct {
			Items []Session `json:"items"`
			Page  *struct {
				NextCursor string `json:"next_cursor"`
				HasMore    bool   `json:"has_more"`
			} `json:"page"`
		}
		if err := c.requestOnce(ctx, http.MethodGet, "/api/v2/admin/sessions", query, nil, &page); err != nil {
			return nil, err
		}
		if page.Items == nil {
			return nil, &Error{Kind: ErrResponse}
		}
		sessions = append(sessions, page.Items...)
		if page.Page == nil || !page.Page.HasMore {
			return sessions, nil
		}
		if page.Page.NextCursor == "" || page.Page.NextCursor == cursor {
			return nil, &Error{Kind: ErrResponse}
		}
		cursor = page.Page.NextCursor
	}
	return nil, &Error{Kind: ErrResponse}
}
