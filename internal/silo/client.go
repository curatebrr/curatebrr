// SPDX-License-Identifier: GPL-2.0-or-later

// Package silo talks only to Silo's native API. It can retry rate-limited requests
// but does not schedule refreshes or wait for a scan to finish.
package silo

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/rs/zerolog"

	"github.com/curatebrr/curatebrr/internal/store"
)

// ErrUnreachable and the other Silo errors classify sanitized upstream failures.
var (
	ErrUnreachable       = errors.New("silo unreachable")
	ErrMissingCapability = errors.New("silo capability unavailable")
	ErrNotFound          = errors.New("silo title not found")
	ErrPathNotFound      = errors.New("silo path not found")
	ErrUnauthorized      = errors.New("silo authorization failed")
	ErrProfileNotFound   = errors.New("silo profile not found")
	ErrResponse          = errors.New("invalid silo response")
	ErrLibraryRoot       = errors.New("cannot refresh a library root")
	ErrOutsideLibrary    = errors.New("folder is outside selected libraries")
)

// Error carries a stable category and HTTP status, with sanitized request context.
type Error struct {
	Kind       error `json:"-"`
	StatusCode int   `json:"statusCode,omitempty"`
	operation  string
	detail     string
	retryAfter string
}

func (e *Error) Error() string {
	if e.operation != "" {
		return fmt.Sprintf("%s: %d %s", e.operation, e.StatusCode, e.detail)
	}
	if e.StatusCode != 0 {
		return fmt.Sprintf("%s (HTTP %d)", e.Kind, e.StatusCode)
	}
	return e.Kind.Error()
}

func (e *Error) Unwrap() error { return e.Kind }

// File is a media path and size reported by Silo's native catalog.
type File struct {
	Path string
	Size int64
}

// ProbeResult separates the observed build from proven refresh and file-read support.
type ProbeResult struct {
	Build     string
	Refresh   bool
	ItemFiles bool
}

// Client authenticates requests to one saved Silo connection.
type Client struct {
	connection store.Connection
	credential string
	transport  http.RoundTripper
	timeout    time.Duration
	log        zerolog.Logger
	policy     requestPolicy
}

// New uses the connection's API-sourced library roots. Refresh accepts paths as
// Silo sees them; callers apply the connection's path mapping before calling it.
// The per-request timeout must be positive.
func New(c store.Connection, credential string, timeout time.Duration, log zerolog.Logger, transport http.RoundTripper, options ...Option) (*Client, error) {
	if timeout <= 0 {
		return nil, errors.New("silo request timeout must be positive")
	}
	c.Libraries = slices.Clone(c.Libraries)
	for i := range c.Libraries {
		c.Libraries[i].Paths = slices.Clone(c.Libraries[i].Paths)
	}
	c.SelectedLibraries = slices.Clone(c.SelectedLibraries)
	if transport == nil {
		transport = http.DefaultTransport
	}
	client := &Client{connection: c, credential: credential, timeout: timeout, log: log, transport: transport}
	for _, option := range options {
		option(client)
	}
	return client, nil
}

func (c *Client) request(ctx context.Context, method, endpoint string, body []byte, target any) error {
	return c.requestQuery(ctx, method, endpoint, nil, body, target)
}

func (c *Client) requestOnce(ctx context.Context, method, endpoint string, query url.Values, body []byte, target any) error {
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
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
	request, err := http.NewRequestWithContext(ctx, method, address.String(), bytes.NewReader(body))
	if err != nil {
		return &Error{Kind: ErrUnreachable}
	}
	request.Header.Set("Accept", "application/json")
	if c.credential != "" {
		request.Header.Set("Authorization", "Bearer "+c.credential)
	}
	// Silo's account-wide reads accept no profile header; admin history rejects
	// a declared profile unless it is the authenticated account's primary one.
	profileOptional := method == http.MethodGet && slices.Contains([]string{
		"/api/v2/libraries", "/api/v2/profiles", "/api/v2/system/identity",
		"/api/v2/admin/playback-history", "/api/v2/admin/playback-history/capabilities", "/api/v2/admin/sessions",
	}, endpoint)
	if !profileOptional && c.connection.ProfileID != "" {
		request.Header.Set("X-Profile-Id", c.connection.ProfileID)
	}

	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	// RoundTrip performs exactly one HTTP exchange and never follows redirects.
	response, err := c.transport.RoundTrip(request)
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
		return c.responseError(method, endpoint, status, data, response.Header.Get("Retry-After"))
	}
	if target != nil && json.Unmarshal(data, target) != nil {
		return &Error{Kind: ErrResponse, StatusCode: status}
	}
	return nil
}

// Refresh refuses every known library root, including unselected nested roots,
// before making a request. Unknown and unselected paths cannot authorize a scan.
func (c *Client) Refresh(ctx context.Context, folder string) error {
	folder = path.Clean(folder)
	for _, library := range c.connection.Libraries {
		for _, root := range library.Paths {
			if root != "" && folder == path.Clean(root) {
				return &Error{Kind: ErrLibraryRoot}
			}
		}
	}
	eligible := false
	if path.IsAbs(folder) {
		for _, library := range c.connection.Libraries {
			if !slices.Contains(c.connection.SelectedLibraries, library.ID) {
				continue
			}
			for _, root := range library.Paths {
				if root != "" && path.IsAbs(root) && strings.HasPrefix(folder, strings.TrimRight(path.Clean(root), "/")+"/") {
					eligible = true
				}
			}
		}
	}
	if !eligible {
		return &Error{Kind: ErrOutsideLibrary}
	}
	body, err := json.Marshal(struct {
		Path string `json:"path"`
	}{Path: folder})
	if err != nil {
		return err
	}
	return c.request(ctx, http.MethodPost, "/api/v2/scan", body, nil)
}

type catalogTitle struct {
	Type        string   `json:"type"`
	FolderPaths []string `json:"folder_paths"`
	Versions    []struct {
		Path string `json:"file_path"`
		Size *int64 `json:"file_size"`
	} `json:"versions"`
}

func (t catalogTitle) files() ([]File, error) {
	if t.Versions == nil {
		return nil, &Error{Kind: ErrResponse}
	}
	files := make([]File, 0, len(t.Versions))
	for _, version := range t.Versions {
		if version.Path == "" {
			return nil, &Error{Kind: ErrResponse}
		}
		if version.Size == nil {
			return nil, &Error{Kind: ErrResponse}
		}
		files = append(files, File{Path: version.Path, Size: *version.Size})
	}
	return files, nil
}

func (c *Client) title(ctx context.Context, id string) (catalogTitle, error) {
	var title catalogTitle
	err := c.request(ctx, http.MethodGet, "/api/v2/catalog/items/"+url.PathEscape(id), nil, &title)
	return title, err
}

// Files returns every version reported by the native catalog. A series is read
// through its seasons and episode details, since episode listings omit paths.
func (c *Client) Files(ctx context.Context, titleID string) ([]File, error) {
	title, err := c.title(ctx, titleID)
	if err != nil {
		return nil, err
	}
	files, err := title.files()
	if err != nil {
		return nil, err
	}
	if title.Type != "series" {
		return files, nil
	}
	base := "/api/v2/catalog/series/" + url.PathEscape(titleID) + "/seasons"
	var seasons struct {
		Items []struct {
			Number *int `json:"season_number"`
		} `json:"items"`
	}
	if err := c.request(ctx, http.MethodGet, base, nil, &seasons); err != nil {
		return nil, err
	}
	if seasons.Items == nil {
		return nil, &Error{Kind: ErrResponse}
	}
	for _, season := range seasons.Items {
		if season.Number == nil {
			return nil, &Error{Kind: ErrResponse}
		}
		var episodes struct {
			Items []struct {
				ID string `json:"content_id"`
			} `json:"items"`
		}
		if err := c.request(ctx, http.MethodGet, base+"/"+strconv.Itoa(*season.Number)+"/episodes", nil, &episodes); err != nil {
			return nil, err
		}
		if episodes.Items == nil {
			return nil, &Error{Kind: ErrResponse}
		}
		for _, episode := range episodes.Items {
			if episode.ID == "" {
				return nil, &Error{Kind: ErrResponse}
			}
			title, err := c.title(ctx, episode.ID)
			if errors.Is(err, ErrNotFound) {
				continue
			}
			if err != nil {
				return nil, err
			}
			episodeFiles, err := title.files()
			if err != nil {
				return nil, err
			}
			files = append(files, episodeFiles...)
		}
	}
	return files, nil
}

// Libraries discovers account-wide libraries before a profile is selected.
func (c *Client) Libraries(ctx context.Context) ([]store.Library, error) {
	var response struct {
		Items []store.Library `json:"items"`
	}
	err := c.request(ctx, http.MethodGet, "/api/v2/libraries", nil, &response)
	return response.Items, err
}

// Resolve preserves the registry's read-only folder-or-file connection test.
func (c *Client) Resolve(ctx context.Context, titleID, name string) (bool, error) {
	title, err := c.title(ctx, titleID)
	if err != nil {
		return false, err
	}
	if name == "" {
		return true, nil
	}
	name = path.Clean(name)
	for _, folder := range title.FolderPaths {
		if path.Clean(folder) == name {
			return true, nil
		}
	}
	for _, version := range title.Versions {
		if path.Clean(version.Path) == name || path.Dir(version.Path) == name {
			return true, nil
		}
	}
	return false, nil
}

// Probe records identity independently of capability, with one build log event
// per invocation. It uses a caller-supplied known title to probe path/size reads,
// never scans, and returns the build even when a capability is unavailable.
func (c *Client) Probe(ctx context.Context, titleID string) (ProbeResult, error) {
	var info struct {
		Build string `json:"server_version"`
	}
	result := ProbeResult{}
	if err := c.request(ctx, http.MethodGet, "/api/v2/system/info", nil, &info); err != nil {
		return result, err
	}
	if info.Build == "" {
		return result, &Error{Kind: ErrResponse}
	}
	result.Build = info.Build
	c.log.Info().Str("build", info.Build).Msg("Silo build observed")
	// Spec sections 8 and 16 (lines 385 and 654): no capability endpoint is
	// known. Only actual Refresh acceptance proves scan support. With no saved
	// sample, item path/size capability remains unproven without an API call.
	if titleID == "" {
		return result, nil
	}
	files, err := c.Files(ctx, titleID)
	if err != nil {
		return result, err
	}
	// An empty title is valid for confirmation but cannot prove path visibility.
	// The health caller can choose another known title without a client retry.
	result.ItemFiles = len(files) > 0
	return result, nil
}
