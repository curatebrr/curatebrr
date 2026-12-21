// SPDX-License-Identifier: GPL-2.0-or-later

package auth_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/store"
)

const (
	quickLink       = "/auth/profiles/jellyfin"
	quickLogin      = "/auth/sign-in/jellyfin"
	challengeSecret = "private-challenge-for-a-single-device"
)

type quickServer struct {
	t                             *testing.T
	approved, failedLogout, stale bool
	device                        string
	proxyLogout, trailingJSON     bool
	cancelPoll                    context.CancelFunc
	exchanges, logouts            int
}

func (q *quickServer) RoundTrip(r *http.Request) (*http.Response, error) {
	w := httptest.NewRecorder()
	t := q.t
	reply := func(v any) { require.NoError(t, json.NewEncoder(w).Encode(v)) }
	_, rest, _ := strings.Cut(r.Header.Get("Authorization"), `DeviceId="`)
	device, _, _ := strings.Cut(rest, `"`)
	require.NotContains(t, r.URL.String(), challengeSecret)
	user := map[string]any{"Id": nativeProfile, "ServerId": homeServer, "Name": "Alex", "Policy": map[string]bool{"IsDisabled": false}}
	session := map[string]string{"Id": "active", "ServerId": homeServer, "DeviceId": device, "UserId": nativeProfile}
	switch r.URL.Path {
	case "/System/Info", "/System/Info/Public":
		if q.cancelPoll != nil {
			q.cancelPoll()
		}
		reply(map[string]string{"Id": homeServer, "Version": "12.4.0", "ProductName": "Jellyfin Server"})
	case "/QuickConnect/Initiate":
		require.NotEmpty(t, device)
		require.NotEqual(t, q.device, device)
		q.device = device
		reply(map[string]string{"DeviceId": device, "Code": "123456", "Secret": challengeSecret})
	case "/Users/AuthenticateWithQuickConnect":
		q.exchanges++
		require.Equal(t, q.device, device)
		var body struct{ Secret string }
		require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
		require.Equal(t, challengeSecret, body.Secret)
		if !q.approved {
			w.WriteHeader(http.StatusNotFound)
			break
		}
		reply(map[string]any{"User": user, "SessionInfo": session, "ServerId": homeServer, "AccessToken": deviceToken})
		if q.trailingJSON {
			reply(true)
		}
	case "/Users/Me":
		if q.stale {
			w.WriteHeader(http.StatusUnauthorized)
			break
		}
		reply(user)
	case "/Sessions":
		require.Equal(t, device, r.URL.Query().Get("DeviceId"))
		reply([]any{session})
	case "/Sessions/Logout":
		require.Contains(t, r.Header.Get("Authorization"), deviceToken)
		q.logouts++
		if q.proxyLogout {
			w.WriteHeader(http.StatusUnauthorized)
			break
		}
		if q.failedLogout {
			w.WriteHeader(http.StatusBadGateway)
			break
		}
		w.WriteHeader(http.StatusNoContent)
	default:
		t.Errorf("unexpected native request %s", r.URL.Path)
	}
	return w.Result(), nil
}

func (h *profileHarness) sweep(t *testing.T) {
	ticks := make(chan time.Time)
	close(ticks)
	h.auth.RunProfileCleanup(t.Context(), ticks)
}

func (h *profileHarness) pending(t *testing.T, count int) {
	t.Helper()
	devices, err := h.db.PendingDevices(t.Context())
	require.NoError(t, err)
	if n := len(devices); n != count {
		t.Fatalf("got %d pending devices, want %d", n, count)
	}
	for _, suffix := range []string{"", "-wal"} {
		data, err := os.ReadFile(h.dbPath + suffix) //nolint:gosec // Both files belong to this test’s temporary database.
		if os.IsNotExist(err) {
			continue
		}
		require.NoError(t, err)
		for _, secret := range []string{challengeSecret, deviceToken} {
			require.NotContains(t, string(data), secret)
			require.NotContains(t, h.log.String(), secret)
		}
	}
}

func (h *profileHarness) startQuick(t *testing.T, path string, p store.ProfileProvider, cookie *http.Cookie) (*http.Cookie, string) {
	t.Helper()
	w := request(t, h.router, http.MethodPost, path, `{"provider":"`+p.ID+`"}`, cookie, "")
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	require.NotContains(t, w.Body.String(), challengeSecret)
	var challenge struct {
		Attempt, Code string
		ExpiresAt     time.Time
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &challenge))
	require.Equal(t, "123456", challenge.Code)
	require.Equal(t, 10*time.Minute, challenge.ExpiresAt.Sub(h.clock.Now()))
	require.NotEmpty(t, challenge.Attempt)
	h.pending(t, 1)
	return cookieOf(w, cookie), `{"attempt":"` + challenge.Attempt + `"}`
}

func TestQuickConnectSuspendedBrowser(t *testing.T) {
	q := &quickServer{t: t}
	h := newProfileHarness(t, q)
	p := h.enable(t, "jellyfin", "https://home.test", "Home")
	guest := h.guest(t)
	cookie, body := h.startQuick(t, quickLink, p, guest)
	poll := func(path string, c *http.Cookie, data string) int {
		return request(t, h.router, http.MethodPost, path+"/poll", data, c, "").Code
	}
	require.Equal(t, 202, poll(quickLink, cookie, body))
	require.Equal(t, 410, poll(quickLink, cookie, `{"attempt":"different"}`))
	require.Equal(t, 410, poll(quickLink, h.owner, body))
	h.clock.advance(90 * time.Second)
	h.sweep(t)
	require.Equal(t, 1, q.exchanges)
	h.pending(t, 1)
	h.clock.advance(8*time.Minute + 29*time.Second)
	q.approved = true
	h.sweep(t)
	h.pending(t, 0)
	require.Equal(t, 1, q.logouts)
	require.JSONEq(t, noProfiles, request(t, h.router, http.MethodGet, myProfiles, "", guest, "").Body.String())
	require.Equal(t, 204, poll(quickLink, cookie, body))
	require.Equal(t, 410, poll(quickLink, cookie, body))
	require.Equal(t, 204, request(t, h.router, http.MethodPost, "/api/household/sign-out", "", cookie, "").Code)
	cookie, body = h.startQuick(t, quickLogin, p, nil)
	h.sweep(t)
	require.Equal(t, 2, q.logouts)
	require.JSONEq(t, anonymousStatus, request(t, h.router, http.MethodGet, "/auth/status", "", cookie, "").Body.String())
	h.clock.advance(9 * time.Minute)
	h.sweep(t)
	require.Equal(t, 3, q.exchanges)
	w := request(t, h.router, http.MethodPost, quickLogin+"/poll", body, cookie, "")
	require.Equal(t, 200, w.Code)
	require.JSONEq(t, `{"username":"guest"}`, w.Body.String())
	require.Equal(t, 410, poll(quickLogin, cookie, body))
	require.Equal(t, 403, request(t, h.router, http.MethodGet, "/api/auth/me", "", cookieOf(w, cookie), "").Code)
}

func TestQuickConnectCleanupOnly(t *testing.T) {
	for _, scenario := range []string{
		"restart", "cancel", "disable", "switch", "sign out", "expired",
		"approval in flight at expiry", "proxy refusal", "trailing JSON", "interrupted", "revoked replay", "restart after verification",
	} {
		t.Run(scenario, func(t *testing.T) {
			q := &quickServer{t: t}
			h := newProfileHarness(t, q)
			p := h.enable(t, "jellyfin", "https://home.test", "Home")
			cookie, body := h.startQuick(t, quickLink, p, h.owner)
			switch scenario {
			case "restart":
				h.restart(q)
			case "cancel":
				require.Equal(t, 204, request(t, h.router, http.MethodPost, myProfiles+"/cancel", "", cookie, "").Code)
			case "disable":
				require.NoError(t, h.db.DisableProfileProvider(t.Context(), p.ConnectionID))
			case "switch":
				h.guest(t)
				w := request(t, h.router, http.MethodPost, "/auth/sign-in", guestSignIn, cookie, "")
				require.Equal(t, 200, w.Code)
				cookie = cookieOf(w, cookie)
			case "sign out":
				require.Equal(t, 204, request(t, h.router, http.MethodPost, "/api/auth/sign-out", "", cookie, "").Code)
			case "expired":
				h.clock.advance(10*time.Minute + time.Second)
			case "approval in flight at expiry":
				h.clock.advance(10*time.Minute + time.Millisecond)
				h.sweep(t) // The approval has started but the token is not available yet.
				require.Equal(t, 1, q.exchanges)
				h.pending(t, 1)
				h.restart(q)
				h.clock.advance(2 * time.Second)
			case "proxy refusal", "trailing JSON":
				h.restart(q)
				q.proxyLogout = scenario == "proxy refusal"
				q.trailingJSON = scenario == "trailing JSON"
			case "interrupted":
				q.failedLogout = true
			case "revoked replay":
				q.stale = true
			case "restart after verification":
				q.approved = true
				h.sweep(t)
				h.restart(q)
			}
			q.approved = true
			h.sweep(t)
			if q.failedLogout || q.proxyLogout {
				h.pending(t, 1)
				q.failedLogout, q.proxyLogout = false, false
				h.restart(q)
				h.sweep(t)
			}
			if q.stale {
				h.sweep(t)
			}
			h.pending(t, 0)
			require.Positive(t, q.logouts)
			w := request(t, h.router, http.MethodPost, quickLink+"/poll", body, cookie, "")
			require.Contains(t, []int{401, 410}, w.Code)
			for _, name := range []string{"owner", "guest"} {
				user, err := h.db.UserByUsername(t.Context(), name)
				if err != nil {
					continue
				}
				links, err := h.db.ProfileLinks(t.Context(), user.ID)
				require.NoError(t, err)
				require.Empty(t, links)
			}
		})
	}
}

func TestQuickConnectBindsOriginalLink(t *testing.T) {
	for _, scenario := range []string{
		"never linked", "later link", "link during exchange", "reassigned", "relinked",
		"reenabled", "enabled before verification", "enabled after approval",
	} {
		t.Run(scenario, func(t *testing.T) {
			q := &quickServer{t: t, approved: true}
			h := newProfileHarness(t, q)
			p := h.enable(t, "jellyfin", "https://home.test", "Family")
			guest := h.guest(t)
			user, err := h.db.UserByUsername(t.Context(), "guest")
			require.NoError(t, err)
			owner, err := h.db.UserByUsername(t.Context(), "owner")
			require.NoError(t, err)
			link := func(u store.User) { require.NoError(t, h.db.LinkProfile(t.Context(), u, p, nativeProfile, "Alex")) }
			if scenario != "never linked" && scenario != "later link" && scenario != "link during exchange" {
				link(user)
			}
			if scenario == "enabled after approval" || scenario == "enabled before verification" {
				require.NoError(t, h.db.SetRequestPermissions(t.Context(), user.ID, store.RequestPermissions{}))
			}
			cookie, body := h.startQuick(t, quickLogin, p, nil)
			switch scenario {
			case "link during exchange":
				link(owner)
			case "enabled before verification":
				require.NoError(t, h.db.SetRequestPermissions(t.Context(), user.ID, user.Permissions))
			}
			h.sweep(t)
			switch scenario {
			case "later link":
				link(owner)
			case "reassigned", "relinked":
				require.Equal(t, 204, request(t, h.router, http.MethodDelete, myProfiles+"/1", "", guest, "").Code)
				if scenario == "reassigned" {
					link(owner)
				} else {
					link(user)
				}
			case "reenabled":
				require.NoError(t, h.db.SetRequestPermissions(t.Context(), user.ID, store.RequestPermissions{}))
				require.NoError(t, h.db.SetRequestPermissions(t.Context(), user.ID, user.Permissions))
			case "enabled after approval":
				require.NoError(t, h.db.SetRequestPermissions(t.Context(), user.ID, user.Permissions))
			}
			w := request(t, h.router, http.MethodPost, quickLogin+"/poll", body, cookie, "")
			require.Equal(t, http.StatusUnauthorized, w.Code)
			require.Empty(t, w.Result().Cookies())
			require.Equal(t, 1, q.logouts)
		})
	}
}

func TestQuickConnectRecoveryExpires(t *testing.T) {
	q := &quickServer{t: t}
	h := newProfileHarness(t, q)
	p := h.enable(t, "jellyfin", "https://home.test", "Family")
	cookie, body := h.startQuick(t, quickLink, p, h.owner)
	h.clock.advance(20 * time.Minute)
	h.sweep(t)
	h.pending(t, 0)
	require.Zero(t, q.exchanges)
	require.Equal(t, http.StatusGone, request(t, h.router, http.MethodPost, quickLink+"/poll", body, cookie, "").Code)
}

func TestQuickConnectSignInAfterRequesterReenabled(t *testing.T) {
	q := &quickServer{t: t, approved: true}
	h := newProfileHarness(t, q)
	p := h.enable(t, "jellyfin", "https://home.test", "Family")
	guest := h.guest(t)
	user, err := h.db.UserByUsername(t.Context(), "guest")
	require.NoError(t, err)
	require.NoError(t, h.db.LinkProfile(t.Context(), user, p, nativeProfile, "Alex"))
	require.NoError(t, h.db.SetRequestPermissions(t.Context(), user.ID, store.RequestPermissions{}))
	require.NoError(t, h.db.SetRequestPermissions(t.Context(), user.ID, user.Permissions))
	require.JSONEq(t, anonymousStatus, request(t, h.router, http.MethodGet, "/auth/status", "", guest, "").Body.String())
	cookie, body := h.startQuick(t, quickLogin, p, guest)
	h.sweep(t)
	require.Equal(t, 1, q.logouts)
	require.Equal(t, http.StatusUnauthorized, request(t, h.router, http.MethodGet, myProfiles, "", cookie, "").Code)
	w := request(t, h.router, http.MethodPost, quickLogin+"/poll", body, cookie, "")
	require.Equal(t, http.StatusOK, w.Code)
	fresh := cookieOf(w, cookie)
	require.NotEqual(t, guest.Value, fresh.Value)
	require.JSONEq(t, guestStatus, request(t, h.router, http.MethodGet, "/auth/status", "", fresh, "").Body.String())
	require.Equal(t, http.StatusUnauthorized, request(t, h.router, http.MethodGet, myProfiles, "", guest, "").Code)
}

func TestQuickConnectCommitCannotRestoreLoggedOutSession(t *testing.T) {
	q := &quickServer{t: t}
	h := newProfileHarness(t, q)
	p := h.enable(t, "jellyfin", "https://home.test", "Family")
	guest := h.guest(t)
	// Hold the handler response until logout completes, just before scs commits.
	start := h.auth.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		buffer := httptest.NewRecorder()
		http.StripPrefix("/auth", h.auth.PublicRoutes()).ServeHTTP(buffer, r)
		assert.Equal(t, http.StatusCreated, buffer.Code)
		out := request(t, h.router, http.MethodPost, "/api/household/sign-out", "", guest, "")
		assert.Equal(t, http.StatusNoContent, out.Code)
		w.WriteHeader(buffer.Code)
	}))
	request(t, start, http.MethodPost, quickLink, `{"provider":"`+p.ID+`"}`, guest, "")
	require.Equal(t, http.StatusUnauthorized, request(t, h.router, http.MethodGet, myProfiles, "", guest, "").Code)
	q.approved = true
	h.sweep(t)
	require.Equal(t, 1, q.logouts)
	h.pending(t, 0)
}

func TestQuickConnectPollDisconnectBeforeConsumption(t *testing.T) {
	q := &quickServer{t: t, approved: true}
	h := newProfileHarness(t, q)
	p := h.enable(t, "jellyfin", "https://home.test", "Family")
	cookie, body := h.startQuick(t, quickLink, p, h.owner)
	h.sweep(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	q.cancelPoll = cancel
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, quickLink+"/poll", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(cookie)
	h.router.ServeHTTP(httptest.NewRecorder(), req)
	require.ErrorIs(t, ctx.Err(), context.Canceled)
	require.JSONEq(t, noProfiles, request(t, h.router, http.MethodGet, myProfiles, "", cookie, "").Body.String())
	q.cancelPoll = nil
	require.Equal(t, http.StatusNoContent, request(t, h.router, http.MethodPost, quickLink+"/poll", body, cookie, "").Code)
	require.Equal(t, 1, q.logouts)
}
