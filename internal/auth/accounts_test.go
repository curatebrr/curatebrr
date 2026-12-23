// SPDX-License-Identifier: GPL-2.0-or-later

package auth_test

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/auth"
	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
	"github.com/curatebrr/curatebrr/internal/store/storetest"
)

// upstream fakes plex.tv and one Silo server. Each sign-in is pending until approved.
type upstream struct {
	mu             sync.Mutex
	plexAccount    string
	approved       bool
	siloExpires    time.Time
	siloExtended   time.Time
	siloStatus     string
	siloUser       string
	logoutStatus   int
	cancelStatus   int
	requests       []string
	logouts        []string
	signouts       []string
	plexDevices    []string
	whileApproved  func()
	whileCanceling func()
}

func (u *upstream) RoundTrip(r *http.Request) (*http.Response, error) {
	status, value, hook := u.answer(r)
	if hook != nil {
		hook()
	}
	data, _ := json.Marshal(value)
	return &http.Response{StatusCode: status, Body: io.NopCloser(bytes.NewReader(data)), Header: http.Header{}, Request: r}, nil
}

func (u *upstream) answer(r *http.Request) (int, any, func()) {
	u.mu.Lock()
	defer u.mu.Unlock()
	var body []byte
	if r.Body != nil {
		body, _ = io.ReadAll(r.Body)
	}
	u.requests = append(u.requests, r.Method+" "+r.URL.Host+r.URL.Path)
	var hook func()
	status, value := http.StatusOK, any(nil)
	switch r.URL.Host + r.URL.Path {
	case "plex.tv/api/v2/pins":
		u.plexDevices = append(u.plexDevices, r.Header.Get("X-Plex-Client-Identifier"))
		status, value = http.StatusCreated, map[string]any{"id": 7, "code": "PLEXCODE", "expiresIn": 1800}
	case "plex.tv/api/v2/pins/7":
		value = map[string]any{"authToken": map[bool]any{true: "user-plex-token", false: nil}[u.approved]}
		if u.approved {
			hook = u.whileApproved
		}
	case "plex.tv/api/v2/user":
		value = map[string]any{"id": json.Number(u.plexAccount), "username": "soren", "title": "Soren"}
	case "plex.tv/api/v2/resources":
		value = []map[string]any{
			{"name": "Home", "clientIdentifier": "plex-home", "provides": "server", "owned": true},
			{"name": "Friend", "clientIdentifier": "plex-friend", "provides": "server,player", "owned": false},
			{"name": "Phone", "clientIdentifier": "phone", "provides": "client,player", "owned": true},
		}
	case "plex.tv/api/v2/users/signout":
		u.signouts = append(u.signouts, r.Method+" "+r.Header.Get("X-Plex-Token"))
		status = http.StatusNoContent
	case "silo.test/api/v2/auth/device/start":
		status, value = http.StatusCreated, map[string]any{"device_code": "secret-device", "user_code": "1234 5678", "verification_uri_complete": "http://silo.test/pair?code=12345678", "expires_at": u.siloExpires, "interval": 5}
	case "silo.test/api/v2/auth/device/poll":
		value = map[string]any{"status": "expired"}
		if string(body) == `{"device_code":"secret-device"}` {
			pending := map[string]any{"status": u.siloStatus}
			if !u.siloExtended.IsZero() {
				pending["expires_at"] = u.siloExtended
			}
			value = pending
		}
		if u.approved {
			value = map[string]any{"status": "approved", "tokens": map[string]any{"access_token": "paired-token", "user": map[string]any{"id": u.siloUser, "username": "soren"}}}
			hook = u.whileApproved
		}
	case "silo.test/api/v2/auth/device/cancel":
		hook = u.whileCanceling
		value = map[string]any{"status": "canceled"}
		if u.cancelStatus != 0 {
			status, value = u.cancelStatus, map[string]any{"title": "Bad Request", "detail": "unknown device_code " + strings.TrimSuffix(strings.TrimPrefix(string(body), `{"device_code":"`), `"}`)}
		}
	case "silo.test/api/v2/profiles":
		value = map[string]any{"items": []map[string]any{{"id": "p1", "name": "Soren"}, {"id": "p2", "name": "Kids"}}}
	case "silo.test/api/v2/system/identity":
		value = map[string]any{"server_id": "silo-server"}
	case "silo.test/api/v2/auth/logout":
		u.logouts = append(u.logouts, r.Header.Get("Authorization"))
		status = u.logoutStatus
	default:
		status = http.StatusNotFound
	}
	return status, value, hook
}

func (u *upstream) count(request string) int {
	u.mu.Lock()
	defer u.mu.Unlock()
	n := 0
	for _, seen := range u.requests {
		if seen == request {
			n++
		}
	}
	return n
}

type clock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *clock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

type accountsHarness struct {
	waitForCleanup func()
	db             *store.Store
	router         http.Handler
	upstream       *upstream
	clock          *clock
	owner          *http.Cookie
	log            *lockedLog
}

type lockedLog struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *lockedLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *lockedLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}

func newAccounts(tt *testing.T) *accountsHarness {
	tt.Helper()
	return accountsWithDB(tt, database(tt))
}

func accountsWithDB(tt *testing.T, db *store.Store) *accountsHarness {
	tt.Helper()
	now := &clock{now: time.Now()}
	fake := &upstream{plexAccount: "9001", siloStatus: "pending", siloUser: "acct-7", logoutStatus: http.StatusNoContent, siloExpires: now.now.Add(10 * time.Minute)}
	log := &lockedLog{}
	a := auth.New(db, false, auth.WithTransport(fake), auth.WithClock(now.Now), auth.WithLogger(zerolog.New(log)), auth.WithQuickCleanup())
	r := chi.NewRouter()
	r.Use(a.Middleware)
	r.Mount("/auth", a.PublicRoutes())
	r.Route("/api", func(r chi.Router) {
		r.Use(a.RequireOwner)
		r.Mount("/auth", a.ProtectedRoutes())
	})
	_, err := db.CreateConnection(tt.Context(), store.Connection{Uses: &groups.Uses{Playback: true}, Kind: "silo", Name: "Silo", URL: "http://silo.test"}, "owner-key")
	require.NoError(tt, err)
	return &accountsHarness{waitForCleanup: a.WaitForCleanup, db: db, router: r, upstream: fake, clock: now, owner: setup(tt, r), log: log}
}

func (h *accountsHarness) approve(approved bool) {
	h.upstream.mu.Lock()
	defer h.upstream.mu.Unlock()
	h.upstream.approved = approved
}

func cookieOf(w *httptest.ResponseRecorder, fallback *http.Cookie) *http.Cookie {
	if cookies := w.Result().Cookies(); len(cookies) > 0 {
		return cookies[0]
	}
	return fallback
}

func (h *accountsHarness) link(tt *testing.T, kind string) *httptest.ResponseRecorder {
	tt.Helper()
	h.approve(false)
	start := request(tt, h.router, http.MethodPost, "/api/auth/accounts/"+kind, "", h.owner, "")
	require.Equal(tt, http.StatusCreated, start.Code, start.Body.String())
	assert.NotContains(tt, start.Body.String(), "secret-device", "the device code stays on the server")
	pending := request(tt, h.router, http.MethodPost, "/api/auth/accounts/"+kind+"/poll", "", h.owner, "")
	require.Equal(tt, http.StatusAccepted, pending.Code, pending.Body.String())
	h.approve(true)
	h.clock.advance(5 * time.Second)
	return request(tt, h.router, http.MethodPost, "/api/auth/accounts/"+kind+"/poll", "", h.owner, "")
}

func (h *accountsHarness) signIn(tt *testing.T, kind string) *httptest.ResponseRecorder {
	tt.Helper()
	h.approve(false)
	start := request(tt, h.router, http.MethodPost, "/auth/sign-in/"+kind, "", nil, "")
	require.Equal(tt, http.StatusCreated, start.Code, start.Body.String())
	browser := cookieOf(start, nil)
	require.NotNil(tt, browser, "the attempt is bound to a new browser session")
	other := request(tt, h.router, http.MethodPost, "/auth/sign-in/"+kind+"/poll", "", nil, "")
	require.Equal(tt, http.StatusNotFound, other.Code, "another browser cannot poll this attempt")
	h.approve(true)
	poll := request(tt, h.router, http.MethodPost, "/auth/sign-in/"+kind+"/poll", "", browser, "")
	if poll.Code == http.StatusOK {
		signedIn := cookieOf(poll, nil)
		require.NotNil(tt, signedIn)
		assert.NotEqual(tt, browser.Value, signedIn.Value, "signing in renews the session token")
		me := request(tt, h.router, http.MethodGet, "/api/auth/me", "", signedIn, "")
		assert.Equal(tt, http.StatusOK, me.Code)
	}
	return poll
}

func TestPlexLinkThenSignIn(tt *testing.T) {
	h := newAccounts(tt)
	refused := h.signIn(tt, "plex")
	assert.Equal(tt, http.StatusForbidden, refused.Code, "an unlinked Plex account signs nobody in")
	for _, cookie := range refused.Result().Cookies() {
		assert.Equal(tt, http.StatusUnauthorized, request(tt, h.router, http.MethodGet, "/api/auth/me", "", cookie, "").Code, "a refused sign-in signs nobody in")
	}

	linked := h.link(tt, "plex")
	require.Equal(tt, http.StatusOK, linked.Code, linked.Body.String())
	var accounts struct {
		Items []store.LinkedAccount `json:"items"`
	}
	require.NoError(tt, json.Unmarshal(linked.Body.Bytes(), &accounts))
	require.Len(tt, accounts.Items, 1)
	assert.Equal(tt, "Soren", accounts.Items[0].Name)
	assert.Equal(tt, []string{"Friend", "Home"}, []string{accounts.Items[0].Viewers[0].ServerName, accounts.Items[0].Viewers[1].ServerName}, "only servers, not players")
	assert.NotContains(tt, linked.Body.String(), "user-plex-token")

	assert.Equal(tt, http.StatusOK, h.signIn(tt, "plex").Code)

	h.upstream.plexAccount = "4242"
	assert.Equal(tt, http.StatusForbidden, h.signIn(tt, "plex").Code, "another Plex account is refused")

	unlink := request(tt, h.router, http.MethodDelete, "/api/auth/accounts/plex", "", h.owner, "")
	require.Equal(tt, http.StatusNoContent, unlink.Code)
	h.upstream.plexAccount = "9001"
	assert.Equal(tt, http.StatusForbidden, h.signIn(tt, "plex").Code, "an unlinked account no longer signs in")
	assert.Equal(tt, http.StatusNotFound, request(tt, h.router, http.MethodDelete, "/api/auth/accounts/plex", "", h.owner, "").Code)

	assert.Len(tt, h.upstream.signouts, 5, "every approved PIN's token is signed out")
	for _, signout := range h.upstream.signouts {
		assert.Equal(tt, "DELETE user-plex-token", signout)
	}
	require.Len(tt, h.upstream.plexDevices, 5)
	assert.NotEmpty(tt, h.upstream.plexDevices[0])
	for _, device := range h.upstream.plexDevices {
		assert.Equal(tt, h.upstream.plexDevices[0], device, "curatebrr is one device on the Plex account")
	}
}

func TestSiloAccountLinkNeverSignsIn(tt *testing.T) {
	h := newAccounts(tt)
	approved := h.link(tt, "silo")
	require.Equal(tt, http.StatusOK, approved.Code, approved.Body.String())
	assert.JSONEq(tt, `{"username":"soren","serverName":"Silo","profiles":[{"id":"p1","name":"Soren"},{"id":"p2","name":"Kids"}]}`, approved.Body.String())
	assert.Equal(tt, []string{"Bearer paired-token"}, h.upstream.logouts, "the paired login session is revoked at once")

	for _, tc := range []struct {
		body   string
		status int
	}{
		{`{"profiles":[]}`, http.StatusBadRequest},
		{`{"profiles":["someone-else"]}`, http.StatusBadRequest},
		{`{"profiles":["p1"]}`, http.StatusOK},
		{`{"profiles":["p1"]}`, http.StatusNotFound},
	} {
		w := request(tt, h.router, http.MethodPut, "/api/auth/accounts/silo", tc.body, h.owner, "")
		assert.Equal(tt, tc.status, w.Code, tc.body+" "+w.Body.String())
	}
	accounts, err := h.db.LinkedAccounts(tt.Context(), mustUser(tt, h.db).ID)
	require.NoError(tt, err)
	require.Len(tt, accounts, 1)
	assert.Equal(tt, "silo", accounts[0].Kind)
	assert.Equal(tt, "acct-7/p1", accounts[0].Viewers[0].NativeID, "a Silo viewer is account/profile")

	h.approve(true)
	for _, tc := range []struct {
		path, body string
		status     int
	}{
		{"/auth/sign-in/silo", `{"provider":"none"}`, http.StatusConflict},
		{"/auth/sign-in/silo/poll", `{"attempt":"none"}`, http.StatusGone},
	} {
		path := tc.path
		w := request(tt, h.router, http.MethodPost, path, tc.body, nil, "")
		assert.Equal(tt, tc.status, w.Code, path)
		for _, cookie := range w.Result().Cookies() {
			assert.Equal(tt, http.StatusUnauthorized, request(tt, h.router, http.MethodGet, "/api/auth/me", "", cookie, "").Code, "Silo signs nobody in")
		}
	}
	assert.Equal(tt, 1, h.upstream.count("POST silo.test/api/v2/auth/device/start"), "only the link reached Silo")
}

func TestAttemptEndsAtUpstreamExpiry(tt *testing.T) {
	h := newAccounts(tt)
	h.upstream.siloExpires = h.clock.Now().Add(-time.Second)
	start := request(tt, h.router, http.MethodPost, "/api/auth/accounts/silo", "", h.owner, "")
	require.Equal(tt, http.StatusCreated, start.Code)
	poll := request(tt, h.router, http.MethodPost, "/api/auth/accounts/silo/poll", "", h.owner, "")
	assert.Equal(tt, http.StatusGone, poll.Code)
	assert.Equal(tt, 1, h.upstream.count("POST silo.test/api/v2/auth/device/cancel"), "the expired request is withdrawn")
	assert.Zero(tt, h.upstream.count("POST silo.test/api/v2/auth/device/poll"))

	h.upstream.siloExpires = h.clock.Now().Add(time.Minute)
	h.upstream.siloStatus = "denied"
	require.Equal(tt, http.StatusCreated, request(tt, h.router, http.MethodPost, "/api/auth/accounts/silo", "", h.owner, "").Code)
	poll = request(tt, h.router, http.MethodPost, "/api/auth/accounts/silo/poll", "", h.owner, "")
	assert.Equal(tt, http.StatusGone, poll.Code, "a denied pairing ends the attempt")
}

func TestSiloExtendedDeadlineIsKept(tt *testing.T) {
	h := newAccounts(tt)
	h.upstream.siloExpires = h.clock.Now().Add(time.Minute)
	h.upstream.siloExtended = h.clock.Now().Add(10 * time.Minute)
	start := request(tt, h.router, http.MethodPost, "/api/auth/accounts/silo", "", h.owner, "")
	require.Equal(tt, http.StatusCreated, start.Code)
	assert.Equal(tt, http.StatusAccepted, request(tt, h.router, http.MethodPost, "/api/auth/accounts/silo/poll", "", h.owner, "").Code)

	h.clock.advance(2 * time.Minute)
	assert.Equal(tt, http.StatusAccepted, request(tt, h.router, http.MethodPost, "/api/auth/accounts/silo/poll", "", h.owner, "").Code, "Silo moved the deadline")
	assert.Zero(tt, h.upstream.count("POST silo.test/api/v2/auth/device/cancel"), "a pairing Silo extended is never withdrawn")

	h.clock.advance(10 * time.Minute)
	assert.Equal(tt, http.StatusGone, request(tt, h.router, http.MethodPost, "/api/auth/accounts/silo/poll", "", h.owner, "").Code)
	assert.Equal(tt, 1, h.upstream.count("POST silo.test/api/v2/auth/device/cancel"))
}

// attemptRoute is where an attempt of a kind runs: a Plex sign-in, or a Silo link, the only
// Silo attempt.
type attemptRoute struct{ kind, base, cancel, upstreamPoll string }

var attemptRoutes = []attemptRoute{
	{"plex", "/auth/sign-in/plex", "/auth/sign-in/cancel", "GET plex.tv/api/v2/pins/7"},
	{"silo", "/api/auth/accounts/silo", "/api/auth/accounts/cancel", "POST silo.test/api/v2/auth/device/poll"},
}

func (h *accountsHarness) startAttempt(tt *testing.T, route attemptRoute) *http.Cookie {
	tt.Helper()
	var browser *http.Cookie
	if route.kind == "silo" {
		browser = h.owner
	}
	start := request(tt, h.router, http.MethodPost, route.base, "", browser, "")
	require.Equal(tt, http.StatusCreated, start.Code)
	return cookieOf(start, browser)
}

func TestPollsKeepToTheProviderInterval(tt *testing.T) {
	for _, route := range attemptRoutes {
		tt.Run(route.kind, func(tt *testing.T) {
			h := newAccounts(tt)
			browser := h.startAttempt(tt, route)
			for range 200 {
				assert.Equal(tt, http.StatusAccepted, request(tt, h.router, http.MethodPost, route.base+"/poll", "", browser, "").Code)
			}
			assert.Equal(tt, 1, h.upstream.count(route.upstreamPoll), "early polls are answered without asking upstream")
			h.clock.advance(5 * time.Second)
			request(tt, h.router, http.MethodPost, route.base+"/poll", "", browser, "")
			assert.Equal(tt, 2, h.upstream.count(route.upstreamPoll))
		})
	}
}

func TestStartsAreRateLimited(tt *testing.T) {
	h := newAccounts(tt)
	codes := map[int]int{}
	for range 12 {
		codes[request(tt, h.router, http.MethodPost, "/auth/sign-in/plex", "", nil, "").Code]++
	}
	assert.Equal(tt, map[int]int{http.StatusCreated: 10, http.StatusTooManyRequests: 2}, codes)
	link := request(tt, h.router, http.MethodPost, "/api/auth/accounts/plex", "", h.owner, "")
	assert.Equal(tt, http.StatusCreated, link.Code, "signed-out starts do not block a signed-in link")
}

func TestCancelWinsOverAnInFlightPoll(tt *testing.T) {
	for _, route := range attemptRoutes {
		tt.Run(route.kind, func(tt *testing.T) {
			h := newAccounts(tt)
			browser := h.startAttempt(tt, route)
			h.upstream.whileApproved = func() {
				assert.Equal(tt, http.StatusNoContent, request(tt, h.router, http.MethodPost, route.cancel, "", browser, "").Code)
			}
			h.approve(true)
			poll := request(tt, h.router, http.MethodPost, route.base+"/poll", "", browser, "")
			assert.Equal(tt, http.StatusGone, poll.Code, poll.Body.String())
			if route.kind == "plex" {
				assert.Empty(tt, poll.Result().Cookies(), "no session is opened")
				assert.Equal(tt, http.StatusUnauthorized, request(tt, h.router, http.MethodGet, "/api/auth/me", "", browser, "").Code)
			}
			accounts, err := h.db.LinkedAccounts(tt.Context(), mustUser(tt, h.db).ID)
			require.NoError(tt, err)
			assert.Empty(tt, accounts, "nothing is linked")
			assert.Equal(tt, 1, len(h.upstream.signouts)+len(h.upstream.logouts), "the token is still revoked")
		})
	}
}

func TestSiloCleanupFailuresAreRetriedAndLogged(tt *testing.T) {
	h := newAccounts(tt)
	h.upstream.siloUser = ""
	h.upstream.logoutStatus = http.StatusInternalServerError
	start := request(tt, h.router, http.MethodPost, "/api/auth/accounts/silo", "", h.owner, "")
	require.Equal(tt, http.StatusCreated, start.Code)
	h.approve(true)
	poll := request(tt, h.router, http.MethodPost, "/api/auth/accounts/silo/poll", "", h.owner, "")
	assert.Equal(tt, http.StatusBadGateway, poll.Code)
	h.waitForCleanup()
	require.Equal(tt, 4, h.upstream.count("POST silo.test/api/v2/auth/logout"),
		"an approval without a user id is still logged out, and a failed logout is retried")
	require.Contains(tt, h.log.String(), "account sign-in cleanup failed")
	assert.Contains(tt, h.log.String(), `"account":"silo","action":"revoke","connection":"`)
	assert.NotContains(tt, h.log.String(), "paired-token")
	assert.NotContains(tt, h.log.String(), "secret-device")
}

func TestSiloWithdrawalIsRetriedWhenItsConnectionIsGone(tt *testing.T) {
	h := newAccounts(tt)
	start := request(tt, h.router, http.MethodPost, "/api/auth/accounts/silo", "", h.owner, "")
	require.Equal(tt, http.StatusCreated, start.Code)
	connections, err := h.db.Connections(tt.Context())
	require.NoError(tt, err)
	require.Len(tt, connections, 1)
	require.NoError(tt, h.db.DeleteConnection(tt.Context(), connections[0].ID))
	assert.Equal(tt, http.StatusNoContent, request(tt, h.router, http.MethodPost, "/api/auth/accounts/cancel", "", h.owner, "").Code)
	require.Eventually(tt, func() bool { return strings.Contains(h.log.String(), `"action":"withdraw"`) }, time.Second, 10*time.Millisecond)
	assert.Contains(tt, h.log.String(), `"account":"silo","action":"withdraw","connection":"`+connections[0].ID+`","attempts":4`)
	assert.NotContains(tt, h.log.String(), "secret-device")
}

func TestSiloErrorsNeverCarryTheDeviceCode(tt *testing.T) {
	h := newAccounts(tt)
	h.upstream.cancelStatus = http.StatusBadRequest
	start := request(tt, h.router, http.MethodPost, "/api/auth/accounts/silo", "", h.owner, "")
	require.Equal(tt, http.StatusCreated, start.Code)
	assert.Equal(tt, http.StatusNoContent, request(tt, h.router, http.MethodPost, "/api/auth/accounts/cancel", "", h.owner, "").Code)
	require.Eventually(tt, func() bool { return strings.Contains(h.log.String(), `"action":"withdraw"`) }, time.Second, 10*time.Millisecond)
	assert.Contains(tt, h.log.String(), "unknown device_code [redacted]", "Silo's echo is kept, without the code")
	assert.NotContains(tt, h.log.String(), "secret-device")
}

func (h *accountsHarness) apiKey(tt *testing.T) string {
	tt.Helper()
	created := request(tt, h.router, http.MethodPost, "/api/auth/api-key", "", h.owner, "")
	require.Equal(tt, http.StatusOK, created.Code)
	var payload struct {
		Key string `json:"key"`
	}
	require.NoError(tt, json.Unmarshal(created.Body.Bytes(), &payload))
	require.NotEmpty(tt, payload.Key)
	return payload.Key
}

func TestLosingOwnerRoleBlocksSignInAndOriginBypass(t *testing.T) {
	path := filepath.Join(t.TempDir(), "auth.db")
	db, err := storetest.Open(t.Context(), path)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	h := accountsWithDB(t, db)
	require.Equal(t, http.StatusOK, h.link(t, "plex").Code)
	key := h.apiKey(t)
	crossOrigin := func() int {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/auth/sign-in/plex", nil)
		req.Header.Set("Origin", "https://other.example")
		req.Header.Set("X-API-Key", key)
		w := httptest.NewRecorder()
		h.router.ServeHTTP(w, req)
		return w.Code
	}
	require.Equal(t, http.StatusCreated, crossOrigin())

	storetest.RemoveOwnerRole(t, path)

	assert.Equal(t, http.StatusForbidden, crossOrigin())
	status := request(t, h.router, http.MethodGet, "/auth/status", "", h.owner, "")
	assert.JSONEq(t, `{"setupRequired":false,"authenticated":false}`, status.Body.String())
	setup := request(t, h.router, http.MethodPost, "/auth/setup", `{"username":"another","password":"testing-setup"}`, nil, "")
	assert.Equal(t, http.StatusConflict, setup.Code)
	password := request(t, h.router, http.MethodPost, "/auth/sign-in", credentials, nil, "")
	assert.Equal(t, http.StatusForbidden, password.Code)
	assert.Empty(t, password.Result().Cookies())
	linked := h.signIn(t, "plex")
	assert.Equal(t, http.StatusForbidden, linked.Code)
	for _, cookie := range linked.Result().Cookies() {
		assert.Equal(t, http.StatusUnauthorized, request(t, h.router, http.MethodGet, "/api/auth/me", "", cookie, "").Code)
	}
}

func TestAPIKeyCannotLinkAccounts(tt *testing.T) {
	h := newAccounts(tt)
	key := h.apiKey(tt)
	for _, route := range []struct{ method, path string }{
		{http.MethodGet, "/api/auth/accounts"},
		{http.MethodPost, "/api/auth/accounts/plex"},
		{http.MethodPost, "/api/auth/accounts/silo/poll"},
		{http.MethodPut, "/api/auth/accounts/silo"},
		{http.MethodDelete, "/api/auth/accounts/plex"},
	} {
		w := request(tt, h.router, route.method, route.path, "", nil, key)
		assert.Equal(tt, http.StatusForbidden, w.Code, route.method+" "+route.path)
	}
	assert.Empty(tt, h.upstream.requests, "nothing reaches plex.tv or Silo")
}

func mustUser(tt *testing.T, db *store.Store) store.User {
	tt.Helper()
	user, err := db.UserByUsername(tt.Context(), "owner")
	require.NoError(tt, err)
	return user
}

func TestSignOutWhileSiloWithdrawalPending(t *testing.T) {
	h := newAccounts(t)
	owner := h.startAttempt(t, attemptRoutes[1])
	withdrawing, release, finished := make(chan struct{}), make(chan struct{}), make(chan struct{})
	h.upstream.whileCanceling = func() { close(withdrawing); <-release; close(finished) }
	done := make(chan int, 1)
	go func() { done <- request(t, h.router, http.MethodPost, "/api/auth/sign-out", "", owner, "").Code }()
	select {
	case <-withdrawing:
	case <-time.After(2 * time.Second):
		close(release)
		t.Fatal("no Silo withdrawal")
	}
	assert.Equal(t, http.StatusUnauthorized, request(t, h.router, http.MethodGet, "/api/auth/me", "", owner, "").Code)
	joined := make(chan struct{})
	go func() { h.waitForCleanup(); close(joined) }()
	select {
	case <-joined:
		t.Error("cleanup returned while withdrawal was pending")
	case <-time.After(20 * time.Millisecond):
	}
	close(release)
	<-joined
	<-finished
	require.Equal(t, http.StatusNoContent, <-done)
}
