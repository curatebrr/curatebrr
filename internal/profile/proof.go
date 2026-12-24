// SPDX-License-Identifier: GPL-2.0-or-later

// Package profile verifies temporary Jellyfin, Emby and Silo device sessions.
package profile

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
)

// Profile proof errors distinguish denial from cleanup failures.
var (
	ErrInvalidProfile = errors.New("profile verification denied")
	ErrPending        = errors.New("waiting for Quick Connect approval")
	ErrCleanup        = errors.New("temporary profile logout unconfirmed")
	ErrChallenge      = errors.New("invalid Quick Connect challenge")
	ErrAddress        = errors.New("invalid server address")
	errService        = errors.New("profile service unavailable")
	guid              = regexp.MustCompile(`^[a-fA-F0-9]{32}$`)
	headerField       = regexp.MustCompile(`^[[:graph:]]+$`)
)

// Profile identifies one verified user on the expected installation.
type Profile struct {
	ID   string
	Name string
}

// Device makes a fresh login independent of the server's connection token.
// Silo selects Silo's Jellyfin-compatible API, which names users by UUID and
// reports no device or session for a Quick Connect login.
type Device struct {
	Base      *url.URL
	Transport http.RoundTripper
	Timeout   time.Duration
	ID        string
	Name      string
	Emby      bool
	Silo      bool
}

// Challenge gives the browser the display code only. The secret stays server-side.
type Challenge struct {
	Code   string
	Secret string `json:"-"`
}

// Start opens a Quick Connect challenge for this device.
func (d Device) Start(ctx context.Context) (Challenge, error) {
	var response struct {
		Code, Secret, DeviceID string
		Authenticated          bool
	}
	if err := d.Initiate(ctx, &response); err != nil {
		return Challenge{}, err
	}
	if response.Authenticated || response.DeviceID != d.ID || response.Code == "" || strings.Trim(response.Code, "0123456789") != "" || strings.TrimSpace(response.Secret) == "" {
		return Challenge{}, ErrChallenge
	}
	return Challenge{Code: response.Code, Secret: response.Secret}, nil
}

type user struct {
	ID, ServerID, Name                 string
	HasPassword, HasConfiguredPassword bool
	Policy                             struct{ IsDisabled *bool }
}

type session struct {
	ID, ServerID, UserID, DeviceID string
}

type authentication struct {
	AccessToken string
	ServerID    string
	User        user
	SessionInfo session
}

// Initiate starts a Jellyfin challenge on this device without a login.
func (d Device) Initiate(ctx context.Context, result any) error {
	return d.request(ctx, "QuickConnect/Initiate", "", map[string]string{}, result)
}

// Prove verifies one temporary login and revokes it before returning.
func (d Device) Prove(ctx context.Context, expectedServerID, connectionToken string, body map[string]string) (Profile, error) {
	if strings.TrimSpace(expectedServerID) == "" {
		return Profile{}, ErrInvalidProfile
	}
	if err := ctx.Err(); err != nil {
		return Profile{}, err
	}
	endpoint := "Users/AuthenticateWithQuickConnect"
	if d.Emby {
		endpoint = "Users/AuthenticateByName"
	}
	// Finish receiving the token even if the browser goes away so it can be revoked.
	var auth authentication
	err := d.request(context.WithoutCancel(ctx), endpoint, "", body, &auth)
	if auth.AccessToken == "" {
		if err != nil {
			return Profile{}, err
		}
		return Profile{}, ErrInvalidProfile
	}
	if auth.AccessToken == connectionToken || !headerValue(auth.AccessToken) {
		return Profile{}, ErrInvalidProfile
	}
	var result Profile
	if err == nil {
		result, err = d.verify(ctx, expectedServerID, auth)
	}
	logout := d.request(context.WithoutCancel(ctx), "Sessions/Logout", auth.AccessToken, map[string]string{}, nil)
	if logout != nil {
		// A cached, revoked login can fail both checks. Preserve the denial
		// while still reporting that the proxy did not acknowledge logout.
		return Profile{}, errors.Join(ErrCleanup, err)
	}
	if err != nil {
		return Profile{}, err
	}
	if err := ctx.Err(); err != nil {
		return Profile{}, err
	}
	return result, nil
}

func (d Device) verify(ctx context.Context, serverID string, auth authentication) (Profile, error) {
	if d.Silo {
		return d.verifySilo(ctx, serverID, auth)
	}
	id, s := auth.User.ID, auth.SessionInfo
	if !strings.EqualFold(auth.ServerID, serverID) || !strings.EqualFold(auth.User.ServerID, serverID) || !guid.MatchString(id) ||
		s.ID == "" || s.DeviceID != d.ID || s.UserID != id || !strings.EqualFold(s.ServerID, serverID) {
		return Profile{}, ErrInvalidProfile
	}
	path := "Users/Me"
	if d.Emby {
		path = "Users/" + id
	}
	var current user
	if err := d.request(ctx, path, auth.AccessToken, nil, &current); err != nil {
		return Profile{}, err
	}
	if current.ID != id || !strings.EqualFold(current.ServerID, serverID) || strings.TrimSpace(current.Name) == "" ||
		current.Policy.IsDisabled == nil || *current.Policy.IsDisabled ||
		(d.Emby && (!current.HasPassword || !current.HasConfiguredPassword)) {
		return Profile{}, ErrInvalidProfile
	}
	var sessions []session
	if err := d.request(ctx, "Sessions", auth.AccessToken, nil, &sessions); err != nil {
		return Profile{}, err
	}
	if len(sessions) != 1 || sessions[0] != s {
		return Profile{}, ErrInvalidProfile
	}
	return Profile{ID: strings.ToLower(id), Name: current.Name}, nil
}

// Silo derives one user UUID per account and profile. Its Quick Connect login
// has no session ID or device, and /Sessions lists only started playback.
func (d Device) verifySilo(ctx context.Context, serverID string, auth authentication) (Profile, error) {
	id := auth.User.ID
	if _, err := uuid.Parse(id); err != nil || !strings.EqualFold(auth.ServerID, serverID) || !strings.EqualFold(auth.User.ServerID, serverID) ||
		!strings.EqualFold(auth.SessionInfo.UserID, id) {
		return Profile{}, ErrInvalidProfile
	}
	var current user
	if err := d.request(ctx, "Users/Me", auth.AccessToken, nil, &current); err != nil {
		return Profile{}, err
	}
	if !strings.EqualFold(current.ID, id) || !strings.EqualFold(current.ServerID, serverID) || strings.TrimSpace(current.Name) == "" ||
		current.Name != auth.User.Name || current.Policy.IsDisabled == nil || *current.Policy.IsDisabled {
		return Profile{}, ErrInvalidProfile
	}
	return Profile{ID: strings.ToLower(id), Name: current.Name}, nil
}

func headerValue(value string) bool {
	return headerField.MatchString(value) && !strings.ContainsAny(value, `"\,`)
}

func (d Device) request(ctx context.Context, endpoint, token string, body map[string]string, target any) error {
	if !headerValue(d.ID) {
		return ErrInvalidProfile
	}
	ctx, cancel := context.WithTimeout(ctx, d.Timeout)
	defer cancel()
	address := d.Base.JoinPath(endpoint)
	if endpoint == "Sessions" {
		address.RawQuery = url.Values{"DeviceId": {d.ID}}.Encode()
	}
	var payload io.Reader
	method := http.MethodGet
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return errService
		}
		payload = bytes.NewReader(raw)
		method = http.MethodPost
	}
	req, err := http.NewRequestWithContext(ctx, method, address.String(), payload)
	if err != nil {
		return errService
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	header := `MediaBrowser Client="curatebrr", Device="` + cmp.Or(d.Name, "curatebrr") + `", DeviceId="` + d.ID + `", Version="1"`
	if d.Emby {
		req.Header.Set("X-Emby-Authorization", header)
		if token != "" {
			req.Header.Set("X-Emby-Token", token)
		}
	} else {
		if token != "" {
			header += `, Token="` + token + `"`
		}
		req.Header.Set("Authorization", header)
	}
	res, err := d.Transport.RoundTrip(req)
	if err != nil {
		return errors.Join(ctx.Err(), errService)
	}
	defer res.Body.Close()
	switch {
	case res.StatusCode == http.StatusNotFound && endpoint == "Users/AuthenticateWithQuickConnect":
		return ErrPending
	case endpoint == "Sessions/Logout" && (res.StatusCode == http.StatusUnauthorized || res.StatusCode == http.StatusForbidden):
		return ErrCleanup
	case res.StatusCode == http.StatusUnauthorized || res.StatusCode == http.StatusForbidden:
		return ErrInvalidProfile
	case res.StatusCode == http.StatusNoContent && target == nil:
		return nil
	case res.StatusCode != http.StatusOK:
		return errService
	case target == nil:
		return ErrCleanup
	}
	dec := json.NewDecoder(res.Body)
	if err := dec.Decode(target); err != nil {
		if auth, ok := target.(*authentication); ok && auth.AccessToken == "" {
			auth.AccessToken = tokenForLogout(dec.Buffered())
		}
		return errService
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return errService
	}
	return nil
}

// A truncated response can still contain the complete top-level device token.
func tokenForLogout(partial io.Reader) string {
	dec := json.NewDecoder(partial)
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return ""
	}
	for dec.More() {
		field, err := dec.Token()
		if err != nil {
			break
		}
		if field == "AccessToken" {
			var value string
			if dec.Decode(&value) == nil {
				return value
			}
			break
		}
		var skip json.RawMessage
		if dec.Decode(&skip) != nil {
			break
		}
	}
	return ""
}

// RevokeQuickConnect only cleans up the original device. The saved connection
// may be gone, so verify the original address without any connection credentials.
func (d Device) RevokeQuickConnect(ctx context.Context, serverID, secret string) error {
	var public struct{ ID string }
	if err := d.request(ctx, "System/Info/Public", "", nil, &public); err != nil || !strings.EqualFold(public.ID, serverID) {
		return ErrCleanup
	}
	var auth authentication
	err := d.request(ctx, "Users/AuthenticateWithQuickConnect", "", map[string]string{"Secret": secret}, &auth)
	// A complete, matching device can still be revoked if trailing data
	// invalidated the response. This path never returns sign-in proof.
	if !d.Silo && auth.SessionInfo.DeviceID != d.ID || !strings.EqualFold(auth.ServerID, serverID) || !headerValue(auth.AccessToken) {
		return errors.Join(ErrCleanup, err)
	}
	if err := d.request(context.WithoutCancel(ctx), "Sessions/Logout", auth.AccessToken, map[string]string{}, nil); err != nil {
		return ErrCleanup
	}
	return nil
}

// ServerID reads the installation ID a server publishes without credentials.
func (d Device) ServerID(ctx context.Context) (string, error) {
	var public struct{ ID string }
	if err := d.request(ctx, "System/Info/Public", "", nil, &public); err != nil {
		return "", err
	}
	if strings.TrimSpace(public.ID) == "" {
		return "", errService
	}
	return strings.ToLower(public.ID), nil
}
