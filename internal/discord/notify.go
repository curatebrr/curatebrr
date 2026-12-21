// SPDX-License-Identifier: GPL-2.0-or-later

// Package discord delivers caller-classified notifications to a saved Discord
// connection. It does not detect mismatches, classify outages, or run compares.
// A restart can repeat messages. An accepted POST with a lost response cannot
// be distinguished from a failure; there are no automatic retries.
package discord

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/curatebrr/curatebrr/internal/store"
)

var (
	// ErrConnection means the configured destination cannot be used.
	ErrConnection = errors.New("discord connection unavailable")
	// ErrEvent means a notification lacks its required stable identities.
	ErrEvent = errors.New("notification requires media server and event identities")
	// ErrDelivery means Discord did not acknowledge the notification.
	ErrDelivery = errors.New("discord delivery failed")
)

// DeliveryError keeps rate-limit timing available without exposing the webhook
// URL or response body in errors. The caller decides whether and when to retry.
type DeliveryError struct {
	StatusCode int
	RetryAfter string
}

func (e *DeliveryError) Error() string { return fmt.Sprintf("%s (HTTP %d)", ErrDelivery, e.StatusCode) }
func (e *DeliveryError) Unwrap() error { return ErrDelivery }

// RetryAt interprets Discord's seconds value, including fractions, or an HTTP
// date. Invalid or expired hints leave scheduling to the caller's backoff.
func (e *DeliveryError) RetryAt(now time.Time) time.Time {
	if e.StatusCode != http.StatusTooManyRequests {
		return time.Time{}
	}
	value := strings.TrimSpace(e.RetryAfter)
	if seconds, err := strconv.ParseFloat(value, 64); err == nil && seconds > 0 && !math.IsInf(seconds, 0) {
		delay := time.Duration(math.MaxInt64)
		// Saturate at the duration type's range instead of overflowing.
		if seconds < float64(math.MaxInt64/int64(time.Second)) {
			delay = time.Duration(seconds * float64(time.Second))
		}
		return now.Add(delay)
	}
	if at, err := http.ParseTime(value); err == nil && at.After(now) {
		return at
	}
	return time.Time{}
}

// MediaServer identifies the server named in an outage notification.
type MediaServer struct {
	ID   string
	Name string
}

// Mismatch is reported only after the caller determines that its refresh retry
// failed. TitleKey is the stable path or external ID, never a refresh ID or
// display name. Rate limiting is per title key and media server.
// Expected and Seen describe the caller's comparison, including paths or sizes.
type Mismatch struct {
	SourceID string `json:"-"`
	TitleKey string
	Server   MediaServer
	Title    string
	Expected string
	Seen     string
}

// Summary contains the completed first-run comparison for a newly connected
// media server.
type Summary struct {
	Server      MediaServer
	Titles      int // File count; field name retained for persisted summaries.
	Mismatches  int
	Agreeing    int
	Missing     int
	SizeDiffers int
	Unknown     int
	Examples    []string
	EventID     string // Optional stable identity for a distinct arr backfill.
}

type identity struct {
	server string
	kind   string
	event  string
}

// Notifier suppresses successful outage and first-run reports for its lifetime,
// and mismatches for 24 hours per title and server. Keep one instance
// per saved Discord connection for the process lifetime. Calls are safe to
// make concurrently; a failed send leaves the identity available to callers.
type Notifier struct {
	db                 Store
	connectionID       string
	revision           string
	credentialRevision string
	transport          http.RoundTripper
	mu                 sync.Mutex
	sent               map[identity]time.Time
	inFlight           map[identity]bool
	now                func() time.Time
	postTimeout        time.Duration
	publicURL          string
}

// Store supplies committed connection snapshots for notification sends.
type Store interface {
	ConnectionWithCredential(context.Context, string) (store.Connection, string, error)
}

// Option configures notification delivery.
type Option func(*Notifier)

// WithConnectionRevision fences sends begun for an endpoint that was replaced.
func WithConnectionRevision(revision, credentialRevision string) Option {
	return func(n *Notifier) { n.revision, n.credentialRevision = revision, credentialRevision }
}

// WithPublicURL sets the application address used in notification links.
func WithPublicURL(publicURL string) Option {
	return func(n *Notifier) { n.publicURL = strings.TrimRight(publicURL, "/") }
}

// New addresses the selected saved Discord connection. A nil transport uses
// http.DefaultTransport, like the connections store's read-only HTTP adapter.
func New(db Store, connectionID string, transport http.RoundTripper, options ...Option) *Notifier {
	if transport == nil {
		transport = http.DefaultTransport
	}
	n := &Notifier{db: db, connectionID: connectionID, transport: transport, sent: make(map[identity]time.Time), inFlight: make(map[identity]bool), now: time.Now, postTimeout: 15 * time.Second}
	for _, option := range options {
		option(n)
	}
	return n
}

// Down and Recovered receive stable outage IDs from the caller. Short-flap
// classification belongs to that caller; mismatch rate limiting is separate.
func (n *Notifier) Down(ctx context.Context, server MediaServer, outageID string) error {
	return n.send(ctx, server.ID, "down", outageID, "Media server down: "+server.Name)
}

// Recovered delivers recovery for the caller's stable outage identity.
func (n *Notifier) Recovered(ctx context.Context, server MediaServer, outageID string) error {
	return n.send(ctx, server.ID, "recovered", outageID, "Media server recovered: "+server.Name)
}

// Mismatch is a convenience for callers with a single result. Pass callers use
// Mismatches so the notifier can fold more than ten eligible titles per server.
func (n *Notifier) Mismatch(ctx context.Context, mismatch Mismatch) error {
	return n.Mismatches(ctx, []Mismatch{mismatch})
}

// Mismatches reports one pass. Successful sends suppress each title on that
// server for a rolling 24 hours. Failed sends release all represented titles.
func (n *Notifier) Mismatches(ctx context.Context, mismatches []Mismatch) error {
	keys := make([]identity, 0, len(mismatches))
	byKey := make(map[identity]Mismatch, len(mismatches))
	for _, mismatch := range mismatches {
		if mismatch.Server.ID == "" || mismatch.TitleKey == "" {
			return ErrEvent
		}
		key := identity{server: mismatch.Server.ID, kind: "mismatch", event: mismatch.TitleKey}
		if _, exists := byKey[key]; exists {
			continue
		}
		keys = append(keys, key)
		byKey[key] = mismatch
	}
	type group struct {
		keys       []identity
		mismatches []Mismatch
	}
	groups := make([]group, 0)
	servers := make(map[string]int)
	for _, key := range n.reserve(keys) {
		i, exists := servers[key.server]
		if !exists {
			i = len(groups)
			servers[key.server] = i
			groups = append(groups, group{})
		}
		groups[i].keys = append(groups[i].keys, key)
		groups[i].mismatches = append(groups[i].mismatches, byKey[key])
	}
	var result error
	pointer := n.mismatchesPointer()
	for _, group := range groups {
		if len(group.mismatches) > 10 {
			var content strings.Builder
			fmt.Fprintf(&content, "%d mismatches\nMedia server: %s\nFirst 10 titles:\n", len(group.mismatches), truncate(group.mismatches[0].Server.Name, 200))
			limit := min(150, max(0, (2000-contentLength(content.String())-contentLength(pointer))/10-3))
			for _, mismatch := range group.mismatches[:10] {
				fmt.Fprintf(&content, "- %s\n", truncate(mismatch.Title, limit))
			}
			content.WriteString(pointer)
			result = errors.Join(result, n.deliver(ctx, group.keys, content.String()))
			continue
		}
		for i, mismatch := range group.mismatches {
			result = errors.Join(result, n.deliver(ctx, group.keys[i:i+1], mismatchContent(mismatch, pointer)))
		}
	}
	return result
}

func (n *Notifier) mismatchesPointer() string {
	if n.publicURL == "" {
		return "See the Mismatches screen in curatebrr."
	}
	return "[See the Mismatches screen](" + n.publicURL + "/mismatches)"
}

func mismatchContent(m Mismatch, pointer string) string {
	header := fmt.Sprintf("Mismatch: %s\nMedia server: %s", m.Title, m.Server.Name)
	// Reserve room for both detail labels and the screen pointer even when the
	// title or server name alone is oversized. Details lose space first.
	labels := "\nExpected: \nSeen: \n" + pointer
	budget := max(2, 2000-contentLength(header)-contentLength(labels))
	expectedLimit := min(contentLength(m.Expected), budget/2)
	seenLimit := min(contentLength(m.Seen), budget-expectedLimit)
	expectedLimit = min(contentLength(m.Expected), budget-seenLimit)
	expected, seen := truncate(m.Expected, expectedLimit), truncate(m.Seen, seenLimit)
	header = truncate(header, 2000-contentLength(labels)-contentLength(expected)-contentLength(seen))
	return header + "\nExpected: " + expected + "\nSeen: " + seen + "\n" + pointer
}

// Count UTF-16 code units conservatively, including non-BMP characters, so a
// payload also fits Discord clients that count a surrogate pair as two units.
func contentLength(s string) int {
	size := 0
	for _, r := range s {
		size++
		if r > 0xffff {
			size++
		}
	}
	return size
}

func truncate(s string, limit int) string {
	if contentLength(s) <= limit {
		return s
	}
	if limit <= 0 {
		return ""
	}
	remaining := limit - 1
	for i, r := range s {
		size := 1
		if r > 0xffff {
			size = 2
		}
		if remaining < size {
			return s[:i] + "…"
		}
		remaining -= size
	}
	return s
}

// FirstRun delivers the first completed library comparison summary.
func (n *Notifier) FirstRun(ctx context.Context, summary Summary) error {
	var content strings.Builder
	pointer := n.mismatchesPointer()
	fmt.Fprintf(&content, "First-run summary\nMedia server: %s\nFiles compared: %d\nMismatches: %d\nAgreeing: %d\nMissing on server: %d\nSize differs: %d\nUnknown to arr: %d\n",
		truncate(summary.Server.Name, 120), summary.Titles, summary.Mismatches, summary.Agreeing, summary.Missing, summary.SizeDiffers, summary.Unknown)
	examples := summary.Examples[:min(20, len(summary.Examples))]
	if len(examples) > 0 {
		content.WriteString("First 20 examples:\n")
		// Divide the available message space so all selected examples and the
		// Mismatches pointer survive Discord's 2000-character content limit.
		limit := max(0, (2000-contentLength(content.String())-contentLength(pointer))/len(examples)-3)
		for _, example := range examples {
			example = strings.NewReplacer("\n", " ", "\r", " ").Replace(example)
			fmt.Fprintf(&content, "- %s\n", truncate(example, limit))
		}
	}
	content.WriteString(pointer)
	eventID := summary.EventID
	if eventID == "" {
		eventID = "first-run"
	}
	return n.send(ctx, summary.Server.ID, "first-run", eventID, content.String())
}

func (n *Notifier) send(ctx context.Context, serverID, kind, eventID, content string) error {
	if serverID == "" || eventID == "" {
		return ErrEvent
	}
	keys := n.reserve([]identity{{server: serverID, kind: kind, event: eventID}})
	if len(keys) == 0 {
		return nil
	}
	return n.deliver(ctx, keys, content)
}

func (n *Notifier) reserve(keys []identity) []identity {
	n.mu.Lock()
	defer n.mu.Unlock()
	now := n.now()
	// Outages and first-run reports retain their process-lifetime guarantee.
	// Only mismatch identities expire; removing outage IDs would repeat alerts.
	for key, sentAt := range n.sent {
		if key.kind == "mismatch" && !now.Before(sentAt.Add(24*time.Hour)) {
			delete(n.sent, key)
		}
	}
	reserved := make([]identity, 0, len(keys))
	for _, key := range keys {
		if _, sent := n.sent[key]; sent || n.inFlight[key] {
			continue
		}
		n.inFlight[key] = true
		reserved = append(reserved, key)
	}
	return reserved
}

func (n *Notifier) deliver(ctx context.Context, keys []identity, content string) error {
	err := n.post(ctx, content)
	n.mu.Lock()
	defer n.mu.Unlock()
	for _, key := range keys {
		delete(n.inFlight, key)
		if err == nil {
			n.sent[key] = n.now()
		}
	}
	return err
}

func (n *Notifier) post(ctx context.Context, content string) error {
	c, credential, err := n.db.ConnectionWithCredential(ctx, n.connectionID)
	if err != nil || c.Kind != "discord" || (n.revision != "" && (c.Revision != n.revision || c.CredentialRevision != n.credentialRevision)) {
		return ErrConnection
	}
	// Discord credentials are complete webhook URLs, never tokens to attach to
	// c.URL. Reading both in one snapshot prevents endpoint/secret mixing.
	address := c.URL
	if credential != "" {
		address = credential
	}
	payload := struct {
		Content         string `json:"content"`
		AllowedMentions struct {
			Parse []string `json:"parse"`
		} `json:"allowed_mentions"`
	}{Content: truncate(content, 2000)}
	payload.AllowedMentions.Parse = []string{}
	body, err := json.Marshal(payload)
	if err != nil {
		return ErrEvent
	}
	postCtx, cancel := context.WithTimeout(ctx, n.postTimeout)
	defer cancel()
	request, err := http.NewRequestWithContext(postCtx, http.MethodPost, address, bytes.NewReader(body))
	if err != nil || request.URL.Host == "" || (request.URL.Scheme != "http" && request.URL.Scheme != "https") {
		return ErrConnection
	}
	query := request.URL.Query()
	query.Set("wait", "true")
	request.URL.RawQuery = query.Encode()
	request.Header.Set("Content-Type", "application/json")
	// One exchange with its own deadline, without redirects or retries.
	response, err := n.transport.RoundTrip(request)
	if err != nil {
		return ErrDelivery
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return &DeliveryError{StatusCode: response.StatusCode, RetryAfter: response.Header.Get("Retry-After")}
	}
	// A 2xx confirms delivery even if its body cannot be read. Closing without
	// draining also prevents an accepted response body from delaying completion.
	return nil
}
