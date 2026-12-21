// SPDX-License-Identifier: GPL-2.0-or-later

package silo

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/curatebrr/curatebrr/internal/profile"
)

// ErrNoPublicAddress means Silo advertises no public address for people to
// approve on. The connection's own address may be private, so it is never
// offered to a browser in its place.
var ErrNoPublicAddress = errors.New("silo advertises no public address")

// compatUserSpace is the UUIDv5 namespace from which Silo derives a profile's
// Jellyfin-compatible user ID, of "<account id>:<profile id>"
// (internal/jellycompat/idcodec.go PseudoUserID at aa8b53eb).
var compatUserSpace = uuid.MustParse("3dfcc388-bf95-5572-bc16-7f1a375992dd")

// SignIn is a Silo installation that can approve Quick Connect sign-ins. Silo
// serves Quick Connect only on its Jellyfin-compatible API, so sign-in uses that
// API and nothing else does. ServerID is the native installation identity;
// CompatServerID is the same for every Silo unless an admin changes it. Web is
// where a person approves: the public address Silo advertises.
type SignIn struct {
	ServerID       string
	CompatServerID string
	Compat         *url.URL
	Web            *url.URL
	transport      http.RoundTripper
	timeout        time.Duration
}

// SignIn finds where this installation's Jellyfin-compatible API is, as Silo
// itself advertises it, and confirms that it offers Quick Connect.
func (c *Client) SignIn(ctx context.Context) (SignIn, error) {
	serverID, err := c.Identity(ctx)
	if err != nil {
		return SignIn{}, err
	}
	var capability struct {
		QuickConnect bool `json:"jellyfin_quick_connect"`
	}
	if err := c.request(ctx, http.MethodGet, "/api/v2/auth/device/capability", nil, &capability); err != nil {
		return SignIn{}, err
	}
	var info struct {
		Jellyfin struct {
			Enabled   bool   `json:"enabled"`
			PublicURL string `json:"public_url"`
		} `json:"jellyfin"`
	}
	if err := c.request(ctx, http.MethodGet, "/api/v2/compat/connect-info", nil, &info); err != nil {
		return SignIn{}, err
	}
	compat, ok := absolute(info.Jellyfin.PublicURL)
	if !capability.QuickConnect || !info.Jellyfin.Enabled || !ok {
		return SignIn{}, &Error{Kind: ErrResponse}
	}
	web, err := c.web(ctx)
	if err != nil {
		return SignIn{}, err
	}
	target := SignIn{ServerID: strings.ToLower(serverID), Compat: compat, Web: web, transport: c.transport, timeout: c.timeout}
	target.CompatServerID, err = target.device("curatebrr").ServerID(ctx)
	if err != nil {
		return SignIn{}, &Error{Kind: ErrResponse}
	}
	return target, nil
}

func (c *Client) web(ctx context.Context) (*url.URL, error) {
	var connections struct {
		State     string `json:"state"`
		Endpoints []struct {
			Kind string `json:"kind"`
			URL  string `json:"url"`
		} `json:"endpoints"`
	}
	if err := c.request(ctx, http.MethodGet, "/api/v2/system/connections", nil, &connections); err != nil {
		return nil, err
	}
	for _, endpoint := range connections.Endpoints {
		if connections.State == "available" && endpoint.Kind == "public" {
			if web, ok := absolute(endpoint.URL); ok {
				return web, nil
			}
		}
	}
	return nil, ErrNoPublicAddress
}

func absolute(address string) (*url.URL, bool) {
	parsed, err := url.Parse(strings.TrimRight(address, "/"))
	ok := err == nil && parsed.Host != "" && (parsed.Scheme == "http" || parsed.Scheme == "https") &&
		parsed.User == nil && parsed.RawQuery == "" && parsed.Fragment == ""
	return parsed, ok
}

func (t SignIn) device(id string) profile.Device {
	return profile.Device{Base: t.Compat, Transport: t.transport, Timeout: t.timeout, ID: id, Silo: true}
}

// StartQuickConnect opens a challenge a person approves on Silo's /activate page.
func (t SignIn) StartQuickConnect(ctx context.Context, deviceID string) (profile.Challenge, error) {
	return t.device(deviceID).Start(ctx)
}

// ProveQuickConnect exchanges an approved challenge, reads the approving profile
// and signs that login out before returning.
func (t SignIn) ProveQuickConnect(ctx context.Context, deviceID, secret, expectedServerID string) (profile.Profile, error) {
	if strings.TrimSpace(secret) == "" {
		return profile.Profile{}, profile.ErrInvalidProfile
	}
	return t.device(deviceID).Prove(ctx, expectedServerID, "", map[string]string{"Secret": secret})
}

// OwnerProfile is one profile of the account this connection's key belongs to,
// as the owner PIN rule sees it. Protected means the account's only profile or
// one with a PIN. Updated is Silo's updated_at, which advances with every change
// to the profile, its PIN included.
type OwnerProfile struct {
	Protected bool
	Updated   string
}

// OwnerProfiles lists the profiles of the account this connection's key belongs
// to, keyed by the lowercase user ID Silo derives for each on its
// Jellyfin-compatible API. Silo shows PINs only for that account, so a profile
// anywhere else is never listed.
func (c *Client) OwnerProfiles(ctx context.Context) (map[string]OwnerProfile, error) {
	var account struct {
		ID string `json:"id"`
	}
	if err := c.request(ctx, http.MethodGet, "/api/v2/account/me", nil, &account); err != nil {
		return nil, err
	}
	var profiles struct {
		Items []struct {
			ID        string `json:"id"`
			HasPIN    bool   `json:"has_pin"`
			UpdatedAt string `json:"updated_at"`
		} `json:"items"`
	}
	if err := c.request(ctx, http.MethodGet, "/api/v2/profiles", nil, &profiles); err != nil {
		return nil, err
	}
	owned := make(map[string]OwnerProfile, len(profiles.Items))
	if account.ID == "" {
		return owned, nil
	}
	for _, p := range profiles.Items {
		if p.ID != "" && p.UpdatedAt != "" {
			id := uuid.NewSHA1(compatUserSpace, []byte(account.ID+":"+p.ID)).String()
			owned[id] = OwnerProfile{p.HasPIN || len(profiles.Items) == 1, p.UpdatedAt}
		}
	}
	return owned, nil
}
