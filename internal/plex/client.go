// SPDX-License-Identifier: GPL-2.0-or-later

// Package plex sends targeted refreshes and reads Plex metadata. It never
// schedules work, retries requests, or waits for refresh confirmation.
package plex

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/rs/zerolog"

	"github.com/curatebrr/curatebrr/internal/store"
)

// ErrUnreachable and the other categories identify failures without exposing upstream text.
var (
	ErrUnreachable    = errors.New("plex unreachable")
	ErrNotFound       = errors.New("plex title not found")
	ErrUnauthorized   = errors.New("plex authorization failed")
	ErrResponse       = errors.New("invalid plex response")
	ErrLibraryRoot    = errors.New("cannot read or refresh a library root")
	ErrOutsideLibrary = errors.New("folder is outside selected libraries")
)

// Error carries a stable category and HTTP status, never upstream text or URLs.
type Error struct {
	Kind       error `json:"-"`
	StatusCode int   `json:"statusCode,omitempty"`
}

func (e *Error) Error() string {
	if e.StatusCode != 0 {
		return fmt.Sprintf("%s (HTTP %d)", e.Kind, e.StatusCode)
	}
	return e.Kind.Error()
}

func (e *Error) Unwrap() error { return e.Kind }

// Client sends authenticated requests to one Plex server.
type Client struct {
	connection store.Connection
	credential string
	transport  http.RoundTripper
	timeout    time.Duration
	log        zerolog.Logger
}

// New takes API-sourced libraries and an explicit request timeout, as Silo does.
// Callers apply the connection's path mapping before Refresh or Files.
func New(c store.Connection, credential string, timeout time.Duration, log zerolog.Logger, transport http.RoundTripper) (*Client, error) {
	if timeout <= 0 {
		return nil, errors.New("plex request timeout must be positive")
	}
	c.Libraries = slices.Clone(c.Libraries)
	for i := range c.Libraries {
		c.Libraries[i].Paths = slices.Clone(c.Libraries[i].Paths)
	}
	c.SelectedLibraries = slices.Clone(c.SelectedLibraries)
	if transport == nil {
		transport = http.DefaultTransport
	}
	return &Client{connection: c, credential: credential, timeout: timeout, transport: transport, log: log}, nil
}

func (c *Client) request(ctx context.Context, method, endpoint string, query url.Values, target any) error {
	base, err := url.Parse(c.connection.URL)
	if err != nil {
		return &Error{Kind: ErrUnreachable}
	}
	address := base.JoinPath(endpoint)
	values := address.Query()
	for key, entries := range query {
		values[key] = entries
	}
	address.RawQuery = values.Encode()
	// Plex expects the exact-match operator as a literal double equals.
	if query.Has("artist.title=") {
		address.RawQuery = strings.ReplaceAll(address.RawQuery, "artist.title%3D=", "artist.title==")
	}
	return exchange(ctx, c.transport, c.timeout, method, address.String(), c.credential, c.connection.ID, target)
}

func exchange(ctx context.Context, transport http.RoundTripper, timeout time.Duration, method, address, credential, clientID string, target any) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	r, err := http.NewRequestWithContext(ctx, method, address, nil)
	if err != nil {
		return &Error{Kind: ErrUnreachable}
	}
	r.Header.Set("Accept", "application/json")
	r.Header.Set("X-Plex-Product", "curatebrr")
	if r.URL.User != nil {
		password, _ := r.URL.User.Password()
		r.SetBasicAuth(r.URL.User.Username(), password)
	}
	if credential != "" {
		r.Header.Set("X-Plex-Token", credential)
	}
	if clientID != "" {
		r.Header.Set("X-Plex-Client-Identifier", clientID)
	}
	// One exchange, without redirects that could forward credentials.
	response, err := transport.RoundTrip(r)
	if err != nil {
		return &Error{Kind: ErrUnreachable}
	}
	defer func() { _ = response.Body.Close() }()
	data, err := io.ReadAll(response.Body)
	if err != nil {
		return &Error{Kind: ErrUnreachable, StatusCode: response.StatusCode}
	}
	status := response.StatusCode
	if status < 200 || status >= 300 {
		kind := ErrResponse
		switch status {
		case 401, 403:
			kind = ErrUnauthorized
		case 404:
			kind = ErrNotFound
		case 502, 503, 504:
			kind = ErrUnreachable
		}
		return &Error{Kind: kind, StatusCode: status}
	}
	if target != nil && json.Unmarshal(data, target) != nil {
		return &Error{Kind: ErrResponse, StatusCode: status}
	}
	return nil
}

func within(name, root string) bool {
	return root != "" && path.IsAbs(root) && path.IsAbs(name) && strings.HasPrefix(path.Clean(name), strings.TrimRight(path.Clean(root), "/")+"/")
}

// Refresh refuses every known library root before HTTP, including unselected
// nested roots. The longest selected root chooses the library for the folder.
func (c *Client) Refresh(ctx context.Context, folder string) error {
	library, err := RefreshLibrary(c.connection, folder)
	if err != nil {
		return err
	}
	// Autoscan and maintained Plex clients use GET for this refresh endpoint.
	return c.request(ctx, http.MethodGet, "/library/sections/"+url.PathEscape(library.ID)+"/refresh", url.Values{"path": {path.Clean(folder)}}, nil)
}

// RefreshLibrary chooses the longest selected root covering folder and refuses
// every known library root, including unselected nested roots.
func RefreshLibrary(connection store.Connection, folder string) (store.Library, error) {
	folder = path.Clean(folder)
	var selected store.Library
	longest := 0
	for _, library := range connection.Libraries {
		for _, root := range library.Paths {
			if root != "" && folder == path.Clean(root) {
				return store.Library{}, &Error{Kind: ErrLibraryRoot}
			}
			if slices.Contains(connection.SelectedLibraries, library.ID) && within(folder, root) && len(path.Clean(root)) > longest {
				selected, longest = library, len(path.Clean(root))
			}
		}
	}
	if selected.ID == "" {
		return store.Library{}, &Error{Kind: ErrOutsideLibrary}
	}
	return selected, nil
}

// Libraries returns the server's library roots and media types.
func (c *Client) Libraries(ctx context.Context) ([]store.Library, error) {
	var response struct {
		Container *struct {
			Libraries []struct {
				Key       string `json:"key"`
				Title     string `json:"title"`
				Type      string `json:"type"`
				Locations []struct {
					Path string `json:"path"`
				} `json:"Location"`
			} `json:"Directory"`
		} `json:"MediaContainer"`
	}
	if err := c.request(ctx, http.MethodGet, "/library/sections", nil, &response); err != nil {
		return nil, err
	}
	if response.Container == nil {
		return nil, &Error{Kind: ErrResponse}
	}
	libraries := make([]store.Library, 0, len(response.Container.Libraries))
	for _, library := range response.Container.Libraries {
		if library.Key == "" {
			return nil, &Error{Kind: ErrResponse}
		}
		entry := store.Library{ID: library.Key, Name: library.Title, Type: library.Type, Paths: []string{}}
		for _, location := range library.Locations {
			entry.Paths = append(entry.Paths, location.Path)
		}
		libraries = append(libraries, entry)
	}
	return libraries, nil
}
