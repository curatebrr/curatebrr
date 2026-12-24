// SPDX-License-Identifier: GPL-2.0-or-later

// Package jellyfin accesses a Jellyfin server with a connection's own login.
package jellyfin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/curatebrr/curatebrr/internal/mediasession"
	"github.com/curatebrr/curatebrr/internal/profile"
	"github.com/curatebrr/curatebrr/internal/store"
)

// ErrUnreachable identifies transport failures without revealing the request URL.
var ErrUnreachable = errors.New("cannot reach Jellyfin")

// ErrResponse identifies invalid or inconsistent Jellyfin data.
var ErrResponse = errors.New("invalid Jellyfin response")

// Error exposes only the HTTP status of a rejected request.
type Error struct {
	StatusCode int
}

func (e *Error) Error() string {
	return fmt.Sprintf("Jellyfin returned HTTP %d", e.StatusCode)
}

// AccessDenied reports an expired token or insufficient user permissions.
func AccessDenied(err error) bool {
	var rejected *Error
	return errors.As(err, &rejected) && (rejected.StatusCode == http.StatusUnauthorized || rejected.StatusCode == http.StatusForbidden)
}

// Client sends authenticated requests to a single Jellyfin server.
type Client struct {
	base      *url.URL
	token     string
	created   bool // curatebrr signed in itself, so the login may cover every profile.
	timeout   time.Duration
	transport http.RoundTripper
}

// New accepts an HTTP(S) server address with an optional path prefix.
// The credential is a login curatebrr created or a restricted user's access token.
func New(c store.Connection, credential string, timeout time.Duration, transport http.RoundTripper) (*Client, error) {
	base, err := url.Parse(c.URL)
	if err != nil || (base.Scheme != "http" && base.Scheme != "https") || base.Hostname() == "" ||
		base.User != nil || base.RawQuery != "" || base.Fragment != "" {
		return nil, errors.New("invalid Jellyfin address")
	}
	token := credential
	login, created := profile.ParseLogin(credential)
	if created {
		token = login.Token
	}
	if strings.TrimSpace(token) == "" || strings.ContainsAny(token, "\r\n\"\\,") {
		return nil, errors.New("invalid Jellyfin access token")
	}
	if timeout <= 0 {
		return nil, errors.New("expected a positive Jellyfin request timeout")
	}
	if transport == nil {
		transport = http.DefaultTransport
	}
	return &Client{base: base, token: token, created: created, timeout: timeout, transport: transport}, nil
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
	req.Header.Set("Authorization", `MediaBrowser Token="`+c.token+`"`)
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
	const maxResponseBytes = 2 << 20
	body, err := io.ReadAll(io.LimitReader(response.Body, maxResponseBytes+1))
	if len(body) > maxResponseBytes {
		return ErrResponse
	}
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

// Identity checks the authenticated server's product, installation ID and version.
func (c *Client) Identity(ctx context.Context) (Identity, error) {
	var result struct {
		Identity
		ProductName string
	}
	if err := c.read(ctx, "System/Info", &result); err != nil {
		return Identity{}, err
	}
	if result.ProductName != "Jellyfin Server" || strings.TrimSpace(result.ID) == "" || strings.TrimSpace(result.Version) == "" {
		return Identity{}, ErrResponse
	}
	return result.Identity, nil
}

func (c *Client) user(ctx context.Context, server Identity) (mediasession.User, error) {
	var user mediasession.User
	if err := c.read(ctx, "Users/Me", &user); err != nil {
		return user, err
	}
	if !strings.EqualFold(user.ServerID, server.ID) || !itemID.MatchString(user.ID) || !user.Complete() || !c.created && !user.Restricted() {
		return user, ErrResponse
	}
	return user, nil
}

// Jellyfin shows other profiles' sessions only to administrators. Permission
// to control other profiles does not change its session list.
func (c *Client) account(user mediasession.User) mediasession.Account {
	return mediasession.Account{ID: strings.ToLower(user.ID), Name: user.Name, Administrator: user.Administrator(), Everyone: c.created && user.Administrator()}
}

// Account checks the server and identifies the login curatebrr created. A
// supplied token's profile is left empty because only its sessions need it.
func (c *Client) Account(ctx context.Context) (Identity, mediasession.Account, error) {
	server, err := c.Identity(ctx)
	if err != nil || !c.created {
		return server, mediasession.Account{}, err
	}
	user, err := c.user(ctx, server)
	if err != nil {
		return Identity{}, mediasession.Account{}, err
	}
	return server, c.account(user), nil
}

// Libraries lists the collection folders this account can use. Jellyfin's view Path
// points to a virtual folder in its configuration, not a media root.
func (c *Client) Libraries(ctx context.Context) ([]store.Library, error) {
	_, libraries, err := c.visible(ctx)
	return libraries, err
}

func (c *Client) visible(ctx context.Context) (Identity, []store.Library, error) {
	server, err := c.Identity(ctx)
	if err != nil {
		return server, nil, err
	}
	var user *mediasession.User
	if c.created {
		current, err := c.user(ctx, server)
		if err != nil {
			return server, nil, err
		}
		user = &current
	}
	libraries, err := c.libraries(ctx, server, user)
	return server, libraries, err
}

// UserViews leaves out libraries a person hides or groups on their own home
// screen, so administrators read the server's folder list instead.
func (c *Client) libraries(ctx context.Context, server Identity, user *mediasession.User) ([]store.Library, error) {
	endpoint := "UserViews"
	if user != nil && user.Administrator() {
		endpoint = "Library/MediaFolders"
	}
	var result struct {
		Items []struct {
			ID                         string `json:"Id"`
			ServerID                   string `json:"ServerId"`
			Name, Type, CollectionType string
		}
	}
	if err := c.read(ctx, endpoint, &result); err != nil {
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
		if view.ServerID != server.ID || strings.TrimSpace(view.ID) == "" || strings.TrimSpace(view.Name) == "" {
			return nil, ErrResponse
		}
		if user != nil && !user.Permits(view.ID) {
			continue
		}
		libraries = append(libraries, store.Library{ID: view.ID, Name: view.Name, Type: view.CollectionType, Paths: []string{}})
	}
	return libraries, nil
}

// File preserves the size Jellyfin reported for a media source, if known.
type File struct {
	Path string
	Size *int64
}

var itemID = regexp.MustCompile(`^[a-fA-F0-9]{32}$`)

// Item reads the sources of one known item, without a catalog search.
func (c *Client) Item(ctx context.Context, id string) ([]File, error) {
	if !itemID.MatchString(id) {
		return nil, errors.New("invalid Jellyfin item ID")
	}
	var item struct {
		ID           string `json:"Id"`
		Path         string
		MediaSources []File
	}
	if err := c.read(ctx, "Items/"+id, &item); err != nil {
		return nil, err
	}
	if !strings.EqualFold(item.ID, id) {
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
