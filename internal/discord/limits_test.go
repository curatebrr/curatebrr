// SPDX-License-Identifier: GPL-2.0-or-later

package discord

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf16"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
	"github.com/curatebrr/curatebrr/internal/store/storetest"
)

func testNotifier(t *testing.T, handler http.HandlerFunc) *Notifier {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	db, err := storetest.Open(t.Context(), filepath.Join(t.TempDir(), "curatebrr.db"))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	connection, err := db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Refreshes: true}, Kind: "discord", Name: "Discord", URL: server.URL}, "")
	require.NoError(t, err)
	return New(db, connection.ID, nil)
}

func readContent(t *testing.T, r *http.Request) string {
	t.Helper()
	var payload struct {
		Content string `json:"content"`
	}
	assert.NoError(t, json.NewDecoder(r.Body).Decode(&payload))
	return payload.Content
}

func TestHungPOSTDoesNotBlockAnotherServerAndReleasesReservation(t *testing.T) {
	hanging := make(chan struct{})
	var calls atomic.Int32
	n := testNotifier(t, func(w http.ResponseWriter, r *http.Request) {
		content := readContent(t, r)
		if strings.Contains(content, "Server A") && calls.Add(1) == 1 {
			close(hanging)
			<-r.Context().Done()
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	n.postTimeout = 100 * time.Millisecond
	serverA := MediaServer{ID: "a", Name: "Server A"}
	serverB := MediaServer{ID: "b", Name: "Server B"}
	aDone := make(chan error, 1)
	go func() { aDone <- n.Down(t.Context(), serverA, "outage") }()
	select {
	case <-hanging:
	case <-time.After(5 * time.Second):
		t.Fatal("A did not reach endpoint")
	}
	bDone := make(chan error, 1)
	go func() {
		// A duplicate must be suppressed even while the first POST is in flight.
		err := n.Down(t.Context(), serverA, "outage")
		if err == nil {
			err = n.Down(t.Context(), serverB, "outage")
		}
		bDone <- err
	}()
	select {
	case err := <-bDone:
		require.NoError(t, err)
	case err := <-aDone:
		t.Fatalf("B waited for A's deadline: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("B blocked")
	}
	select {
	case err := <-aDone:
		t.Fatalf("A completed before B was delivered: %v", err)
	default:
	}
	require.EqualValues(t, 1, calls.Load())
	select {
	case err := <-aDone:
		require.ErrorIs(t, err, ErrDelivery)
	case <-time.After(5 * time.Second):
		t.Fatal("A did not reach its deadline")
	}
	require.NoError(t, n.Down(t.Context(), serverA, "outage"))
	require.EqualValues(t, 2, calls.Load(), "failure releases the identity for a later caller report")
}

func TestMismatchRollingWindowStartsAtSuccessfulSend(t *testing.T) {
	posts := 0
	now := time.Date(2026, 11, 4, 12, 0, 0, 0, time.UTC)
	n := testNotifier(t, func(w http.ResponseWriter, _ *http.Request) { posts++; w.WriteHeader(http.StatusNoContent) })
	n.now = func() time.Time { return now }
	m := Mismatch{TitleKey: "/Movies/X2", Title: "X2", Server: MediaServer{ID: "a", Name: "A"}}
	require.NoError(t, n.Mismatch(t.Context(), m))
	now = now.Add(23 * time.Hour)
	require.NoError(t, n.Mismatch(t.Context(), m))
	require.Equal(t, 1, posts)
	now = now.Add(time.Hour + time.Minute)
	require.NoError(t, n.Mismatch(t.Context(), m))
	require.Equal(t, 2, posts)
	// The same title key is independent on another server.
	m.Server.ID = "b"
	require.NoError(t, n.Mismatch(t.Context(), m))
	require.Equal(t, 3, posts)
}

func TestMismatchWindowBeginsAfterSuccessAndOutagesDoNotExpire(t *testing.T) {
	now := time.Date(2026, 11, 4, 12, 0, 0, 0, time.UTC)
	calls := 0
	n := testNotifier(t, func(w http.ResponseWriter, _ *http.Request) {
		calls++
		if calls == 1 {
			now = now.Add(2 * time.Hour)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		now = now.Add(time.Hour)
		w.WriteHeader(http.StatusNoContent)
	})
	n.now = func() time.Time { return now }
	m := Mismatch{TitleKey: "tmdb:36657", Title: "X2", Server: MediaServer{ID: "a", Name: "A"}}
	require.ErrorIs(t, n.Mismatch(t.Context(), m), ErrDelivery)
	require.NoError(t, n.Mismatch(t.Context(), m))
	require.Equal(t, 2, calls)
	now = now.Add(24*time.Hour - time.Minute)
	require.NoError(t, n.Mismatch(t.Context(), m))
	require.Equal(t, 2, calls, "window starts at success, not the beginning of the failed or successful POST")
	require.NoError(t, n.Down(t.Context(), m.Server, "outage"))
	require.NoError(t, n.Recovered(t.Context(), m.Server, "outage"))
	now = now.Add(48 * time.Hour)
	require.NoError(t, n.Down(t.Context(), m.Server, "outage"))
	require.NoError(t, n.Recovered(t.Context(), m.Server, "outage"))
	require.Equal(t, 4, calls, "outage identities are never expired by mismatch pruning")
}

func passMismatches(count int, server string) []Mismatch {
	result := make([]Mismatch, count)
	for i := range result {
		result[i] = Mismatch{TitleKey: fmt.Sprintf("path/%d", i), Title: fmt.Sprintf("Title %02d", i), Server: MediaServer{ID: server, Name: server}, Expected: "new", Seen: "old"}
	}
	return result
}

func TestMismatchPassFoldsOnlyAboveTenAfterFilteringPerServer(t *testing.T) {
	for _, count := range []int{10, 11} {
		t.Run(strconv.Itoa(count), func(t *testing.T) {
			var contents []string
			n := testNotifier(t, func(w http.ResponseWriter, r *http.Request) {
				contents = append(contents, readContent(t, r))
				w.WriteHeader(http.StatusNoContent)
			})
			pass := passMismatches(count, "a")
			require.NoError(t, n.Mismatches(t.Context(), pass))
			if count == 10 {
				require.Len(t, contents, 10)
			} else {
				require.Len(t, contents, 1)
				require.Contains(t, contents[0], "11 mismatches")
				for _, m := range pass[:10] {
					require.Contains(t, contents[0], m.Title)
				}
				require.NotContains(t, contents[0], pass[10].Title)
			}
			delivered := len(contents)
			require.NoError(t, n.Mismatches(t.Context(), pass))
			require.Len(t, contents, delivered, "every title represented by a fold is rate limited")
		})
	}
	t.Run("filter before folding and group by server", func(t *testing.T) {
		var contents []string
		n := testNotifier(t, func(w http.ResponseWriter, r *http.Request) {
			contents = append(contents, readContent(t, r))
			w.WriteHeader(http.StatusNoContent)
		})
		pass := passMismatches(11, "a")
		require.NoError(t, n.Mismatch(t.Context(), pass[0]))
		pass = append(pass, pass[1]) // duplicate title in a pass counts only once
		pass = append(pass, passMismatches(11, "b")...)
		require.NoError(t, n.Mismatches(t.Context(), pass))
		require.Len(t, contents, 12, "one prior report, ten individual A reports, one B fold")
		require.Contains(t, contents[11], "11 mismatches")
	})
}

func TestFailedFoldReleasesEveryTitleWithoutRetrying(t *testing.T) {
	calls := 0
	n := testNotifier(t, func(w http.ResponseWriter, _ *http.Request) {
		calls++
		if calls == 1 {
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	pass := passMismatches(11, "a")
	require.ErrorIs(t, n.Mismatches(t.Context(), pass), ErrDelivery)
	require.Equal(t, 1, calls)
	require.NoError(t, n.Mismatches(t.Context(), pass))
	require.NoError(t, n.Mismatches(t.Context(), pass))
	require.Equal(t, 2, calls)
}

type unreadableBody struct{}

func (unreadableBody) Read([]byte) (int, error) { return 0, errors.New("private response read error") }
func (unreadableBody) Close() error             { return nil }

type testTransport func(*http.Request) (*http.Response, error)

func (f testTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestSuccessfulResponseIsDeliveredDespiteUnreadableBody(t *testing.T) {
	n := testNotifier(t, func(http.ResponseWriter, *http.Request) { t.Error("unexpected HTTP request") })
	calls := 0
	n.transport = testTransport(func(*http.Request) (*http.Response, error) {
		calls++
		return &http.Response{StatusCode: http.StatusOK, Body: unreadableBody{}}, nil
	})
	m := passMismatches(1, "a")[0]
	require.NoError(t, n.Mismatch(t.Context(), m))
	require.NoError(t, n.Mismatch(t.Context(), m))
	require.Equal(t, 1, calls)
}

func TestMessagesFitDiscordLimitAndTruncateDetailsFirst(t *testing.T) {
	var contents []string
	n := testNotifier(t, func(w http.ResponseWriter, r *http.Request) {
		content := readContent(t, r)
		assert.LessOrEqual(t, len(utf16.Encode([]rune(content))), 2000)
		contents = append(contents, content)
		w.WriteHeader(http.StatusNoContent)
	})
	m := passMismatches(1, "server-a")[0]
	m.Expected, m.Seen = strings.Repeat("😀", 2100), strings.Repeat("é", 2100)
	require.NoError(t, n.Mismatch(t.Context(), m))
	require.Contains(t, contents[0], m.Title)
	require.Contains(t, contents[0], m.Server.Name)
	require.Contains(t, contents[0], strings.Repeat("😀", 100))
	require.Contains(t, contents[0], strings.Repeat("é", 100))
	require.NotContains(t, contents[0], m.Expected)
	require.NotContains(t, contents[0], m.Seen)
	m.TitleKey = "oversized"
	m.Title, m.Server.Name = strings.Repeat("😀", 3000), strings.Repeat("server", 1000)
	require.NoError(t, n.Mismatch(t.Context(), m))
	require.NotContains(t, contents[1], "é", "an oversized header leaves no room for details")
	require.NoError(t, n.Down(t.Context(), m.Server, "outage"))
	require.NoError(t, n.Recovered(t.Context(), m.Server, "outage"))
	require.NoError(t, n.FirstRun(t.Context(), Summary{Server: m.Server}))
	pass := passMismatches(11, "b")
	for i := range pass {
		pass[i].Title = m.Title
		pass[i].Server.Name = m.Server.Name
	}
	require.NoError(t, n.Mismatches(t.Context(), pass))
	require.Len(t, contents, 6)
}

func TestCallerCancellationReleasesInFlightIdentity(t *testing.T) {
	posts := 0
	n := testNotifier(t, func(w http.ResponseWriter, _ *http.Request) { posts++; w.WriteHeader(http.StatusNoContent) })
	ctx, cancel := context.WithCancel(t.Context())
	transport := n.transport
	n.transport = testTransport(func(r *http.Request) (*http.Response, error) {
		cancel()
		select {
		case <-r.Context().Done():
			return nil, r.Context().Err()
		case <-time.After(5 * time.Second):
			t.Error("the POST ignored its caller's cancellation")
			return nil, errors.New("POST outlived its caller")
		}
	})
	require.ErrorIs(t, n.Down(ctx, MediaServer{ID: "a", Name: "A"}, "outage"), ErrDelivery)
	n.transport = transport
	require.NoError(t, n.Down(t.Context(), MediaServer{ID: "a", Name: "A"}, "outage"))
	require.Equal(t, 1, posts, "the cancelled report must not suppress the next one")
}
