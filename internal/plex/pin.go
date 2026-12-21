// SPDX-License-Identifier: GPL-2.0-or-later

package plex

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

// A PIN not yet authorized is pending; one plex.tv no longer knows has expired.
var (
	ErrPINPending = errors.New("plex authorization pending")
	ErrPINExpired = errors.New("plex PIN expired")
)

// PIN is the grant issued by plex.tv. Plex owns its lifetime and claim state.
// It contains no owner token and can be returned to the connecting browser.
type PIN struct {
	ID       int64  `json:"id"`
	Code     string `json:"code"`
	ClientID string `json:"clientId"`
}

// AuthURL is where the person signs in to Plex and authorizes the PIN.
func (p PIN) AuthURL() string {
	query := url.Values{"clientID": {p.ClientID}, "code": {p.Code}, "context[device][product]": {"curatebrr"}}
	return "https://app.plex.tv/auth#?" + query.Encode()
}

// OAuth runs plex.tv's PIN sign-in.
type OAuth struct {
	transport http.RoundTripper
	timeout   time.Duration
}

// NewOAuth sends each plex.tv request through transport within timeout.
func NewOAuth(timeout time.Duration, transport http.RoundTripper) (*OAuth, error) {
	if timeout <= 0 {
		return nil, errors.New("plex request timeout must be positive")
	}
	if transport == nil {
		transport = http.DefaultTransport
	}
	return &OAuth{transport: transport, timeout: timeout}, nil
}

// StartPIN asks plex.tv for a PIN as a new device and reports when plex.tv says it
// expires, or the zero time when it does not say.
func (o *OAuth) StartPIN(ctx context.Context) (PIN, time.Time, error) {
	return o.StartDevicePIN(ctx, rand.Text())
}

// StartDevicePIN is StartPIN as the device clientID, so every PIN it starts authorizes the
// same device on the account.
func (o *OAuth) StartDevicePIN(ctx context.Context, clientID string) (PIN, time.Time, error) {
	var response struct {
		PIN
		ExpiresIn int64 `json:"expiresIn"`
	}
	err := exchange(ctx, o.transport, o.timeout, http.MethodPost, "https://plex.tv/api/v2/pins?strong=true", "", clientID, &response)
	if err != nil {
		return PIN{}, time.Time{}, err
	}
	pin := response.PIN
	if pin.ID <= 0 || pin.Code == "" {
		return PIN{}, time.Time{}, &Error{Kind: ErrResponse}
	}
	pin.ClientID = clientID
	if response.ExpiresIn <= 0 {
		return pin, time.Time{}, nil
	}
	return pin, time.Now().Add(time.Duration(response.ExpiresIn) * time.Second), nil
}

// Token checks once. The caller decides when to check again; no timer, retry
// budget or curatebrr expiry is added to Plex's PIN flow.
func (o *OAuth) Token(ctx context.Context, pin PIN) (string, error) {
	address := "https://plex.tv/api/v2/pins/" + strconv.FormatInt(pin.ID, 10) + "?" + url.Values{"code": {pin.Code}}.Encode()
	var response struct {
		Token string `json:"authToken"`
	}
	err := exchange(ctx, o.transport, o.timeout, http.MethodGet, address, "", pin.ClientID, &response)
	if errors.Is(err, ErrNotFound) {
		return "", &Error{Kind: ErrPINExpired, StatusCode: http.StatusNotFound}
	}
	if err != nil {
		return "", err
	}
	if response.Token == "" {
		return "", &Error{Kind: ErrPINPending}
	}
	return response.Token, nil
}

// Account is a plex.tv account and the Plex servers it can use. On a server it owns, the
// server records its plays as local account 1; elsewhere, under its plex.tv id.
type Account struct {
	ID      string
	Name    string
	Servers []Server
}

// Server is one Plex Media Server an account can use.
type Server struct {
	ID    string
	Name  string
	Owned bool
}

// Identify claims the PIN's token and reads the account and its servers with it. Revoke
// signs that token out at plex.tv and is set whenever a token was claimed, even when reading
// with it failed; the token never leaves Identify or Revoke.
func (o *OAuth) Identify(ctx context.Context, pin PIN) (Account, func(context.Context) error, error) {
	token, err := o.Token(ctx, pin)
	if err != nil {
		return Account{}, nil, err
	}
	revoke := func(ctx context.Context) error {
		return exchange(ctx, o.transport, o.timeout, http.MethodDelete, "https://plex.tv/api/v2/users/signout", token, pin.ClientID, nil)
	}
	var user struct {
		ID       json.Number `json:"id"`
		Username string      `json:"username"`
		Title    string      `json:"title"`
	}
	if err := exchange(ctx, o.transport, o.timeout, http.MethodGet, "https://plex.tv/api/v2/user", token, pin.ClientID, &user); err != nil {
		return Account{}, revoke, err
	}
	var resources []struct {
		Name     string `json:"name"`
		ID       string `json:"clientIdentifier"`
		Provides string `json:"provides"`
		Owned    bool   `json:"owned"`
	}
	if err := exchange(ctx, o.transport, o.timeout, http.MethodGet, "https://plex.tv/api/v2/resources?includeHttps=1", token, pin.ClientID, &resources); err != nil {
		return Account{}, revoke, err
	}
	account := Account{ID: user.ID.String(), Name: cmp.Or(user.Title, user.Username), Servers: []Server{}}
	if account.ID == "" || account.Name == "" {
		return Account{}, revoke, &Error{Kind: ErrResponse}
	}
	for _, resource := range resources {
		if resource.ID != "" && slices.Contains(strings.Split(resource.Provides, ","), "server") {
			account.Servers = append(account.Servers, Server{ID: resource.ID, Name: cmp.Or(resource.Name, resource.ID), Owned: resource.Owned})
		}
	}
	return account, revoke, nil
}
