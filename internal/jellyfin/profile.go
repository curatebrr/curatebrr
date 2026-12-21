// SPDX-License-Identifier: GPL-2.0-or-later

package jellyfin

import (
	"context"
	"errors"
	"strings"

	"github.com/curatebrr/curatebrr/internal/profile"
)

// Profile proof errors distinguish denial from cleanup failures.
var (
	ErrPending        = profile.ErrPending
	ErrInvalidProfile = profile.ErrInvalidProfile
	ErrCleanup        = profile.ErrCleanup
)

// Profile is an identity verified by Quick Connect and a live device session.
type Profile = profile.Profile

// QuickConnect gives the browser the display code only. The secret stays server-side.
type QuickConnect = profile.Challenge

func (c *Client) device(id string) profile.Device {
	return profile.Device{Base: c.base, Transport: c.transport, Timeout: c.timeout, ID: id}
}

// StartQuickConnect creates a challenge for a new disposable device.
func (c *Client) StartQuickConnect(ctx context.Context, deviceID string) (QuickConnect, error) {
	q, err := c.device(deviceID).Start(ctx)
	if errors.Is(err, profile.ErrChallenge) {
		return QuickConnect{}, ErrResponse
	}
	return q, err
}

// ProveQuickConnect exchanges the challenge in the POST body. Jellyfin can return
// cached authentication data after logout, so the exchange alone is insufficient.
func (c *Client) ProveQuickConnect(ctx context.Context, deviceID, secret, expectedServerID string) (Profile, error) {
	if strings.TrimSpace(secret) == "" {
		return Profile{}, ErrInvalidProfile
	}
	return c.device(deviceID).Prove(ctx, expectedServerID, c.token, map[string]string{"Secret": secret})
}
