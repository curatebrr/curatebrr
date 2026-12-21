// SPDX-License-Identifier: GPL-2.0-or-later

package auth_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/store"
)

const (
	embyLink   = myProfiles + "/emby"
	embyLogin  = "/auth/sign-in/emby"
	noProfiles = `{"items":[]}`
	homeConfig = `{"label":"Home","allowHTTP":false}`
)

func embyBody(selector string) string {
	return `{"provider":"` + selector + `","username":"guest","password":"` + nativePass + `"}`
}

func TestProfileProviderChoices(t *testing.T) {
	u := newProfileUpstream(t)
	h := newProfileHarness(t, u)
	get := func(path string, cookie *http.Cookie) string {
		t.Helper()
		w := request(t, h.router, http.MethodGet, path, "", cookie, "")
		require.Equal(t, http.StatusOK, w.Code)
		require.Equal(t, "no-store", w.Header().Get("Cache-Control"))
		return w.Body.String()
	}
	h.connection(t, "emby", cabinBase, "Not offered")
	require.JSONEq(t, noProfiles, get(publicProviders, nil))
	require.JSONEq(t, noProfiles, get(providerSettings, h.owner))
	j := h.enable(t, "jellyfin", "https://jellyfin.test/jellyfin", "Films 1")
	e := h.enable(t, "emby", homeBase, "Home")
	for _, p := range []store.ProfileProvider{j, e} {
		require.NotEmpty(t, p.ID)
		require.NotEqual(t, p.ConnectionID, p.ID)
		require.NotEqual(t, p.ServerID, p.ID)
	}
	require.JSONEq(t, `{"items":[{"connectionId":"`+e.ConnectionID+`","label":"Home","allowHTTP":false},
		{"connectionId":"`+j.ConnectionID+`","label":"Films 1","allowHTTP":false}]}`, get(providerSettings, h.owner))
	public := `{"items":[{"id":"` + e.ID + `","kind":"emby","label":"Home","insecure":false},
		{"id":"` + j.ID + `","kind":"jellyfin","label":"Films 1","insecure":false}]}`
	require.JSONEq(t, public, get(publicProviders, nil))
	guest := h.guest(t)
	require.JSONEq(t, public, get(publicProviders, guest))
	path := providerSettings + "/" + j.ConnectionID
	for _, label := range []string{"", "-test", "home.test", "a/b", "a  b", "a\u200db", "a\u202eb"} {
		w := request(t, h.router, http.MethodPut, path, `{"label":"`+label+`"}`, h.owner, "")
		require.Equal(t, http.StatusBadRequest, w.Code)
	}
	require.Equal(t, http.StatusConflict, request(t, h.router, http.MethodPut, providerSettings+"/"+h.connection(t, "emby", cabinBase, "second").ID, `{"label":"HOME"}`, h.owner, "").Code)
	require.JSONEq(t, public, get(publicProviders, nil))
	key := (&accountsHarness{router: h.router, owner: h.owner}).apiKey(t)
	calls := u.requests
	for _, tc := range []struct{ method, path, body string }{
		{"GET", providerSettings, ""}, {"PUT", path, homeConfig}, {"DELETE", path, ""},
		{"GET", publicProviders, ""}, {"GET", myProfiles, ""}, {"DELETE", myProfiles + "/1", ""},
		{"POST", embyLink, embyBody(e.ID)}, {"POST", embyLogin, embyBody(e.ID)},
	} {
		for _, browser := range []*http.Cookie{nil, h.owner, guest} {
			w := request(t, h.router, tc.method, tc.path, tc.body, browser, key)
			require.Equal(t, http.StatusForbidden, w.Code, "%s %s with key", tc.method, tc.path)
		}
		if strings.HasPrefix(tc.path, providerSettings) {
			require.Equal(t, http.StatusForbidden, request(t, h.router, tc.method, tc.path, tc.body, guest, "").Code)
			require.Equal(t, http.StatusUnauthorized, request(t, h.router, tc.method, tc.path, tc.body, nil, "").Code)
		}
	}
	require.Equal(t, http.StatusUnauthorized, request(t, h.router, http.MethodPost, embyLink, embyBody(e.ID), nil, "").Code)
	require.Equal(t, http.StatusUnauthorized, request(t, h.router, http.MethodGet, myProfiles, "", nil, "").Code)
	for _, selector := range []string{e.ConnectionID, e.ServerID, j.ID, "https://elsewhere.invalid"} {
		w := request(t, h.router, http.MethodPost, embyLink, embyBody(selector), guest, "")
		require.Equal(t, http.StatusConflict, w.Code)
	}
	for _, body := range []string{
		`{"provider":"` + e.ID + `","username":"guest"}`,
		strings.Replace(embyBody(e.ID), nativePass, "", 1),
		strings.Replace(embyBody(e.ID), "guest", " ", 1),
		strings.TrimSuffix(embyBody(e.ID), "}") + `,"url":"https://elsewhere.invalid"}`,
	} {
		require.Equal(t, http.StatusBadRequest, request(t, h.router, http.MethodPost, embyLogin, body, nil, "").Code)
	}
	httpBrowser := strings.TrimSuffix(embyBody(e.ID), "}") + `,"browserHTTP":true}`
	require.Equal(t, http.StatusBadGateway, request(t, h.router, http.MethodPost, embyLogin, httpBrowser, nil, "").Code)
	require.Equal(t, calls, u.requests)
	require.Equal(t, http.StatusNoContent, request(t, h.router, http.MethodDelete, path, "", h.owner, "").Code)
	require.JSONEq(t, `{"items":[{"id":"`+e.ID+`","kind":"emby","label":"Home","insecure":false}]}`, get(publicProviders, nil))
}

func TestProfileHTTPConsent(t *testing.T) {
	for _, tc := range []struct{ name, publicURL, baseURL string }{
		{"browser", "", homeBase},
		{"server", "https://example.com", "http://127.0.0.1/emby"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			u := newProfileUpstream(t)
			h := newProfileHarness(t, u)
			h.publicURL = tc.publicURL
			h.restart(u)
			c := h.connection(t, "emby", tc.baseURL, "Home")
			path := providerSettings + "/" + c.ID
			require.Equal(t, http.StatusBadRequest, request(t, h.router, http.MethodPut, path, homeConfig, h.owner, "").Code)
			require.Zero(t, u.requests)
			w := request(t, h.router, http.MethodPut, path, `{"label":"Home","allowHTTP":true}`, h.owner, "")
			require.Equal(t, http.StatusNoContent, w.Code)
			items, err := h.db.ProfileProviders(t.Context())
			require.NoError(t, err)
			require.Len(t, items, 1)
			id := items[0].ID
			require.JSONEq(t, `{"items":[{"id":"`+id+`","kind":"emby","label":"Home","insecure":true}]}`,
				request(t, h.router, http.MethodGet, publicProviders, "", nil, "").Body.String())
			require.Equal(t, http.StatusNoContent, request(t, h.router, http.MethodPost, embyLink, embyBody(id), h.owner, "").Code)
			require.Equal(t, u.devices, u.logouts)
		})
	}
}

func TestProfileBrowserDowngrade(t *testing.T) {
	u := newProfileUpstream(t)
	h := newProfileHarness(t, u)
	h.publicURL = ""
	h.restart(u)
	c := h.connection(t, "emby", homeBase, "Home")
	w := request(t, h.router, http.MethodPut, "https://example.com"+providerSettings+"/"+c.ID, homeConfig, h.owner, "")
	require.Equal(t, http.StatusNoContent, w.Code)
	items, err := h.db.ProfileProviders(t.Context())
	require.NoError(t, err)
	require.Len(t, items, 1)
	before := u.requests
	require.JSONEq(t, noProfiles, request(t, h.router, http.MethodGet, publicProviders, "", nil, "").Body.String())
	w = request(t, h.router, http.MethodPost, embyLink, embyBody(items[0].ID), h.owner, "")
	require.Equal(t, http.StatusBadGateway, w.Code)
	require.Equal(t, before, u.requests)
}

func (h *profileHarness) emby(t *testing.T, path, selector string, cookie *http.Cookie) *httptest.ResponseRecorder {
	t.Helper()
	w := request(t, h.router, http.MethodPost, path, embyBody(selector), cookie, "")
	require.Equal(t, "no-store", w.Header().Get("Cache-Control"))
	for _, private := range []string{nativePass, deviceToken, "connection-token", "private server error", homeServer, nativeProfile, "home.test"} {
		require.False(t, strings.Contains(w.Body.String(), private) || strings.Contains(h.log.String(), private))
	}
	if w.Code >= http.StatusBadRequest {
		for _, c := range w.Result().Cookies() {
			require.JSONEq(t, anonymousStatus, request(t, h.router, http.MethodGet, "/auth/status", "", c, "").Body.String())
		}
	}
	return w
}

func (h *profileHarness) singleLink(t *testing.T, cookie *http.Cookie, p store.ProfileProvider) string {
	t.Helper()
	w := request(t, h.router, http.MethodGet, myProfiles, "", cookie, "")
	require.Equal(t, http.StatusOK, w.Code)
	require.Equal(t, "no-store", w.Header().Get("Cache-Control"))
	var links struct{ Items []struct{ ID int64 } }
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &links))
	require.Len(t, links.Items, 1)
	require.Positive(t, links.Items[0].ID)
	id := strconv.FormatInt(links.Items[0].ID, 10)
	require.JSONEq(t, `{"items":[{"id":`+id+`,"kind":"emby","label":"`+p.Label+`","name":"Guest","providers":["`+p.ID+`"]}]}`, w.Body.String())
	return myProfiles + "/" + id
}

func TestEmbySignInUsesOnlyExplicitLinks(t *testing.T) {
	u := newProfileUpstream(t)
	u.homeID, u.profileID = strings.ToUpper(homeServer), strings.ToUpper(nativeProfile)
	h := newProfileHarness(t, u)
	home := h.enable(t, "emby", homeBase, "Home")
	cabin := h.enable(t, "emby", cabinBase, "Cabin")
	require.Equal(t, homeServer, home.ServerID)
	require.Equal(t, http.StatusUnauthorized, h.emby(t, embyLogin, home.ID, nil).Code)
	_, err := h.db.UserByUsername(t.Context(), "guest")
	require.ErrorIs(t, err, store.ErrUserNotFound)
	guest := h.guest(t)
	require.Equal(t, http.StatusUnauthorized, h.emby(t, embyLogin, home.ID, nil).Code, "a matching username is insufficient")
	require.Equal(t, http.StatusNoContent, h.emby(t, embyLink, home.ID, h.owner).Code)
	owner, err := h.db.UserByLinkedAccount(t.Context(), "emby", homeServer, nativeProfile)
	require.NoError(t, err)
	require.True(t, owner.IsOwner())
	require.Equal(t, http.StatusConflict, h.emby(t, embyLink, home.ID, guest).Code)
	require.JSONEq(t, noProfiles, request(t, h.router, http.MethodGet, myProfiles, "", guest, "").Body.String())
	require.Equal(t, http.StatusUnauthorized, h.emby(t, embyLogin, cabin.ID, nil).Code, "same profile ID on another server")
	require.Equal(t, http.StatusNoContent, h.emby(t, embyLink, cabin.ID, guest).Code)
	require.Equal(t, []string{"home.test", "home.test", "home.test", "home.test", "cabin.test", "cabin.test"}, u.submitted)
	ownPath := h.singleLink(t, h.owner, home)
	guestPath := h.singleLink(t, guest, cabin)
	require.Equal(t, http.StatusNotFound, request(t, h.router, http.MethodDelete, ownPath, "", guest, "").Code)
	require.Equal(t, http.StatusNotFound, request(t, h.router, http.MethodDelete, guestPath, "", h.owner, "").Code)
	h.restart(u)
	u.profileID = nativeProfile
	signedIn := h.emby(t, embyLogin, home.ID, nil)
	require.Equal(t, http.StatusOK, signedIn.Code)
	require.JSONEq(t, `{"username":"owner"}`, signedIn.Body.String())
	browser := cookieOf(signedIn, nil)
	require.NotNil(t, browser)
	require.NotEqual(t, h.owner.Value, browser.Value)
	require.Equal(t, http.StatusOK, request(t, h.router, http.MethodGet, "/api/auth/me", "", browser, "").Code)
	require.Equal(t, http.StatusNoContent, request(t, h.router, http.MethodDelete, ownPath, "", browser, "").Code)
	require.Equal(t, http.StatusUnauthorized, h.emby(t, embyLogin, home.ID, nil).Code)
	require.Equal(t, http.StatusNoContent, h.emby(t, embyLink, home.ID, guest).Code)
	require.Equal(t, http.StatusNotFound, request(t, h.router, http.MethodDelete, ownPath, "", browser, "").Code)
	require.Equal(t, http.StatusNoContent, request(t, h.router, http.MethodDelete, guestPath, "", guest, "").Code)
	h.singleLink(t, guest, home)
	require.Equal(t, u.devices, u.logouts)
	for _, suffix := range []string{"", "-wal"} {
		data, err := os.ReadFile(h.dbPath + suffix) //nolint:gosec // Both files belong to this test's temporary database.
		if suffix != "" && os.IsNotExist(err) {
			continue
		}
		require.NoError(t, err)
		require.False(t, bytes.Contains(data, []byte(nativePass)) || bytes.Contains(data, []byte(deviceToken)))
	}
}

func TestEmbyRequesterKeepsLocalPermissions(t *testing.T) {
	u := newProfileUpstream(t)
	h := newProfileHarness(t, u)
	p := h.enable(t, "emby", homeBase, "Home")
	guest := h.guest(t)
	user, err := h.db.UserByUsername(t.Context(), "guest")
	require.NoError(t, err)
	require.Equal(t, http.StatusNoContent, h.emby(t, embyLink, p.ID, guest).Code)
	before := u.requests
	for _, session := range []*http.Cookie{h.owner, guest} {
		require.Equal(t, http.StatusConflict, h.emby(t, embyLogin, p.ID, session).Code)
	}
	require.Equal(t, before, u.requests, "signed-in sessions must not begin a second sign-in")
	signedIn := h.emby(t, embyLogin, p.ID, nil)
	require.Equal(t, http.StatusOK, signedIn.Code)
	require.JSONEq(t, `{"username":"guest"}`, signedIn.Body.String())
	browser := cookieOf(signedIn, nil)
	require.NotNil(t, browser)
	require.JSONEq(t, guestStatus, request(t, h.router, http.MethodGet, "/auth/status", "", browser, "").Body.String())
	require.Equal(t, http.StatusForbidden, request(t, h.router, http.MethodGet, "/api/auth/me", "", browser, "").Code)
	after, err := h.db.UserByID(t.Context(), user.ID)
	require.NoError(t, err)
	require.Equal(t, user, after, "the upstream role and password cannot replace local grants or credentials")
	path := h.singleLink(t, browser, p)
	require.NoError(t, h.db.SetRequestPermissions(t.Context(), user.ID, store.RequestPermissions{}))
	require.Equal(t, http.StatusUnauthorized, h.emby(t, embyLogin, p.ID, nil).Code)
	require.NoError(t, h.db.SetRequestPermissions(t.Context(), user.ID, user.Permissions))
	before = u.requests
	for _, stale := range []*http.Cookie{guest, browser} {
		require.Equal(t, http.StatusUnauthorized, request(t, h.router, http.MethodGet, myProfiles, "", stale, "").Code)
		require.Equal(t, http.StatusUnauthorized, request(t, h.router, http.MethodDelete, path, "", stale, "").Code)
		require.Equal(t, http.StatusUnauthorized, h.emby(t, embyLink, p.ID, stale).Code)
	}
	require.Equal(t, before, u.requests)
	fresh := request(t, h.router, http.MethodPost, "/auth/sign-in", guestSignIn, nil, "")
	require.Equal(t, http.StatusOK, fresh.Code)
	h.singleLink(t, cookieOf(fresh, nil), p)
	require.JSONEq(t, anonymousStatus, request(t, h.router, http.MethodGet, "/auth/status", "", browser, "").Body.String())
	again := h.emby(t, embyLogin, p.ID, browser)
	require.Equal(t, http.StatusOK, again.Code)
	require.NotEqual(t, browser.Value, cookieOf(again, browser).Value)
	require.JSONEq(t, guestStatus, request(t, h.router, http.MethodGet, "/auth/status", "", cookieOf(again, browser), "").Body.String())
	require.Equal(t, u.devices, u.logouts)
}

func TestEmbyRefusesUnverifiedOrStaleProfiles(t *testing.T) {
	u := newProfileUpstream(t)
	h := newProfileHarness(t, u)
	p := h.enable(t, "emby", homeBase, "Home")
	h.enable(t, "emby", cabinBase, "Cabin")
	require.Equal(t, http.StatusNoContent, h.emby(t, embyLink, p.ID, h.owner).Code)
	for _, tc := range []struct {
		fault                 string
		status, sent, revoked int
	}{
		{"offline", http.StatusBadGateway, 0, 0},
		{"redirect", http.StatusUnauthorized, 1, 0},
		{"denied", http.StatusUnauthorized, 1, 0},
		{"disabled", http.StatusUnauthorized, 1, 1},
		{"logout", http.StatusUnauthorized, 1, 1},
	} {
		u.fault = tc.fault
		start, stopped := len(u.submitted), len(u.logouts)
		require.Equal(t, tc.status, h.emby(t, embyLogin, p.ID, nil).Code, tc.fault)
		require.Len(t, u.submitted, start+tc.sent)
		require.Len(t, u.logouts, stopped+tc.revoked)
	}
	for _, host := range u.submitted {
		require.Equal(t, "home.test", host)
	}
	u.fault = ""
	u.profileID = "abc9c95671de42b1b685bef02afc6601"
	require.Equal(t, http.StatusUnauthorized, h.emby(t, embyLogin, p.ID, nil).Code, "recreated profile with the old name")
	require.Equal(t, http.StatusConflict, h.emby(t, embyLink, p.ID, h.owner).Code, "cannot silently replace a profile")
	u.profileID = nativeProfile
	require.Equal(t, http.StatusOK, h.emby(t, embyLogin, p.ID, nil).Code)
	u.homeID = cabinServer
	sent := len(u.submitted)
	require.Equal(t, http.StatusBadGateway, h.emby(t, embyLogin, p.ID, nil).Code)
	require.Len(t, u.submitted, sent, "a changed installation must not receive a password")
}

func TestEmbyProofCannotSurviveAccountOrProviderChanges(t *testing.T) {
	u := newProfileUpstream(t)
	h := newProfileHarness(t, u)
	p := h.enable(t, "emby", homeBase, "Home")
	guest := h.guest(t)
	u.logoutHook = func() {
		w := request(t, h.router, http.MethodPost, "/api/household/sign-out", "", guest, "")
		require.Equal(t, http.StatusNoContent, w.Code)
	}
	require.Equal(t, http.StatusUnauthorized, h.emby(t, embyLink, p.ID, guest).Code)
	require.JSONEq(t, anonymousStatus, request(t, h.router, http.MethodGet, "/auth/status", "", guest, "").Body.String())
	u.logoutHook = nil
	require.Equal(t, http.StatusNoContent, h.emby(t, embyLink, p.ID, h.owner).Code)
	path := providerSettings + "/" + p.ConnectionID
	u.logoutHook = func() {
		require.Equal(t, http.StatusNoContent, request(t, h.router, http.MethodDelete, path, "", h.owner, "").Code)
	}
	require.Equal(t, http.StatusUnauthorized, h.emby(t, embyLogin, p.ID, nil).Code)
	u.logoutHook = nil
	require.Equal(t, http.StatusNoContent, request(t, h.router, http.MethodPut, path, homeConfig, h.owner, "").Code)
	items, err := h.db.ProfileProviders(t.Context())
	require.NoError(t, err)
	require.Len(t, items, 1)
	p2 := items[0]
	require.NotEqual(t, p.ID, p2.ID)
	before := u.requests
	require.Equal(t, http.StatusConflict, h.emby(t, embyLogin, p.ID, nil).Code)
	require.Equal(t, before, u.requests)
	require.Equal(t, http.StatusOK, h.emby(t, embyLogin, p2.ID, nil).Code)
	original := h.singleLink(t, h.owner, p2)
	c, err := h.db.Connection(t.Context(), p.ConnectionID)
	require.NoError(t, err)
	c.URL = cabinBase
	credential := observerID + ":connection-token"
	_, err = h.db.UpdateConnection(t.Context(), c, &credential)
	require.NoError(t, err)
	before = u.requests
	require.Equal(t, http.StatusConflict, h.emby(t, embyLogin, p2.ID, nil).Code)
	require.Equal(t, before, u.requests)
	require.JSONEq(t, noProfiles, request(t, h.router, http.MethodGet, publicProviders, "", nil, "").Body.String())
	require.Equal(t, http.StatusNoContent, request(t, h.router, http.MethodDelete, original, "", h.owner, "").Code)
	require.Equal(t, u.devices, u.logouts)
}

func TestEmbyCancelingEarlierAttemptDoesNotRestoreSignedOutSession(t *testing.T) {
	u := newProfileUpstream(t)
	h := newProfileHarness(t, u)
	j := h.enable(t, "jellyfin", "https://jellyfin.test/jellyfin", "Films")
	p := h.enable(t, "emby", homeBase, "Home")
	guest := h.guest(t)
	start := request(t, h.router, http.MethodPost, myProfiles+"/jellyfin", `{"provider":"`+j.ID+`"}`, guest, "")
	require.Equal(t, http.StatusCreated, start.Code)
	pending := cookieOf(start, guest)
	u.logoutHook = func() {
		out := request(t, h.router, http.MethodPost, "/api/household/sign-out", "", pending, "")
		require.Equal(t, http.StatusNoContent, out.Code)
	}
	w := h.emby(t, embyLink, p.ID, pending)
	require.Equal(t, http.StatusUnauthorized, w.Code)
	require.JSONEq(t, anonymousStatus, request(t, h.router, http.MethodGet, "/auth/status", "", pending, "").Body.String())
	require.Equal(t, u.devices, u.logouts)
}

func TestPublicLabelIdentity(t *testing.T) {
	h := newProfileHarness(t, newProfileUpstream(t))
	first := h.enable(t, "emby", homeBase, "Café")
	h.enable(t, "jellyfin", "https://jellyfin.test/jellyfin", "Café")
	other := h.connection(t, "emby", cabinBase, "Private")
	for _, label := range []string{"CAFÉ", "Cafe\u0301", "ＣＡＦÉ"} {
		w := request(t, h.router, http.MethodPut, providerSettings+"/"+other.ID, `{"label":"`+label+`"}`, h.owner, "")
		require.Equal(t, http.StatusConflict, w.Code)
	}
	for _, label := range []string{"a\ufe0fb", "a\u034fb", "a\u3164b"} {
		w := request(t, h.router, http.MethodPut, providerSettings+"/"+other.ID, `{"label":"`+label+`"}`, h.owner, "")
		require.Equal(t, http.StatusBadRequest, w.Code)
	}
	long := "映画 " + strings.Repeat("Ciné", 120)
	w := request(t, h.router, http.MethodPut, providerSettings+"/"+first.ConnectionID, `{"label":"`+long+`"}`, h.owner, "")
	require.Equal(t, http.StatusNoContent, w.Code)
	require.Contains(t, request(t, h.router, http.MethodGet, publicProviders, "", nil, "").Body.String(), long)
}

func TestEmbyLoginBindsOriginalLink(t *testing.T) {
	u := newProfileUpstream(t)
	h := newProfileHarness(t, u)
	p := h.enable(t, "emby", homeBase, "Family")
	guest := h.guest(t)
	require.Equal(t, 204, h.emby(t, embyLink, p.ID, guest).Code)
	owner, err := h.db.UserByUsername(t.Context(), "owner")
	require.NoError(t, err)
	u.logoutHook = func() {
		require.Equal(t, 204, request(t, h.router, http.MethodDelete, myProfiles+"/1", "", guest, "").Code)
		require.NoError(t, h.db.LinkProfile(t.Context(), owner, p, nativeProfile, "Alex"))
	}
	w := h.emby(t, embyLogin, p.ID, nil)
	require.Equal(t, 401, w.Code)
	require.Empty(t, w.Result().Cookies())
}

func TestEmbyLoginRequiresEnabledRequesterAtStart(t *testing.T) {
	u := newProfileUpstream(t)
	h := newProfileHarness(t, u)
	p := h.enable(t, "emby", homeBase, "Family")
	guest := h.guest(t)
	require.Equal(t, 204, h.emby(t, embyLink, p.ID, guest).Code)
	user, err := h.db.UserByUsername(t.Context(), "guest")
	require.NoError(t, err)
	require.NoError(t, h.db.SetRequestPermissions(t.Context(), user.ID, store.RequestPermissions{}))
	u.logoutHook = func() {
		require.NoError(t, h.db.SetRequestPermissions(t.Context(), user.ID, user.Permissions))
	}
	w := h.emby(t, embyLogin, p.ID, nil)
	require.Equal(t, http.StatusUnauthorized, w.Code)
	require.Empty(t, w.Result().Cookies())
	current, err := h.db.UserByUsername(t.Context(), "guest")
	require.NoError(t, err)
	require.Equal(t, user.Permissions, current.Permissions)
}

func TestProfileDisableWinsOverPendingSave(t *testing.T) {
	u := newProfileUpstream(t)
	h := newProfileHarness(t, u)
	p := h.enable(t, "emby", homeBase, "Home")
	path := providerSettings + "/" + p.ConnectionID
	u.identityHook = func() {
		require.Equal(t, http.StatusNoContent, request(t, h.router, http.MethodDelete, path, "", h.owner, "").Code)
	}
	w := request(t, h.router, http.MethodPut, path, `{"label":"Home","allowHTTP":true}`, h.owner, "")
	require.Equal(t, http.StatusConflict, w.Code)
	require.JSONEq(t, noProfiles, request(t, h.router, http.MethodGet, publicProviders, "", nil, "").Body.String())
	u.identityHook = nil
	require.Equal(t, http.StatusNoContent, request(t, h.router, http.MethodPut, path, homeConfig, h.owner, "").Code)
}
