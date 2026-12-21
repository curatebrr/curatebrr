// SPDX-License-Identifier: GPL-2.0-or-later

package silo

import (
	"context"
	"net/http"
)

// Profile is the identity needed to choose a household profile for requests.
type Profile struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

func (c *Client) Profiles(ctx context.Context) ([]Profile, error) {
	var response struct {
		Items []Profile `json:"items"`
	}
	if err := c.request(ctx, http.MethodGet, "/api/v2/profiles", nil, &response); err != nil {
		return nil, err
	}
	if response.Items == nil {
		return nil, &Error{Kind: ErrResponse}
	}
	for _, profile := range response.Items {
		if profile.ID == "" || profile.Name == "" {
			return nil, &Error{Kind: ErrResponse}
		}
	}
	return response.Items, nil
}
