// SPDX-License-Identifier: GPL-2.0-or-later

package auth_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/auth"
	"github.com/curatebrr/curatebrr/internal/store"
)

const (
	requestersPath  = "/api/auth/requesters"
	guestSignIn     = `{"username":"guest","password":"guest passphrase"}`
	newRequester    = `{"username":" guest ","password":"guest passphrase","enabled":true,"movies":true,"autoTV":true}`
	guestStatus     = `{"authenticated":true,"setupRequired":false,"requester":{"username":"guest","movies":true,"tv":false}}`
	anonymousStatus = `{"authenticated":false,"setupRequired":false}`
)

func householdRouter(db *store.Store) http.Handler {
	a := auth.New(db, false)
	r := chi.NewRouter()
	r.Use(a.Middleware)
	r.Mount("/auth", a.PublicRoutes())
	r.Mount("/api/auth", a.RequireOwner(a.ProtectedRoutes()))
	r.Route("/api/household", func(r chi.Router) {
		r.Use(a.RequireRequester)
		r.Post("/sign-out", a.RequesterSignOut)
		r.Get("/identity", func(w http.ResponseWriter, r *http.Request) {
			if auth.IsOwner(r.Context()) {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			_, _ = w.Write([]byte(auth.CurrentUserID(r.Context())))
		})
	})
	return r
}

func TestOwnerManagesRequesterWithoutExposingSecrets(t *testing.T) {
	db := database(t)
	r := householdRouter(db)
	owner := setup(t, r)
	list := func() string {
		w := request(t, r, http.MethodGet, requestersPath, "", owner, "")
		require.Equal(t, http.StatusOK, w.Code)
		return w.Body.String()
	}
	require.JSONEq(t, "[]", list())
	for _, body := range []string{
		`{"username":"guest","password":"short"}`,
		`{"username":"guest","password":"guest passphrase","role":"owner"}`,
	} {
		require.Equal(t, http.StatusBadRequest, request(t, r, http.MethodPost, requestersPath, body, owner, "").Code)
	}
	created := request(t, r, http.MethodPost, requestersPath, newRequester, owner, "")
	require.Equal(t, http.StatusCreated, created.Code)
	require.Empty(t, created.Result().Cookies())
	user, err := db.UserByUsername(t.Context(), "guest")
	require.NoError(t, err)
	require.Equal(t, store.RoleRequester, user.Role)
	require.Contains(t, user.PasswordHash, "$argon2id$")
	want := `{"id":"` + user.ID + `","username":"guest","enabled":true,"movies":true,"tv":false,"autoMovies":false,"autoTV":true}`
	require.JSONEq(t, want, created.Body.String())
	require.JSONEq(t, "["+want+"]", list())
	require.Equal(t, http.StatusConflict, request(t, r, http.MethodPost, requestersPath, newRequester, owner, "").Code)

	path := requestersPath + "/" + user.ID
	for _, body := range []string{`{"role":"owner"}`, `{"password":"replacement password"}`, `{"username":"owner"}`, "null"} {
		require.Equal(t, http.StatusBadRequest, request(t, r, http.MethodPut, path, body, owner, "").Code)
	}
	ownerUser, err := db.UserByUsername(t.Context(), "owner")
	require.NoError(t, err)
	require.Equal(t, http.StatusNotFound, request(t, r, http.MethodPut, requestersPath+"/"+ownerUser.ID, `{"enabled":false}`, owner, "").Code)

	signIn := request(t, r, http.MethodPost, "/auth/sign-in", guestSignIn, nil, "")
	require.Equal(t, http.StatusOK, signIn.Code)
	require.JSONEq(t, `{"username":"guest"}`, signIn.Body.String())
	cookie := signIn.Result().Cookies()[0]
	require.JSONEq(t, guestStatus, request(t, r, http.MethodGet, "/auth/status", "", cookie, "").Body.String())
	updated := request(t, r, http.MethodPut, path, `{"enabled":true,"tv":true,"autoTV":true}`, owner, "")
	require.Equal(t, http.StatusOK, updated.Code)
	want = `{"id":"` + user.ID + `","username":"guest","enabled":true,"movies":false,"tv":true,"autoMovies":false,"autoTV":true}`
	require.JSONEq(t, want, updated.Body.String())
	require.JSONEq(t, "["+want+"]", list())
	require.JSONEq(t, `{"authenticated":true,"setupRequired":false,"requester":{"username":"guest","movies":false,"tv":true}}`,
		request(t, r, http.MethodGet, "/auth/status", "", cookie, "").Body.String())
}

func TestRequesterAccessAndRevocation(t *testing.T) {
	db := database(t)
	r := householdRouter(db)
	owner := setup(t, r)
	require.Equal(t, http.StatusCreated, request(t, r, http.MethodPost, requestersPath, newRequester, owner, "").Code)
	guest, err := db.UserByUsername(t.Context(), "guest")
	require.NoError(t, err)
	keyResponse := request(t, r, http.MethodPost, "/api/auth/api-key", "", owner, "")
	var payload struct {
		Key string `json:"key"`
	}
	require.NoError(t, json.Unmarshal(keyResponse.Body.Bytes(), &payload))
	require.NotEmpty(t, payload.Key)
	const identity = "/api/household/identity"
	const signOut = "/api/household/sign-out"
	login := func() *httptest.ResponseRecorder {
		return request(t, r, http.MethodPost, "/auth/sign-in", guestSignIn, nil, "")
	}
	signedIn := login()
	require.Equal(t, http.StatusOK, signedIn.Code)
	cookie := signedIn.Result().Cookies()[0]
	require.Equal(t, guest.ID, request(t, r, http.MethodGet, identity, "", cookie, "").Body.String())
	require.Equal(t, http.StatusUnauthorized, request(t, r, http.MethodGet, identity, "", nil, "").Code)
	require.Equal(t, http.StatusForbidden, request(t, r, http.MethodGet, identity, "", owner, "").Code)
	for _, browser := range []*http.Cookie{nil, cookie} {
		require.Equal(t, http.StatusForbidden, request(t, r, http.MethodGet, identity, "", browser, payload.Key).Code)
	}
	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, requestersPath}, {http.MethodPost, "/api/auth/api-key"},
		{http.MethodGet, "/api/auth/accounts"}, {http.MethodPut, requestersPath + "/" + guest.ID},
	} {
		require.Equal(t, http.StatusForbidden, request(t, r, tc.method, tc.path, "", cookie, "").Code)
	}
	for _, tc := range []struct{ method, path string }{{http.MethodGet, identity}, {http.MethodPost, signOut}} {
		req := httptest.NewRequestWithContext(t.Context(), tc.method, tc.path, nil)
		req.Header.Set("Origin", "https://attacker.example")
		req.AddCookie(cookie)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		require.Equal(t, http.StatusForbidden, w.Code)
	}
	require.Equal(t, guest.ID, request(t, r, http.MethodGet, identity, "", cookie, "").Body.String())
	require.NoError(t, db.SetRequestPermissions(t.Context(), guest.ID, store.RequestPermissions{}))
	disabled := login()
	require.Equal(t, http.StatusForbidden, disabled.Code)
	require.Empty(t, disabled.Result().Cookies())
	require.NoError(t, db.SetRequestPermissions(t.Context(), guest.ID, guest.Permissions))
	r = householdRouter(db)
	require.JSONEq(t, anonymousStatus, request(t, r, http.MethodGet, "/auth/status", "", cookie, "").Body.String())
	require.Equal(t, http.StatusUnauthorized, request(t, r, http.MethodGet, identity, "", cookie, "").Code)
	signedIn = login()
	require.Equal(t, http.StatusOK, signedIn.Code)
	fresh := signedIn.Result().Cookies()[0]
	require.Equal(t, guest.ID, request(t, r, http.MethodGet, identity, "", fresh, "").Body.String())
	require.Equal(t, http.StatusNoContent, request(t, r, http.MethodPost, signOut, "", fresh, "").Code)
	require.Equal(t, http.StatusUnauthorized, request(t, r, http.MethodGet, identity, "", fresh, "").Code)
}

func TestSwitchingToRequesterDropsPendingPlexSignIn(t *testing.T) {
	h := newAccounts(t)
	require.Equal(t, http.StatusOK, h.link(t, "plex").Code)
	require.Equal(t, http.StatusCreated, request(t, h.router, http.MethodPost, requestersPath, newRequester, h.owner, "").Code)
	start := request(t, h.router, http.MethodPost, "/auth/sign-in/plex", "", h.owner, "")
	require.Equal(t, http.StatusCreated, start.Code)
	switched := request(t, h.router, http.MethodPost, "/auth/sign-in", guestSignIn, cookieOf(start, h.owner), "")
	require.Equal(t, http.StatusOK, switched.Code)
	guest := switched.Result().Cookies()[0]
	require.NotEqual(t, h.owner.Value, guest.Value)
	require.JSONEq(t, anonymousStatus, request(t, h.router, http.MethodGet, "/auth/status", "", h.owner, "").Body.String())
	require.Equal(t, http.StatusNotFound, request(t, h.router, http.MethodPost, "/auth/sign-in/plex/poll", "", guest, "").Code)
	require.JSONEq(t, guestStatus, request(t, h.router, http.MethodGet, "/auth/status", "", guest, "").Body.String())
	back := request(t, h.router, http.MethodPost, "/auth/sign-in", credentials, guest, "")
	require.Equal(t, http.StatusOK, back.Code)
	require.JSONEq(t, anonymousStatus, request(t, h.router, http.MethodGet, "/auth/status", "", guest, "").Body.String())
	requireOwnerResponse(t, `{"authenticated":true,"setupRequired":false}`, request(t, h.router, http.MethodGet, "/auth/status", "", back.Result().Cookies()[0], "").Body.String())
}

func TestPlexCannotSignInAsRequester(t *testing.T) {
	h := newAccounts(t)
	id, err := h.db.CreateRequester(t.Context(), "guest", "fixture", store.RequestPermissions{Enabled: true})
	require.NoError(t, err)
	guest, err := h.db.UserByID(t.Context(), id)
	require.NoError(t, err)
	require.NoError(t, h.db.LinkAccount(t.Context(), guest, store.LinkedAccount{Kind: "plex", AccountID: h.upstream.plexAccount, Name: "guest"}))
	poll := h.signIn(t, "plex")
	require.Equal(t, http.StatusForbidden, poll.Code)
	require.JSONEq(t, anonymousStatus, request(t, h.router, http.MethodGet, "/auth/status", "", cookieOf(poll, nil), "").Body.String())
}
