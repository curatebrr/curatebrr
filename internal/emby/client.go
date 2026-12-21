// SPDX-License-Identifier: GPL-2.0-or-later

// Package emby accesses an Emby server with a restricted user's access token.
package emby

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/curatebrr/curatebrr/internal/store"
)

// ErrUnreachable identifies transport failures without revealing the request URL.
var ErrUnreachable = errors.New("cannot reach Emby")

// ErrResponse identifies invalid or inconsistent Emby data.
var ErrResponse = errors.New("invalid Emby response")

// ErrPolicy identifies profiles without an explicit restricted folder policy.
var ErrPolicy = errors.New("expected a restricted Emby profile")

// ErrCredential indicates an invalid profile ID and token pair.
var ErrCredential = errors.New("invalid Emby profile ID or access token")

// Error exposes only the HTTP status of a rejected request.
type Error struct {
	StatusCode int
}

func (e *Error) Error() string {
	return fmt.Sprintf("Emby returned HTTP %d", e.StatusCode)
}

// AccessDenied reports an expired token or insufficient user permissions.
func AccessDenied(err error) bool {
	var rejected *Error
	return errors.Is(err, ErrPolicy) || (errors.As(err, &rejected) &&
		(rejected.StatusCode == http.StatusUnauthorized || rejected.StatusCode == http.StatusForbidden))
}

// Client sends authenticated requests to a single Emby server.
type Client struct {
	base      *url.URL
	profileID string
	token     string
	timeout   time.Duration
	transport http.RoundTripper
}

var (
	guid        = regexp.MustCompile(`^[a-fA-F0-9]{32}$`)
	itemID      = regexp.MustCompile(`^[0-9]+$`)
	accessToken = regexp.MustCompile(`^[[:graph:]]+$`)
)

// New takes the configured API base (including /emby) and a profileID:token credential.
func New(c store.Connection, credential string, timeout time.Duration, transport http.RoundTripper) (*Client, error) {
	base, err := url.Parse(c.URL)
	if err != nil || (base.Scheme != "http" && base.Scheme != "https") || base.Hostname() == "" ||
		base.User != nil || base.RawQuery != "" || base.Fragment != "" {
		return nil, errors.New("invalid Emby address")
	}
	profileID, token, ok := strings.Cut(credential, ":")
	if !ok || !guid.MatchString(profileID) || strings.Contains(token, ":") || !accessToken.MatchString(token) {
		return nil, ErrCredential
	}
	if timeout <= 0 {
		return nil, errors.New("expected a positive Emby request timeout")
	}
	if transport == nil {
		transport = http.DefaultTransport
	}
	return &Client{base: base, profileID: profileID, token: token, timeout: timeout, transport: transport}, nil
}

func (c *Client) read(ctx context.Context, endpoint string, target any) error {
	return c.request(ctx, http.MethodGet, endpoint, nil, nil, target)
}

func (c *Client) request(ctx context.Context, method, endpoint string, query url.Values, payload io.Reader, target any) error {
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	address := c.base.JoinPath(endpoint)
	address.RawQuery = query.Encode()
	req, err := http.NewRequestWithContext(ctx, method, address.String(), payload)
	if err != nil {
		return ErrUnreachable
	}
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("X-Emby-Token", c.token)
	response, err := c.transport.RoundTrip(req)
	if err != nil {
		return errors.Join(ctx.Err(), ErrUnreachable)
	}
	defer response.Body.Close()
	if method == http.MethodPost {
		if response.StatusCode >= 200 && response.StatusCode < 300 {
			return nil
		}
		return &Error{StatusCode: response.StatusCode}
	}
	if response.StatusCode != http.StatusOK {
		return &Error{StatusCode: response.StatusCode}
	}
	body, err := io.ReadAll(response.Body)
	if err != nil {
		return errors.Join(ctx.Err(), ErrUnreachable)
	}
	if json.Unmarshal(body, target) != nil {
		return ErrResponse
	}
	return nil
}

// Identity identifies the server installation and reported build.
type Identity struct {
	ID      string `json:"Id"`
	Version string
}

// Identity checks the installation and the supplied profile's access policy.
func (c *Client) Identity(ctx context.Context) (Identity, error) {
	server, _, err := c.verify(ctx)
	return server, err
}

func (c *Client) verify(ctx context.Context) (Identity, map[string]bool, error) {
	var server Identity
	if err := c.read(ctx, "System/Info", &server); err != nil {
		return Identity{}, nil, err
	}
	if !guid.MatchString(server.ID) || strings.TrimSpace(server.Version) == "" {
		return Identity{}, nil, ErrResponse
	}
	var profile struct {
		ID       string `json:"Id"`
		ServerID string `json:"ServerId"`
		Policy   struct {
			IsAdministrator, EnableAllFolders *bool
			EnabledFolders                    []string
		}
	}
	if err := c.read(ctx, "Users/"+c.profileID, &profile); err != nil {
		return Identity{}, nil, err
	}
	if !strings.EqualFold(profile.ID, c.profileID) || !strings.EqualFold(profile.ServerID, server.ID) {
		return Identity{}, nil, ErrResponse
	}
	policy := profile.Policy
	if policy.IsAdministrator == nil || *policy.IsAdministrator || policy.EnableAllFolders == nil || *policy.EnableAllFolders || policy.EnabledFolders == nil {
		return Identity{}, nil, ErrPolicy
	}
	folders := make(map[string]bool, len(policy.EnabledFolders))
	for _, id := range policy.EnabledFolders {
		if !guid.MatchString(id) {
			return Identity{}, nil, ErrPolicy
		}
		folders[strings.ToLower(id)] = true
	}
	return server, folders, nil
}

// Libraries scopes each numeric item ID to its Emby installation and folder GUID.
func (c *Client) Libraries(ctx context.Context) ([]store.Library, error) {
	server, folders, err := c.verify(ctx)
	if err != nil {
		return nil, err
	}
	return c.libraries(ctx, server, folders)
}

func (c *Client) libraries(ctx context.Context, server Identity, folders map[string]bool) ([]store.Library, error) {
	var result struct {
		Items []struct {
			ID                         string `json:"Id"`
			ServerID                   string `json:"ServerId"`
			GUID                       string `json:"Guid"`
			Name, Type, CollectionType string
		}
	}
	if err := c.read(ctx, "Users/"+c.profileID+"/Views", &result); err != nil {
		return nil, err
	}
	if result.Items == nil {
		return nil, ErrResponse
	}
	libraries := make([]store.Library, 0, len(result.Items))
	for _, view := range result.Items {
		if view.Type == "" {
			return nil, ErrResponse
		}
		if view.Type != "CollectionFolder" {
			continue
		}
		if !strings.EqualFold(view.ServerID, server.ID) || !guid.MatchString(view.GUID) {
			return nil, ErrResponse
		}
		if !folders[strings.ToLower(view.GUID)] {
			continue
		}
		if !itemID.MatchString(view.ID) || strings.TrimSpace(view.Name) == "" {
			return nil, ErrResponse
		}
		selectionID := librarySelection(server.ID, view.ID, view.GUID)
		libraries = append(libraries, store.Library{ID: selectionID, Name: view.Name, Type: view.CollectionType, Paths: []string{}})
	}
	return libraries, nil
}

func librarySelection(serverID, itemID, folderGUID string) string {
	scope := sha256.Sum256([]byte(strings.ToLower(serverID + ":" + folderGUID)))
	return fmt.Sprintf("%s:%x", itemID, scope)
}

// File preserves the size Emby reported for a media source, if known.
type File struct {
	Path string
	Size *int64
}

// Item reads the sources of one known item, without a catalog search.
func (c *Client) Item(ctx context.Context, id string) ([]File, error) {
	if !itemID.MatchString(id) {
		return nil, errors.New("invalid Emby item ID")
	}
	server, _, err := c.verify(ctx)
	if err != nil {
		return nil, err
	}
	var item struct {
		ServerID     string `json:"ServerId"`
		ID           string `json:"Id"`
		Path         string
		MediaSources []File
	}
	if err := c.read(ctx, "Users/"+c.profileID+"/Items/"+id, &item); err != nil {
		return nil, err
	}
	if item.ID != id || !strings.EqualFold(item.ServerID, server.ID) {
		return nil, ErrResponse
	}
	matched := false
	for _, source := range item.MediaSources {
		if source.Path == "" || (source.Size != nil && *source.Size < 0) {
			return nil, ErrResponse
		}
		if source.Path == item.Path {
			matched = true
		}
	}
	if !matched {
		return nil, ErrResponse
	}
	return item.MediaSources, nil
}
