// SPDX-License-Identifier: GPL-2.0-or-later

package connections

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"

	"github.com/rs/zerolog"

	"github.com/curatebrr/curatebrr/internal/emby"
	"github.com/curatebrr/curatebrr/internal/jellyfin"
	"github.com/curatebrr/curatebrr/internal/plex"
	"github.com/curatebrr/curatebrr/internal/silo"
	"github.com/curatebrr/curatebrr/internal/store"
	"github.com/curatebrr/curatebrr/internal/tautulli"
)

// HTTPRemote only implements library listing and read-only connection tests.
// Transport is replaceable for tests; each call addresses the configured host
// once, so a redirect cannot forward a connection's credential elsewhere.
type HTTPRemote struct {
	Transport       http.RoundTripper
	SiloTimeout     time.Duration
	PlexTimeout     time.Duration
	JellyfinTimeout time.Duration
	EmbyTimeout     time.Duration
	Log             zerolog.Logger
}

func (h HTTPRemote) read(ctx context.Context, c store.Connection, credential, endpoint string, target any) (err error) {
	address := c.URL
	if c.Kind == "discord" {
		if credential != "" {
			address = credential
		}
	} else {
		base, parseErr := url.Parse(c.URL)
		if parseErr != nil {
			return errors.New("invalid connection address")
		}
		address = base.JoinPath(endpoint).String()
	}
	r, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return errors.New("invalid connection address")
	}
	r.Header.Set("Accept", "application/json")
	if r.URL.User != nil {
		password, _ := r.URL.User.Password()
		r.SetBasicAuth(r.URL.User.Username(), password)
	}
	switch c.Kind {
	case "radarr", "sonarr", "lidarr":
		r.Header.Set("X-Api-Key", credential)
	}
	transport := h.Transport
	if transport == nil {
		transport = http.DefaultTransport
	}
	response, err := transport.RoundTrip(r)
	if err != nil {
		return errors.New("connection request failed")
	}
	defer func() { err = errors.Join(err, response.Body.Close()) }()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return fmt.Errorf("connection returned HTTP %d", response.StatusCode)
	}
	if target != nil {
		return json.NewDecoder(response.Body).Decode(target)
	}
	_, err = io.Copy(io.Discard, response.Body)
	return err
}

// Libraries reads the selected server kind without refreshing media.
func (h HTTPRemote) Libraries(ctx context.Context, c store.Connection, credential string) ([]store.Library, error) {
	switch c.Kind {
	case "silo":
		client, err := silo.New(c, credential, h.SiloTimeout, h.Log, h.Transport)
		if err != nil {
			return nil, err
		}
		return client.Libraries(ctx)
	case "emby":
		client, err := emby.New(c, credential, h.EmbyTimeout, h.Transport)
		if err != nil {
			return nil, err
		}
		return client.Libraries(ctx)
	case "jellyfin":
		client, err := jellyfin.New(c, credential, h.JellyfinTimeout, h.Transport)
		if err != nil {
			return nil, err
		}
		return client.Libraries(ctx)
	case "plex":
		client, err := plex.New(c, credential, h.PlexTimeout, h.Log, h.Transport)
		if err != nil {
			return nil, err
		}
		return client.Libraries(ctx)
	default:
		return []store.Library{}, nil
	}
}

// Test validates saved credentials through a read-only upstream request.
func (h HTTPRemote) Test(ctx context.Context, c store.Connection, credential string, probe Probe) (bool, error) {
	if c.Kind == "tautulli" {
		_, err := tautulli.New(c.URL, credential, h.Transport).Identity(ctx)
		return false, err
	}
	if c.Kind == "silo" {
		client, err := silo.New(c, credential, h.SiloTimeout, h.Log, h.Transport)
		if err != nil {
			return false, err
		}
		if probe.TitleID != "" {
			return client.Resolve(ctx, probe.TitleID, probe.Path)
		}
		_, err = client.Probe(ctx, "")
		return false, err
	}
	if c.MediaServer() {
		_, err := h.Libraries(ctx, c, credential)
		return false, err
	}
	endpoint := "/api/v3/system/status"
	if c.Kind == "lidarr" {
		endpoint = "/api/v1/system/status"
	}
	return false, h.read(ctx, c, credential, endpoint, nil)
}
