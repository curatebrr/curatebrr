// SPDX-License-Identifier: GPL-2.0-or-later

package auth

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/store/storetest"
)

func securityService(t *testing.T) (*service, http.Handler) {
	t.Helper()
	db, err := storetest.Open(t.Context(), filepath.Join(t.TempDir(), "auth.db"))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	s := New(db, false).(*service)
	r := chi.NewRouter()
	r.Use(s.Middleware)
	r.Mount("/auth", s.PublicRoutes())
	return s, r
}

func credentialsRequest(t *testing.T, handler http.Handler, path, body string, chunked bool) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, path, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	if chunked {
		r.ContentLength = -1
		r.TransferEncoding = []string{"chunked"}
	}
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	return w
}

func TestSignInVerifiesUnknownUsernameAndWrongPassword(t *testing.T) {
	s, handler := securityService(t)
	hash := hashPassword("correct password")
	_, err := s.db.CreateOwner(t.Context(), "owner-id", "owner", hash)
	require.NoError(t, err)

	var verifiedHashes []string
	s.verifyPassword = func(password, encoded string) bool {
		require.Equal(t, "wrong password", password)
		verifiedHashes = append(verifiedHashes, encoded)
		return verifyPassword(password, encoded)
	}
	responses := make([]*httptest.ResponseRecorder, 0, 2)
	for _, username := range []string{"owner", "unknown"} {
		w := credentialsRequest(t, handler, "/auth/sign-in",
			`{"username":"`+username+`","password":"wrong password"}`, false)
		require.Equal(t, http.StatusUnauthorized, w.Code)
		require.Equal(t, "no-store", w.Header().Get("Cache-Control"))
		require.Empty(t, w.Result().Cookies())
		responses = append(responses, w)
	}
	require.Equal(t, []string{hash, s.dummyPasswordHash}, verifiedHashes, "each sign-in does one verification, the unknown one against the dummy")
	require.Equal(t, responses[0].Body.String(), responses[1].Body.String(), "the response must not reveal which usernames exist")
}

func TestSignInDiscardsDummyVerificationResult(t *testing.T) {
	s, handler := securityService(t)
	calls := 0
	s.verifyPassword = func(_, encoded string) bool {
		calls++
		require.Equal(t, s.dummyPasswordHash, encoded)
		return true
	}
	w := credentialsRequest(t, handler, "/auth/sign-in", `{"username":"unknown","password":"password"}`, false)
	require.Equal(t, 1, calls)
	require.Equal(t, http.StatusUnauthorized, w.Code)
	require.JSONEq(t, `{"error":"Invalid username or password"}`, w.Body.String())
	require.Empty(t, w.Result().Cookies())
}

func TestCredentialBodyLimitBeforePasswordWork(t *testing.T) {
	const limit = 16 * 1024
	valid := `{"username":"owner","password":"password1234"}`
	atLimit := valid + strings.Repeat(" ", limit-len(valid))
	for _, path := range []string{"/auth/setup", "/auth/sign-in"} {
		for _, tc := range []struct {
			name    string
			body    string
			chunked bool
			allowed bool
		}{
			{name: "at limit", body: atLimit, allowed: true},
			{name: "one byte over", body: atLimit + " "},
			{name: "chunked trailing whitespace", body: atLimit + " ", chunked: true},
			{name: "oversized password", body: `{"username":"owner","password":"` + strings.Repeat("x", limit) + `"}`},
			{name: "chunked oversized password", body: `{"username":"owner","password":"` + strings.Repeat("x", limit) + `"}`, chunked: true},
		} {
			t.Run(path+"/"+tc.name, func(t *testing.T) {
				s, handler := securityService(t)
				if path == "/auth/sign-in" {
					_, err := s.db.CreateOwner(t.Context(), "owner-id", "owner", s.dummyPasswordHash)
					require.NoError(t, err)
				}
				hashCalls, verifyCalls := 0, 0
				s.hashPassword = func(string) string {
					hashCalls++
					return s.dummyPasswordHash
				}
				s.verifyPassword = func(string, string) bool {
					verifyCalls++
					return false
				}
				w := credentialsRequest(t, handler, path, tc.body, tc.chunked)
				require.Equal(t, "no-store", w.Header().Get("Cache-Control"))
				if tc.allowed {
					if path == "/auth/setup" {
						require.Equal(t, http.StatusCreated, w.Code)
						require.Equal(t, 1, hashCalls)
						require.Zero(t, verifyCalls)
					} else {
						require.Equal(t, http.StatusUnauthorized, w.Code)
						require.Zero(t, hashCalls)
						require.Equal(t, 1, verifyCalls)
					}
					return
				}
				require.Contains(t, []int{http.StatusBadRequest, http.StatusRequestEntityTooLarge}, w.Code)
				require.Zero(t, hashCalls, "oversized credentials must not be hashed")
				require.Zero(t, verifyCalls, "oversized credentials must not be verified")
				require.Empty(t, w.Result().Cookies())
			})
		}
	}
}

func TestRequesterCookieCannotGainOwnerAccess(t *testing.T) {
	s, handler := securityService(t)
	owner, err := s.db.CreateOwner(t.Context(), "owner", "owner", "fixture")
	require.NoError(t, err)
	issue := s.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.sessions.Put(r.Context(), "userID", owner.ID)
		s.sessions.Put(r.Context(), requesterEpochKey, int64(0))
		w.WriteHeader(http.StatusNoContent)
	}))
	w := httptest.NewRecorder()
	issue.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil))
	cookie := w.Result().Cookies()[0]
	status := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/auth/status", nil)
	status.AddCookie(cookie)
	w = httptest.NewRecorder()
	handler.ServeHTTP(w, status)
	require.JSONEq(t, `{"authenticated":false,"setupRequired":false}`, w.Body.String())

	protected := s.Middleware(s.RequireOwner(s.ProtectedRoutes()))
	me := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/me", nil)
	me.AddCookie(cookie)
	w = httptest.NewRecorder()
	protected.ServeHTTP(w, me)
	require.Equal(t, http.StatusUnauthorized, w.Code)
}
