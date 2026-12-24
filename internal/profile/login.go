// SPDX-License-Identifier: GPL-2.0-or-later

package profile

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Login is a device session curatebrr created for a saved connection. Its
// encoded form is the connection credential, so only these can be signed out.
type Login struct {
	DeviceID string `json:"device"`
	UserID   string `json:"user"`
	Token    string `json:"token"`
}

// Credential encodes the login for encrypted storage.
func (l Login) Credential() string {
	data, _ := json.Marshal(l)
	return string(data)
}

// deviceName tells logins apart in the server's device list.
func (l Login) deviceName() string {
	return "curatebrr " + strings.ToUpper(l.DeviceID[max(0, len(l.DeviceID)-6):])
}

// ParseLogin reports false for a credential supplied by someone else.
func ParseLogin(credential string) (Login, bool) {
	var l Login
	err := json.Unmarshal([]byte(credential), &l)
	return l, err == nil && headerValue(l.DeviceID) && guid.MatchString(l.UserID) && headerValue(l.Token)
}

// ActiveLoginError reports a login that may still work after a sign-out the
// server did not confirm. Device is its name in the server's device list.
type ActiveLoginError struct {
	Device string
}

func (e *ActiveLoginError) Error() string { return "sign-out unconfirmed" }

// LoginDevice prepares a Jellyfin or Emby device at a connection's address.
func LoginDevice(address string, emby bool, timeout time.Duration, transport http.RoundTripper) (Device, error) {
	base, err := url.Parse(address)
	if err != nil || (base.Scheme != "http" && base.Scheme != "https") || base.Hostname() == "" ||
		base.User != nil || base.RawQuery != "" || base.Fragment != "" {
		return Device{}, ErrAddress
	}
	if transport == nil {
		transport = http.DefaultTransport
	}
	return Device{Base: base, Transport: transport, Timeout: timeout, Emby: emby}, nil
}

// SignIn creates a lasting login on a new device. The password goes only to
// this server and is never kept.
func (d Device) SignIn(ctx context.Context, username, password string) (Login, error) {
	d.ID = "curatebrr-" + strings.ToLower(rand.Text())
	d.Name = Login{DeviceID: d.ID}.deviceName()
	if strings.TrimSpace(username) == "" {
		return Login{}, ErrInvalidProfile
	}
	// Finish receiving the token even if the browser goes away so it can be revoked.
	var auth authentication
	err := d.request(context.WithoutCancel(ctx), "Users/AuthenticateByName", "", map[string]string{"Username": username, "Pw": password}, &auth)
	login := Login{DeviceID: d.ID, UserID: strings.ToLower(auth.User.ID), Token: auth.AccessToken}
	_, valid := ParseLogin(login.Credential())
	if err == nil && (!valid || !strings.EqualFold(auth.ServerID, auth.User.ServerID)) {
		err = errService
	}
	if err != nil && headerValue(login.Token) {
		err = errors.Join(err, d.SignOut(ctx, login))
	}
	if err != nil {
		return Login{}, err
	}
	return login, nil
}

// SignOut revokes a login on the server that issued it. An ActiveLoginError
// means the server did not confirm.
func (d Device) SignOut(ctx context.Context, login Login) error {
	d.ID, d.Name = login.DeviceID, login.deviceName()
	if err := d.request(context.WithoutCancel(ctx), "Sessions/Logout", login.Token, map[string]string{}, nil); err != nil {
		return errors.Join(&ActiveLoginError{Device: d.Name}, err)
	}
	return nil
}
