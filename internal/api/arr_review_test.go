// SPDX-License-Identifier: GPL-2.0-or-later

package api_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/api"
	"github.com/curatebrr/curatebrr/internal/arr"
	"github.com/curatebrr/curatebrr/internal/auth"
	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
	"github.com/curatebrr/curatebrr/internal/store/storetest"
)

func TestWebhookSaturationDoesNotConsumeSignInSlots(t *testing.T) {
	db, err := storetest.Open(t.Context(), filepath.Join(t.TempDir(), "auth.db"))
	require.NoError(t, err)
	defer func() { require.NoError(t, db.Close()) }()
	entered, release := make(chan struct{}, 3), make(chan struct{})
	router, err := api.NewRouter(auth.New(db, false), nil, api.WithArrWebhooks(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		entered <- struct{}{}
		<-release
		w.WriteHeader(http.StatusNoContent)
	})))
	require.NoError(t, err)
	var workers sync.WaitGroup
	defer func() { close(release); workers.Wait() }()
	for range 2 {
		workers.Add(1)
		go func() {
			defer workers.Done()
			router.ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/webhooks/arr/connection", nil))
		}()
		select {
		case <-entered:
		case <-time.After(5 * time.Second):
			t.Fatal("webhook verification did not start")
		}
	}
	// A cancelled waiter must leave both webhook slots available for reuse.
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	excess := make(chan *httptest.ResponseRecorder, 1)
	workers.Add(1)
	go func() {
		defer workers.Done()
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequestWithContext(ctx, http.MethodPost, "/webhooks/arr/connection", nil))
		excess <- w
	}()
	select {
	case w := <-excess:
		t.Fatalf("webhook returned %d before its context was cancelled", w.Code)
	case <-entered:
		t.Fatal("a third webhook exceeded the two-slot pool")
	case <-time.After(100 * time.Millisecond):
	}
	cancel()
	select {
	case w := <-excess:
		require.Equal(t, http.StatusServiceUnavailable, w.Code)
	case <-time.After(5 * time.Second):
		t.Fatal("cancelled webhook did not stop waiting")
	}
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/auth/sign-in", strings.NewReader(`{"username":"owner","password":"password1234"}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	require.Equal(t, http.StatusUnauthorized, w.Code, "sign-in must acquire password work even with a saturated webhook pool: %s", w.Body.String())
	// Release the original requests, then hold two replacements simultaneously.
	for range 2 {
		release <- struct{}{}
	}
	for range 2 {
		workers.Add(1)
		go func() {
			defer workers.Done()
			router.ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/webhooks/arr/connection", nil))
		}()
		select {
		case <-entered:
		case <-time.After(5 * time.Second):
			t.Fatal("cancelled waiter leaked a webhook slot")
		}
	}
}

func TestConcurrentAuthenticatedWebhooksWaitForSlots(t *testing.T) {
	db, err := storetest.Open(t.Context(), filepath.Join(t.TempDir(), "arr.db"))
	require.NoError(t, err)
	defer func() { require.NoError(t, db.Close()) }()
	c, err := db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Requests: true, Refreshes: true}, Kind: "radarr", URL: "http://arr.invalid",
		Webhook: &store.WebhookCredentials{Username: "webhook", PasswordHash: auth.HashPassword("webhook-password")}}, "key")
	require.NoError(t, err)
	poller := arr.New(db, zerolog.Nop(), nil)
	for _, id := range []string{c.ID, "unknown"} {
		t.Run(id, func(t *testing.T) {
			entered, release := make(chan struct{}, 6), make(chan struct{})
			router, err := api.NewRouter(auth.New(db, false), nil, api.WithArrWebhooks(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				entered <- struct{}{}
				<-release
				poller.Webhook(w, r)
			})))
			require.NoError(t, err)
			var workers sync.WaitGroup
			var once sync.Once
			unblock := func() { once.Do(func() { close(release) }) }
			defer func() { unblock(); workers.Wait() }()
			responses := make(chan *httptest.ResponseRecorder, 6)
			send := func() {
				workers.Add(1)
				go func() {
					defer workers.Done()
					req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/webhooks/arr/"+id, strings.NewReader(`{"eventType":"Test"}`))
					req.SetBasicAuth("webhook", "webhook-password")
					w := httptest.NewRecorder()
					router.ServeHTTP(w, req)
					responses <- w
				}()
			}
			for range 2 {
				send()
				select {
				case <-entered:
				case <-time.After(5 * time.Second):
					t.Fatal("webhook did not acquire a slot")
				}
			}
			for range 4 {
				send()
			}
			select {
			case w := <-responses:
				t.Fatalf("webhook returned %d while both slots were held", w.Code)
			case <-entered:
				t.Fatal("a third webhook exceeded the two-slot pool")
			case <-time.After(100 * time.Millisecond):
			}
			unblock()
			status := http.StatusNoContent
			if id == "unknown" {
				status = http.StatusUnauthorized
			}
			for range 6 {
				select {
				case w := <-responses:
					require.Equal(t, status, w.Code, w.Body.String())
				case <-time.After(5 * time.Second):
					t.Fatal("queued webhook did not complete")
				}
			}
		})
	}
}
