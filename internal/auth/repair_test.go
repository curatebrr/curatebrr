// SPDX-License-Identifier: GPL-2.0-or-later

package auth

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/config"
)

func TestCredentialWorkConcurrencyBound(t *testing.T) {
	// Setup, sign-in and PasswordWork share one pool: each holds a slot in two
	// rows and is the refused third request in one.
	for _, paths := range [][3]string{
		{"/auth/sign-in", "/auth/setup", "/webhooks/arr/connection"},
		{"/auth/setup", "/webhooks/arr/connection", "/auth/sign-in"},
		{"/webhooks/arr/connection", "/auth/sign-in", "/auth/setup"},
	} {
		t.Run(strings.Join(paths[:], ","), func(t *testing.T) {
			s, _ := securityService(t)
			entered := make(chan struct{}, 3)
			release := make(chan struct{})
			var calls atomic.Int32
			block := func() {
				calls.Add(1)
				entered <- struct{}{}
				<-release
			}
			s.hashPassword = func(string) string { block(); return s.dummyPasswordHash }
			s.verifyPassword = func(string, string) bool { block(); return false }
			// Exercise the local password-work middleware with real sign-in
			// routing. Webhook pool isolation is covered by the API router tests.
			router := chi.NewRouter()
			router.Use(s.Middleware)
			router.Mount("/auth", s.PublicRoutes())
			router.Method(http.MethodPost, "/webhooks/arr/connection", s.PasswordWork(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				s.verifyPassword("supplied", s.dummyPasswordHash)
				w.WriteHeader(http.StatusNoContent)
			})))
			handler := router
			var workers sync.WaitGroup
			defer func() { close(release); workers.Wait() }()
			start := func(path string) <-chan *httptest.ResponseRecorder {
				r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, path,
					strings.NewReader(`{"username":"owner","password":"password1234"}`))
				r.Header.Set("Content-Type", "application/json")
				done := make(chan *httptest.ResponseRecorder, 1)
				workers.Add(1)
				go func() {
					defer workers.Done()
					w := httptest.NewRecorder()
					handler.ServeHTTP(w, r)
					done <- w
				}()
				return done
			}
			for _, path := range paths[:2] {
				start(path)
				select {
				case <-entered:
				case <-time.After(time.Second):
					t.Fatal("credential work did not start")
				}
			}
			select {
			case w := <-start(paths[2]):
				require.Equal(t, http.StatusTooManyRequests, w.Code)
				require.Equal(t, "no-store", w.Header().Get("Cache-Control"))
				require.Empty(t, w.Result().Cookies())
			case <-time.After(time.Second):
				t.Error("third request queued instead of returning 429 while two credential operations were blocked")
			}
			require.Equal(t, int32(2), calls.Load(), "only two requests may enter password work")
		})
	}
}

func TestPublicURLOriginBehindHTTPSProxy(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "config.toml"),
		[]byte("publicURL = 'https://curatebrr.example'\nsecureCookie = false\n"), 0o600))
	cfg, err := config.Load(dir)
	require.NoError(t, err)
	require.False(t, cfg.SecureCookie)
	s, _ := securityService(t)
	a := New(s.db, cfg.SecureCookie, WithPublicURL(cfg.PublicURL))
	router := chi.NewRouter()
	router.Use(a.Middleware)
	router.Mount("/auth", a.PublicRoutes())
	for _, tc := range []struct {
		origin string
		status int
	}{
		{"https://attacker.example", http.StatusForbidden},
		{"http://curatebrr.example", http.StatusForbidden},
		{"https://curatebrr.example", http.StatusCreated},
	} {
		t.Run(tc.origin, func(t *testing.T) {
			r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "http://internal:7477/auth/setup",
				strings.NewReader(`{"username":"owner","password":"password1234"}`))
			r.Header.Set("Content-Type", "application/json")
			r.Header.Set("Origin", tc.origin)
			w := httptest.NewRecorder()
			router.ServeHTTP(w, r)
			require.Equal(t, tc.status, w.Code, w.Body.String())
		})
	}
}

func TestSetupMinimumPasswordLength(t *testing.T) {
	// Length counts characters, not bytes: eleven three-byte runes are too short.
	for _, test := range []struct {
		password string
		accepted bool
	}{
		{strings.Repeat("x", 11), false},
		{strings.Repeat("界", 11), false},
		{strings.Repeat("x", 12), true},
	} {
		t.Run(test.password, func(t *testing.T) {
			s, handler := securityService(t)
			calls := 0
			s.hashPassword = func(password string) string { calls++; return hashPassword(password) }
			w := credentialsRequest(t, handler, "/auth/setup", fmt.Sprintf(`{"username":"owner","password":%q}`, test.password), false)
			if test.accepted {
				require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
				require.Equal(t, 1, calls)
				return
			}
			require.Equal(t, http.StatusBadRequest, w.Code)
			require.Zero(t, calls, "a short password is refused before any argon2id work")
			require.Empty(t, w.Result().Cookies())
			status := httptest.NewRecorder()
			handler.ServeHTTP(status, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/auth/status", nil))
			require.JSONEq(t, `{"setupRequired":true,"authenticated":false}`, status.Body.String())
		})
	}
}
