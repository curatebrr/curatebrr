// SPDX-License-Identifier: GPL-2.0-or-later

package emby

import (
	"context"
	"strings"

	"github.com/curatebrr/curatebrr/internal/profile"
)

// Profile proof errors distinguish denial from cleanup failures.
var (
	ErrInvalidProfile = profile.ErrInvalidProfile
	ErrCleanup        = profile.ErrCleanup
)

// Profile is an identity verified by password and a live device session.
type Profile = profile.Profile

// ProvePassword authenticates a password-protected profile on this installation.
func (c *Client) ProvePassword(ctx context.Context, deviceID, username, password, expectedServerID string) (Profile, error) {
	if strings.TrimSpace(username) == "" || password == "" {
		return Profile{}, ErrInvalidProfile
	}
	device := profile.Device{Base: c.base, Transport: c.transport, Timeout: c.timeout, ID: deviceID, Emby: true}
	return device.Prove(ctx, expectedServerID, c.token, map[string]string{"Username": username, "Pw": password})
}
