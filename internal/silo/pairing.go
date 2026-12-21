// SPDX-License-Identifier: GPL-2.0-or-later

package silo

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/rs/zerolog"

	"github.com/curatebrr/curatebrr/internal/redact"
	"github.com/curatebrr/curatebrr/internal/store"
)

// Device pairing ends in one of these besides approval.
var (
	ErrPairingPending = errors.New("silo pairing pending")
	ErrPairingEnded   = errors.New("silo pairing denied, canceled or expired")
)

// Pairing is a device pairing request a person approves in Silo with UserCode. DeviceCode
// is the secret curatebrr polls with and is never shown.
type Pairing struct {
	DeviceCode      string
	UserCode        string
	VerificationURL string
	ExpiresAt       time.Time
	Interval        int64
}

// PairedAccount is the Silo account that approved a pairing and its household profiles.
type PairedAccount struct {
	ServerID string
	ID       string
	Username string
	Profiles []Profile
}

// NewPairing talks to a Silo server's device pairing, which needs no credential.
func NewPairing(url string, timeout time.Duration, transport http.RoundTripper) (*Client, error) {
	return New(store.Connection{URL: url}, "", timeout, zerolog.Nop(), transport)
}

// StartPairing opens a pairing request named for curatebrr.
func (c *Client) StartPairing(ctx context.Context) (Pairing, error) {
	body, err := json.Marshal(map[string]string{"device_name": "curatebrr", "device_platform": "Web"})
	if err != nil {
		return Pairing{}, err
	}
	var response struct {
		DeviceCode      string    `json:"device_code"`
		UserCode        string    `json:"user_code"`
		VerificationURL string    `json:"verification_uri_complete"`
		ExpiresAt       time.Time `json:"expires_at"`
		Interval        int64     `json:"interval"`
	}
	if err := c.request(ctx, http.MethodPost, "/api/v2/auth/device/start", body, &response); err != nil {
		return Pairing{}, err
	}
	if response.DeviceCode == "" || response.UserCode == "" || response.ExpiresAt.IsZero() {
		return Pairing{}, &Error{Kind: ErrResponse}
	}
	return Pairing(response), nil
}

// Poll is one answer to a pairing poll. While pending, ExpiresAt and PollAfter carry what
// Silo said, each zero when it did not say. Once approved, Account is the approving account
// and Revoke ends the login session the approval issued; the token never leaves Revoke.
type Poll struct {
	Account   PairedAccount
	ExpiresAt time.Time
	PollAfter time.Duration
	Revoke    func(context.Context) error
}

// PollPairing checks a pairing once. Once approved it reads the account's profiles and the
// server's identity with the issued token. Revoke is set whenever Silo issued a token, even
// when reading with it failed.
func (c *Client) PollPairing(ctx context.Context, deviceCode string) (Poll, error) {
	body, err := json.Marshal(map[string]string{"device_code": deviceCode})
	if err != nil {
		return Poll{}, err
	}
	var response struct {
		Status    string     `json:"status"`
		ExpiresAt *time.Time `json:"expires_at"`
		PollAfter int64      `json:"poll_after"`
		Tokens    *struct {
			AccessToken string `json:"access_token"`
			User        struct {
				ID       string `json:"id"`
				Username string `json:"username"`
			} `json:"user"`
		} `json:"tokens"`
	}
	if err := c.request(ctx, http.MethodPost, "/api/v2/auth/device/poll", body, &response); err != nil {
		return Poll{}, withoutCode(err, deviceCode)
	}
	var poll Poll
	if response.ExpiresAt != nil {
		poll.ExpiresAt = *response.ExpiresAt
	}
	if response.PollAfter > 0 {
		poll.PollAfter = time.Duration(response.PollAfter) * time.Second
	}
	switch {
	case response.Status == "pending":
		return poll, &Error{Kind: ErrPairingPending}
	case response.Status != "approved":
		return poll, &Error{Kind: ErrPairingEnded}
	case response.Tokens == nil || response.Tokens.AccessToken == "":
		return poll, &Error{Kind: ErrResponse}
	}
	paired := &Client{connection: store.Connection{URL: c.connection.URL}, credential: response.Tokens.AccessToken, transport: c.transport, timeout: c.timeout, log: c.log}
	poll.Revoke = func(ctx context.Context) error {
		return paired.request(ctx, http.MethodPost, "/api/v2/auth/logout", nil, nil)
	}
	if response.Tokens.User.ID == "" {
		return poll, &Error{Kind: ErrResponse}
	}
	poll.Account = PairedAccount{ID: response.Tokens.User.ID, Username: response.Tokens.User.Username}
	poll.Account.Profiles, err = paired.Profiles(ctx)
	if err == nil {
		poll.Account.ServerID, err = paired.Identity(ctx)
	}
	return poll, err
}

// CancelPairing withdraws a pairing request so its code can no longer be approved.
func (c *Client) CancelPairing(ctx context.Context, deviceCode string) error {
	body, err := json.Marshal(map[string]string{"device_code": deviceCode})
	if err != nil {
		return err
	}
	return withoutCode(c.request(ctx, http.MethodPost, "/api/v2/auth/device/cancel", body, nil), deviceCode)
}

// withoutCode keeps a pairing's device code out of an error whose detail Silo may have
// echoed it in.
func withoutCode(err error, deviceCode string) error {
	var problem *Error
	if !errors.As(err, &problem) {
		return err
	}
	clean := *problem
	clean.operation = redact.ErrorText("", deviceCode, clean.operation)
	clean.detail = redact.ErrorText("", deviceCode, clean.detail)
	return &clean
}
