// SPDX-License-Identifier: GPL-2.0-or-later

// Package arr sends Radarr, Sonarr and Lidarr requests and imports inventory.
package arr

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"time"

	"github.com/rs/zerolog"

	"github.com/curatebrr/curatebrr/internal/store"
)

var (
	// ErrInvalidAddress identifies a malformed connection URL.
	ErrInvalidAddress = errors.New("invalid arr address")
	// ErrInvalidRequest identifies a request that could not be constructed.
	ErrInvalidRequest = errors.New("invalid arr request")
	// ErrUnreachable identifies an arr transport or service availability failure.
	ErrUnreachable = errors.New("arr unreachable")
	// ErrUnauthorized identifies rejected arr credentials.
	ErrUnauthorized = errors.New("arr authorization failed")
	// ErrNotFound identifies a title absent from its arr.
	ErrNotFound = errors.New("arr title not found")
	// ErrResponse identifies an unreadable or unsuccessful arr response.
	ErrResponse = errors.New("invalid arr response")
	// ErrTimeout identifies an arr read that exceeded its request deadline.
	ErrTimeout = errors.New("arr request timed out")
)

// RequestTimeout bounds inventory and request actions through the body read.
const RequestTimeout = 2 * time.Minute

// Request describes one Arr API call. Body, when present, is encoded as JSON.
type Request struct {
	Method   string
	Endpoint string
	Query    url.Values
	Body     any
}

// Send performs one exchange without following redirects. The caller supplies
// the deadline and guarded transport and owns the response body on success.
func (r Request) Send(ctx context.Context, transport http.RoundTripper, baseURL, key string) (*http.Response, error) {
	base, err := url.Parse(baseURL)
	if err != nil {
		return nil, ErrInvalidAddress
	}
	address := base.JoinPath(r.Endpoint)
	query := address.Query()
	maps.Copy(query, r.Query)
	address.RawQuery = query.Encode()
	return send(ctx, transport, r.Method, address.String(), key, r.Body)
}

// SystemStatus tests the configured address as-is, including any proxy query.
// The caller supplies the deadline and closes the response body.
func SystemStatus(ctx context.Context, transport http.RoundTripper, c store.Connection, key string) (*http.Response, error) {
	endpoint := "/api/v3/system/status"
	if c.Kind == "lidarr" {
		endpoint = "/api/v1/system/status"
	}
	address, err := url.JoinPath(c.URL, endpoint)
	if err != nil {
		return nil, ErrInvalidAddress
	}
	return send(ctx, transport, http.MethodGet, address, key, nil)
}

func send(ctx context.Context, transport http.RoundTripper, method, address, key string, input any) (*http.Response, error) {
	var body io.Reader
	if input != nil {
		data, err := json.Marshal(input)
		if err != nil {
			return nil, err
		}
		body = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, address, body)
	if err != nil {
		return nil, ErrInvalidRequest
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("X-Api-Key", key)
	if input != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if req.URL.User != nil {
		password, _ := req.URL.User.Password()
		req.SetBasicAuth(req.URL.User.Username(), password)
	}
	if transport == nil {
		transport = http.DefaultTransport
	}
	response, err := transport.RoundTrip(req)
	if errors.Is(err, store.ErrPaused) {
		return nil, store.ErrPaused
	}
	if err != nil {
		return nil, ErrUnreachable
	}
	return response, nil
}

// Error carries a stable category and status without upstream text or secrets.
type Error struct {
	Kind       error
	StatusCode int
}

func (e *Error) Error() string {
	if e.StatusCode != 0 {
		return fmt.Sprintf("%s (HTTP %d)", e.Kind, e.StatusCode)
	}
	return e.Kind.Error()
}

func (e *Error) Unwrap() error { return e.Kind }

type client struct {
	retainActivity bool
	connection     store.Connection
	credential     string
	transport      http.RoundTripper
	log            zerolog.Logger
	requestTimeout time.Duration
}

func (c client) read(ctx context.Context, endpoint string, query url.Values, target any) error {
	ctx, cancel := context.WithTimeout(ctx, c.requestTimeout)
	defer cancel()
	request := Request{Method: http.MethodGet, Endpoint: endpoint, Query: query}
	response, err := request.Send(ctx, c.transport, c.connection.URL, c.credential)
	if err != nil {
		if errors.Is(err, store.ErrPaused) {
			return store.ErrPaused
		}
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return &Error{Kind: ErrTimeout}
		}
		return &Error{Kind: ErrUnreachable}
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		kind := ErrResponse
		switch response.StatusCode {
		case 401, 403:
			kind = ErrUnauthorized
		case 404:
			kind = ErrNotFound
		case 502, 503, 504:
			kind = ErrUnreachable
		}
		return &Error{Kind: kind, StatusCode: response.StatusCode}
	}
	if err := json.NewDecoder(response.Body).Decode(target); err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return &Error{Kind: ErrTimeout}
		}
		return &Error{Kind: ErrResponse, StatusCode: response.StatusCode}
	}
	return nil
}

type titleResource struct {
	Slug      string        `json:"titleSlug"`
	ID        int64         `json:"id"`
	Name      string        `json:"title"`
	Path      string        `json:"path"`
	TMDB      int64         `json:"tmdbId"`
	TVDB      int64         `json:"tvdbId"`
	HasFile   bool          `json:"hasFile"`
	MovieFile *fileResource `json:"movieFile"`
	Images    []arrImage    `json:"images"`
}

type fileResource struct {
	ID           int64  `json:"id"`
	Path         string `json:"path"`
	RelativePath string `json:"relativePath"`
	Season       int    `json:"seasonNumber"`
	Size         *int64 `json:"size"`
}

func (r titleResource) title(kind string) store.ArrTitle {
	external := ""
	if kind == "radarr" && r.TMDB != 0 {
		external = "tmdb:" + strconv.FormatInt(r.TMDB, 10)
	} else if kind == "sonarr" && r.TVDB != 0 {
		external = "tvdb:" + strconv.FormatInt(r.TVDB, 10)
	}
	key := r.Path
	if key == "" {
		key = external
	}
	return store.ArrTitle{ID: r.ID, Key: key, Name: r.Name, Path: r.Path, ExternalID: external, PosterURL: remotePoster(r.Images), Files: []store.ArrFile{}}
}

func (c client) files(ctx context.Context, resource titleResource) (store.ArrTitle, error) {
	title := resource.title(c.connection.Kind)
	if c.retainActivity {
		title.Activity = &store.ArrTitleActivity{Slug: resource.Slug, Hydrated: true}
	}
	if c.connection.Kind == "radarr" {
		if resource.MovieFile != nil {
			file := resource.MovieFile
			name := file.Path
			if name == "" && file.RelativePath != "" && resource.Path != "" {
				name = path.Join(resource.Path, file.RelativePath)
			}
			if !path.IsAbs(name) || file.Size == nil || *file.Size < 0 {
				c.log.Warn().Int64("arrFileId", file.ID).Msg("Skipping Arr title with invalid file path or size")
				title.FilesUnavailable = true
				return title, nil
			}
			title.Files = append(title.Files, store.ArrFile{Path: name, Size: *file.Size})
		}
		return title, nil
	}
	var files []fileResource
	err := c.read(ctx, "/api/v3/episodefile", url.Values{"seriesId": {strconv.FormatInt(resource.ID, 10)}}, &files)
	if err != nil {
		return title, err
	}
	if files == nil {
		return title, &Error{Kind: ErrResponse}
	}
	seen := make(map[string]bool)
	for _, file := range files {
		if !path.IsAbs(file.Path) || file.Size == nil || *file.Size < 0 {
			c.log.Warn().Int64("arrFileId", file.ID).Msg("Skipping Arr title with invalid file path or size")
			title.FilesUnavailable = true
			continue
		}
		if !seen[file.Path] {
			seen[file.Path] = true
			title.Files = append(title.Files, store.ArrFile{Path: file.Path, Size: *file.Size})
		}
	}
	if title.FilesUnavailable {
		title.Files = nil
	}
	if !c.retainActivity || title.FilesUnavailable || len(title.Files) == 0 {
		return title, nil
	}
	for _, file := range files {
		title.Activity.Episodes = append(title.Activity.Episodes, store.EpisodeFile{ArrFile: store.ArrFile{Path: file.Path, Size: *file.Size}, Season: file.Season, Name: path.Base(file.Path)})
	}
	return title, nil
}

type historyResource struct {
	ID       int64         `json:"id"`
	Date     time.Time     `json:"date"`
	Type     string        `json:"eventType"`
	MovieID  int64         `json:"movieId"`
	SeriesID int64         `json:"seriesId"`
	Movie    titleResource `json:"movie"`
	Series   titleResource `json:"series"`
}

func decodeHistory(kind string, records []json.RawMessage) ([]store.ArrEvent, time.Time, error) {
	events := make([]store.ArrEvent, 0, len(records))
	var newest time.Time
	for _, payload := range records {
		var row historyResource
		if err := json.Unmarshal(payload, &row); err != nil || row.ID == 0 || row.Date.IsZero() {
			return nil, newest, &Error{Kind: ErrResponse}
		}
		title := row.Movie.title(kind)
		id := row.MovieID
		if kind == "sonarr" {
			title, id = row.Series.title(kind), row.SeriesID
		}
		events = append(events, store.ArrEvent{Key: "history:" + strconv.FormatInt(row.ID, 10), HistoryID: row.ID, TitleID: id,
			TitleKey: title.Key, Type: row.Type, Date: row.Date, Payload: payload})
		if row.Date.After(newest) {
			newest = row.Date
		}
	}
	return events, newest, nil
}
