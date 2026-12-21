// SPDX-License-Identifier: GPL-2.0-or-later

// Package tautulli reads ungrouped Plex history without exposing upstream credentials.
package tautulli

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"sync"
	"time"
)

// ErrRequest hides addresses, credentials and upstream response bodies.
var ErrRequest = errors.New("tautulli request failed; check its URL and API key")

// ErrResponse rejects malformed envelopes and pages.
var ErrResponse = errors.New("invalid Tautulli response")

// Client paces every command, including identity, at one request per second.
type Client struct {
	address, key string
	transport    http.RoundTripper
	interval     time.Duration
	pace         *pacing
}

// Option adjusts a Client.
type Option func(*Client)

// RequestInterval is the production spacing between requests to one Tautulli host.
const RequestInterval = time.Second

// WithRequestInterval replaces RequestInterval, including the wait before a host's first request.
func WithRequestInterval(interval time.Duration) Option {
	return func(c *Client) { c.interval = interval }
}

type pacing struct {
	mu   sync.Mutex
	next time.Time
}

var pacers sync.Map

// New shares pacing across clients that address the same Tautulli host.
func New(address, key string, transport http.RoundTripper, options ...Option) *Client {
	if transport == nil {
		transport = http.DefaultTransport
	}
	c := &Client{address: address, key: key, transport: transport, interval: RequestInterval}
	for _, option := range options {
		option(c)
	}
	base, _ := url.Parse(address)
	paceKey := address
	if base != nil {
		paceKey = base.Scheme + "://" + base.Host
	}
	value, _ := pacers.LoadOrStore(paceKey, &pacing{next: time.Now().Add(c.interval)})
	c.pace = value.(*pacing)
	return c
}
func (c *Client) read(ctx context.Context, command string, query url.Values, target any) error {
	c.pace.mu.Lock()
	defer c.pace.mu.Unlock()
	if delay := time.Until(c.pace.next); delay > 0 {
		timer := time.NewTimer(delay)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
		}
	}
	base, err := url.Parse(c.address)
	if err != nil {
		return ErrRequest
	}
	address := base.JoinPath("api/v2")
	if query == nil {
		query = url.Values{}
	}
	query.Set("apikey", c.key)
	query.Set("cmd", command)
	address.RawQuery = query.Encode()
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address.String(), nil)
	if err != nil {
		return ErrRequest
	}
	if req.URL.User != nil {
		password, _ := req.URL.User.Password()
		req.SetBasicAuth(req.URL.User.Username(), password)
	}
	defer func() { c.pace.next = time.Now().Add(c.interval) }()
	response, err := c.transport.RoundTrip(req)
	if err != nil {
		return ErrRequest
	}
	defer response.Body.Close()
	if response.StatusCode != 200 {
		return ErrRequest
	}
	var envelope struct {
		Response struct {
			Result string         `json:"result"`
			Data   jsontext.Value `json:"data"`
		} `json:"response"`
	}
	if json.UnmarshalRead(response.Body, &envelope) != nil || envelope.Response.Result != "success" {
		return ErrResponse
	}
	if json.Unmarshal(envelope.Response.Data, target) != nil {
		return ErrResponse
	}
	return nil
}

// Identity returns the Plex machine identifier configured in Tautulli.
func (c *Client) Identity(ctx context.Context) (string, error) {
	var info struct {
		ID string `json:"pms_identifier"`
	}
	err := c.read(ctx, "get_server_info", nil, &info)
	if err != nil {
		return "", err
	}
	if info.ID == "" {
		return "", ErrResponse
	}
	return info.ID, nil
}

// Page retains raw rows so one malformed record does not discard its neighbors.
type Page struct {
	Total *int             `json:"recordsFiltered"`
	Rows  []jsontext.Value `json:"data"`
}

// History reads one ungrouped oldest-first page, including archived viewers.
func (c *Client) History(ctx context.Context, offset int) (Page, error) {
	var page Page
	err := c.read(ctx, "get_history", url.Values{"grouping": {"0"}, "include_activity": {"0"}, "include_archived": {"1"}, "order_column": {"started"}, "order_dir": {"asc"}, "start": {strconv.Itoa(offset)}, "length": {"1000"}}, &page)
	if err == nil && (page.Total == nil || page.Rows == nil || *page.Total < 0 || len(page.Rows) > 1000) {
		err = ErrResponse
	}
	return page, err
}

// Row accepts numeric and string identifiers used by Tautulli's API.
type Row struct {
	ID           jsontext.Value `json:"row_id"`
	UserID       jsontext.Value `json:"user_id"`
	SectionID    jsontext.Value `json:"section_id"`
	SectionName  string         `json:"section_name"`
	LibraryName  string         `json:"library_name"`
	RatingKey    jsontext.Value `json:"rating_key"`
	Started      *int64         `json:"started"`
	Stopped      *int64         `json:"stopped"`
	PlayDuration *float64       `json:"play_duration"`
	Duration     *float64       `json:"duration"`
	Paused       *float64       `json:"paused_counter"`
	Title        string         `json:"title"`
	FullTitle    string         `json:"full_title"`
	SeriesTitle  string         `json:"grandparent_title"`
	GUID         string         `json:"guid"`
	MediaType    string         `json:"media_type"`
	Season       *int64         `json:"parent_media_index"`
	Episode      *int64         `json:"media_index"`
	FriendlyName string         `json:"friendly_name"`
	User         string         `json:"user"`
	Player       string         `json:"player"`
	Platform     string         `json:"platform"`
	IP           string         `json:"ip_address"`
	Location     string         `json:"location"`
	Decision     string         `json:"transcode_decision"`
}

// ID normalizes a reported numeric identifier without losing precision.
func ID(value jsontext.Value) string {
	var s string
	if json.Unmarshal(value, &s) != nil {
		s = string(value)
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n < 0 {
		return ""
	}
	return strconv.FormatInt(n, 10)
}

// UnmarshalJSON accepts Tautulli's empty numeric indexes and quoted numbers.
func (r *Row) UnmarshalJSON(data []byte) error {
	var fields map[string]jsontext.Value
	if err := json.Unmarshal(data, &fields); err != nil {
		return err
	}
	for _, name := range []string{"started", "stopped", "play_duration", "duration", "paused_counter", "parent_media_index", "media_index"} {
		raw, ok := fields[name]
		if !ok {
			continue
		}
		var text string
		if json.Unmarshal(raw, &text) == nil {
			if text == "" {
				fields[name] = jsontext.Value("null")
			} else {
				fields[name] = jsontext.Value(text)
			}
		}
	}
	normalized, err := json.Marshal(fields)
	if err != nil {
		return err
	}
	type wire Row
	return json.Unmarshal(normalized, (*wire)(r))
}

// Accounts maps Tautulli's owner plex.tv id to Plex's local owner account 1.
func (c *Client) Accounts(ctx context.Context) (map[string]string, error) {
	var users []struct {
		ID    jsontext.Value `json:"user_id"`
		Admin jsontext.Value `json:"is_admin"`
	}
	if err := c.read(ctx, "get_users", nil, &users); err != nil {
		return nil, err
	}
	mapped := map[string]string{}
	for _, user := range users {
		if ID(user.Admin) == "1" || string(user.Admin) == "true" {
			if id := ID(user.ID); id != "" {
				mapped[id] = "1"
			}
		}
	}
	return mapped, nil
}
