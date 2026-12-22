// SPDX-License-Identifier: GPL-2.0-or-later

package auth_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/auth"
	"github.com/curatebrr/curatebrr/internal/store"
	"github.com/curatebrr/curatebrr/internal/store/storetest"
)

const credentials = `{"username":"owner","password":"correct horse battery staple"}`

func TestCredentialsPersistOnlyAsHashes(t *testing.T) {
	hashes := make([]string, 0, 2)
	for range 2 {
		db := database(t)
		r := router(db, false)
		cookie := setup(t, r)
		user, err := db.UserByUsername(t.Context(), "owner")
		require.NoError(t, err)
		require.True(t, strings.HasPrefix(user.PasswordHash, "$argon2id$v=19$m=65536,t=3,p=2$"), "argon2id at qui's cost")
		hashes = append(hashes, user.PasswordHash)

		response := request(t, r, http.MethodPost, "/api/auth/api-key", "", cookie, "")
		require.Equal(t, http.StatusOK, response.Code)
		var payload struct {
			Key string `json:"key"`
		}
		require.NoError(t, json.Unmarshal(response.Body.Bytes(), &payload))
		_, err = db.UserByAPIKeyHash(t.Context(), payload.Key)
		require.ErrorIs(t, err, store.ErrUserNotFound, "the raw API key is never stored")
	}
	require.NotEqual(t, hashes[0], hashes[1], "identical passwords must have independent salts")
}

func router(s *store.Store, secure bool) http.Handler {
	a := auth.New(s, secure)
	r := chi.NewRouter()
	r.Use(a.Middleware)
	r.Mount("/auth", a.PublicRoutes())
	r.Route("/api", func(r chi.Router) {
		r.Use(a.RequireOwner)
		r.Mount("/auth", a.ProtectedRoutes())
	})
	return r
}

func database(t *testing.T) *store.Store {
	t.Helper()
	s, err := storetest.Open(t.Context(), filepath.Join(t.TempDir(), "auth.db"))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, s.Close()) })
	return s
}

func request(t *testing.T, r http.Handler, method, path, body string, cookie *http.Cookie, key string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), method, path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if cookie != nil {
		req.AddCookie(cookie)
	}
	if key != "" {
		req.Header.Set("X-API-Key", key)
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func setup(t *testing.T, r http.Handler) *http.Cookie {
	t.Helper()
	w := request(t, r, http.MethodPost, "/auth/setup", credentials, nil, "")
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	require.Len(t, w.Result().Cookies(), 1)
	return w.Result().Cookies()[0]
}

func TestFirstRunSignInAndSignOut(t *testing.T) {
	r := router(database(t), false)
	w := request(t, r, http.MethodGet, "/auth/status", "", nil, "")
	require.JSONEq(t, `{"setupRequired":true,"authenticated":false}`, w.Body.String())
	cookie := setup(t, r)
	require.True(t, cookie.HttpOnly)
	require.Equal(t, http.SameSiteLaxMode, cookie.SameSite)
	require.False(t, cookie.Secure)
	w = request(t, r, http.MethodPost, "/auth/setup", credentials, nil, "")
	require.Equal(t, http.StatusConflict, w.Code)
	w = request(t, r, http.MethodPost, "/auth/sign-in", `{"username":"owner","password":"wrong password"}`, nil, "")
	require.Equal(t, http.StatusUnauthorized, w.Code)
	w = request(t, r, http.MethodPost, "/auth/sign-in", `{"username":"unknown","password":"wrong password"}`, nil, "")
	require.Equal(t, http.StatusUnauthorized, w.Code)
	w = request(t, r, http.MethodGet, "/api/auth/me", "", cookie, "")
	require.Equal(t, http.StatusOK, w.Code)
	requireOwnerResponse(t, `{"username":"owner","apiKeySet":false}`, w.Body.String())
	w = request(t, r, http.MethodPost, "/api/auth/sign-out", "", cookie, "")
	require.Equal(t, http.StatusNoContent, w.Code)
	w = request(t, r, http.MethodGet, "/api/auth/me", "", cookie, "")
	require.Equal(t, http.StatusUnauthorized, w.Code)
	w = request(t, r, http.MethodPost, "/auth/sign-in", credentials, nil, "")
	require.Equal(t, http.StatusOK, w.Code)
	renewed := w.Result().Cookies()[0]
	require.NotEqual(t, cookie.Value, renewed.Value)
	w = request(t, r, http.MethodPost, "/auth/sign-in", credentials, renewed, "")
	require.Equal(t, http.StatusOK, w.Code)
	require.NotEqual(t, renewed.Value, w.Result().Cookies()[0].Value)
	w = request(t, r, http.MethodGet, "/api/auth/me", "", renewed, "")
	require.Equal(t, http.StatusUnauthorized, w.Code)
}

func TestSignInSucceedsAfterRepeatedFailures(t *testing.T) {
	r := router(database(t), false)
	setup(t, r)
	for attempt := 1; attempt <= 6; attempt++ {
		w := request(t, r, http.MethodPost, "/auth/sign-in", `{"username":"owner","password":"wrong password"}`, nil, "")
		require.Equal(t, http.StatusUnauthorized, w.Code, "failed attempt %d", attempt)
		require.Empty(t, w.Result().Cookies())
	}
	w := request(t, r, http.MethodPost, "/auth/sign-in", credentials, nil, "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.Len(t, w.Result().Cookies(), 1)
	cookie := w.Result().Cookies()[0]
	w = request(t, r, http.MethodGet, "/api/auth/me", "", cookie, "")
	require.Equal(t, http.StatusOK, w.Code)
	requireOwnerResponse(t, `{"username":"owner","apiKeySet":false}`, w.Body.String())
}

func TestOnlyOneConcurrentOwnerCreationSucceeds(t *testing.T) {
	r := router(database(t), false)
	var group sync.WaitGroup
	statuses := make(chan int, 2)
	for range 2 {
		group.Go(func() {
			w := request(t, r, http.MethodPost, "/auth/setup", credentials, nil, "")
			statuses <- w.Code
		})
	}
	group.Wait()
	close(statuses)
	var got []int
	for status := range statuses {
		got = append(got, status)
	}
	require.ElementsMatch(t, []int{http.StatusCreated, http.StatusConflict}, got)
}

func TestAPIKeyRotationAndRestartPersistence(t *testing.T) {
	path := filepath.Join(t.TempDir(), "auth.db")
	s, err := storetest.Open(t.Context(), path)
	require.NoError(t, err)
	r := router(s, false)
	cookie := setup(t, r)
	generate := func(key string) string {
		w := request(t, r, http.MethodPost, "/api/auth/api-key", "", cookie, key)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		require.Equal(t, "no-store", w.Header().Get("Cache-Control"))
		var payload struct {
			Key string `json:"key"`
		}
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &payload))
		require.NotEmpty(t, payload.Key)
		return payload.Key
	}
	first := generate("")
	w := request(t, r, http.MethodGet, "/api/auth/me", "", nil, first)
	require.Equal(t, http.StatusOK, w.Code)
	requireOwnerResponse(t, `{"username":"owner","apiKeySet":true}`, w.Body.String())
	w = request(t, r, http.MethodGet, "/api/auth/me", "", nil, "invalid")
	require.Equal(t, http.StatusUnauthorized, w.Code)
	second := generate("")
	require.NotEqual(t, first, second)
	w = request(t, r, http.MethodGet, "/api/auth/me", "", nil, first)
	require.Equal(t, http.StatusUnauthorized, w.Code)
	require.NoError(t, s.Close())
	s, err = storetest.Open(t.Context(), path)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, s.Close()) })
	r = router(s, false)
	for _, tc := range []struct {
		cookie *http.Cookie
		key    string
	}{{cookie: cookie}, {key: second}} {
		w = request(t, r, http.MethodGet, "/api/auth/me", "", tc.cookie, tc.key)
		require.Equal(t, http.StatusOK, w.Code)
		requireOwnerResponse(t, `{"username":"owner","apiKeySet":true}`, w.Body.String())
		require.NotContains(t, w.Body.String(), second)
	}
	w = request(t, r, http.MethodGet, "/api/auth/api-key", "", cookie, "")
	require.Equal(t, http.StatusMethodNotAllowed, w.Code)
	w = request(t, r, http.MethodPost, "/auth/setup", credentials, nil, "")
	require.Equal(t, http.StatusConflict, w.Code)
}

func TestSecureCookieAndCrossOriginCredentials(t *testing.T) {
	r := router(database(t), true)
	cookie := setup(t, r)
	require.True(t, cookie.Secure)
	unauthenticated := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/auth/api-key", nil)
	unauthenticated.Header.Set("Origin", "https://attacker.example")
	unauthenticatedResponse := httptest.NewRecorder()
	r.ServeHTTP(unauthenticatedResponse, unauthenticated)
	require.Equal(t, http.StatusUnauthorized, unauthenticatedResponse.Code)
	for _, path := range []string{"/auth/setup", "/auth/sign-in", "/api/auth/api-key", "/api/auth/sign-out"} {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, path, strings.NewReader(credentials))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", "https://attacker.example")
		req.AddCookie(cookie)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		require.Equal(t, http.StatusForbidden, w.Code, path)
	}
}

func TestCredentialRequestsRequireJSONAndNonemptyValues(t *testing.T) {
	r := router(database(t), false)
	for _, body := range []string{
		`{`, `{"username":" ","password":"test"}`, `{"username":"owner","password":""}`,
		`{"username":"owner","password":"test","ignored":"field"}`, credentials + `{}`,
	} {
		w := request(t, r, http.MethodPost, "/auth/setup", body, nil, "")
		require.Equal(t, http.StatusBadRequest, w.Code)
	}
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/auth/setup", strings.NewReader(credentials))
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusUnsupportedMediaType, w.Code)
	setup(t, r)
}

func requireOwnerResponse(t *testing.T, want, body string) {
	t.Helper()
	var response map[string]json.RawMessage
	require.NoError(t, json.Unmarshal([]byte(body), &response))
	var view store.GroupView
	require.NoError(t, json.Unmarshal(response["groups"], &view))
	require.True(t, view.Active)
	require.NotEmpty(t, view.Version)
	delete(response, "groups")
	remaining, err := json.Marshal(response)
	require.NoError(t, err)
	require.JSONEq(t, want, string(remaining))
}
