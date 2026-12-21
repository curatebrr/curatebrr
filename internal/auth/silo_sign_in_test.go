// SPDX-License-Identifier: GPL-2.0-or-later

package auth_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/store"
)

const (
	siloLink     = "/auth/profiles/silo"
	siloLogin    = "/auth/sign-in/silo"
	siloServer   = "1dd74841-e65d-4043-bc86-15bf49feb258"
	siloCompatID = "b2d9e6c9-1237-5add-a687-5dae547ece33"
	// siloBackend is a private address only curatebrr reaches; siloWeb is the
	// public address Silo advertises for people.
	siloBackend = "http://silo:8080"
	siloWeb     = "https://silo.example.com"
)

type siloProfile struct {
	name   string
	hasPIN bool
}

// siloServerFake answers like Silo build-1353: native identity and settings on
// the connection's address, Quick Connect on the Jellyfin-compatible address it
// advertises, with UUID user IDs and no device or session in the login. Unless
// noWeb, it advertises siloWeb as its public address. A profile of the key's
// account approves with the user ID Silo derives from its native IDs, unless
// foreign: then an account elsewhere, named to look like it, approves.
type siloServerFake struct {
	t          *testing.T
	compat     string
	noWeb      bool
	account    string
	profiles   []siloProfile
	approve    string // the Jellyfin-compatible user name of the approving profile
	foreign    bool
	edits      map[string]int // changes to each profile by name, which advance its updated_at
	onProfiles func()
	device     string
	exchanges  int
	logouts    int
	plainHTTP  int
}

func (f *siloServerFake) userID(name string) string {
	for i, p := range f.profiles {
		if !f.foreign && (name == f.account && strings.EqualFold(p.name, f.account) || name == f.account+"#"+p.name) {
			return uuid.NewSHA1(uuid.MustParse("3dfcc388-bf95-5572-bc16-7f1a375992dd"), []byte("1:"+string(rune('a'+i)))).String()
		}
	}
	return map[string]string{
		"soren": "42226dfe-c144-591c-a746-f3676be7beac", "soren#Kid": "7a010777-fbef-5a92-bd0a-8df03a9b4aa2",
		"soren#Partner": "0b4f9a3e-62a1-5f47-9a55-2a8e0c51d1f0", "other#Soren": "e3a1c0de-1111-5222-8333-444455556666",
		"soren#Soren": "5d0c2a52-7d9b-5e0e-9c1e-2f3a4b5c6d7e",
	}[name]
}

func (f *siloServerFake) RoundTrip(r *http.Request) (*http.Response, error) {
	t := f.t
	w := httptest.NewRecorder()
	reply := func(v any) { require.NoError(t, json.NewEncoder(w).Encode(v)) }
	require.NotContains(t, r.URL.String(), challengeSecret)
	if r.URL.Host == "silo:8080" || r.URL.Host == "silo.test" {
		require.Equal(t, "Bearer connection-token", r.Header.Get("Authorization"), "native calls use only the connection's key")
		switch r.URL.Path {
		case "/api/v2/system/identity":
			reply(map[string]string{"server_id": siloServer})
		case "/api/v2/auth/device/capability":
			reply(map[string]any{"jellyfin_quick_connect": true})
		case "/api/v2/system/connections":
			endpoints := []map[string]string{}
			if !f.noWeb {
				endpoints = append(endpoints, map[string]string{"kind": "public", "url": siloWeb + "/"})
			}
			reply(map[string]any{"state": "available", "server_id": siloServer, "endpoints": endpoints})
		case "/api/v2/compat/connect-info":
			reply(map[string]any{"jellyfin": map[string]any{"enabled": true, "public_url": f.compat}})
		case "/api/v2/account/me":
			reply(map[string]string{"id": "1", "username": f.account})
		case "/api/v2/profiles":
			if f.onProfiles != nil {
				f.onProfiles()
			}
			items := make([]map[string]any, 0, len(f.profiles))
			for i, p := range f.profiles {
				updated := fmt.Sprintf("2026-12-20T05:%02d:00.000Z", f.edits[p.name])
				items = append(items, map[string]any{"id": string(rune('a' + i)), "name": p.name, "has_pin": p.hasPIN, "updated_at": updated})
			}
			reply(map[string]any{"items": items})
		default:
			t.Errorf("unexpected native Silo request %s", r.URL.Path)
		}
		return w.Result(), nil
	}
	advertised, err := url.Parse(f.compat)
	require.NoError(t, err)
	require.Equal(t, advertised.Hostname(), r.URL.Hostname(), "Quick Connect uses only the address Silo advertises")
	if r.URL.Scheme == "http" && r.URL.Path != "/System/Info/Public" {
		f.plainHTTP++
	}
	_, rest, _ := strings.Cut(r.Header.Get("Authorization"), `DeviceId="`)
	device, _, _ := strings.Cut(rest, `"`)
	user := map[string]any{"Id": f.userID(f.approve), "Name": f.approve, "ServerId": siloCompatID, "HasPassword": true, "Policy": map[string]bool{"IsDisabled": false}}
	switch r.URL.Path {
	case "/System/Info/Public":
		reply(map[string]string{"Id": siloCompatID, "ServerName": "Silo", "ProductName": "Jellyfin Server"})
	case "/QuickConnect/Initiate":
		require.Equal(t, http.MethodPost, r.Method)
		f.device = device
		reply(map[string]any{"Code": "123456", "Secret": challengeSecret, "DeviceId": device, "Authenticated": false})
	case "/Users/AuthenticateWithQuickConnect":
		f.exchanges++
		require.Equal(t, f.device, device)
		if f.approve == "" {
			w.WriteHeader(http.StatusNotFound)
			break
		}
		reply(map[string]any{"AccessToken": deviceToken, "ServerId": siloCompatID, "User": user,
			"SessionInfo": map[string]any{"Id": nil, "DeviceId": nil, "UserId": f.userID(f.approve), "ServerId": siloCompatID}})
	case "/Users/Me":
		require.Contains(t, r.Header.Get("Authorization"), deviceToken)
		reply(user)
	case "/Sessions/Logout":
		require.Contains(t, r.Header.Get("Authorization"), deviceToken)
		f.logouts++
		w.WriteHeader(http.StatusNoContent)
	default:
		t.Errorf("unexpected Jellyfin-compatible request %s", r.URL.Path)
	}
	return w.Result(), nil
}

func (h *profileHarness) enableSilo(t *testing.T) store.ProfileProvider {
	t.Helper()
	return h.enable(t, "silo", siloBackend, "Silo")
}

func (h *profileHarness) startSilo(t *testing.T, path string, p store.ProfileProvider, cookie *http.Cookie) (*http.Cookie, string) {
	t.Helper()
	w := request(t, h.router, http.MethodPost, path, `{"provider":"`+p.ID+`"}`, cookie, "")
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	require.NotContains(t, w.Body.String(), challengeSecret)
	var challenge struct{ Attempt, ApproveURL string }
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &challenge))
	require.Equal(t, siloWeb+"/activate?code=123456", challenge.ApproveURL)
	return cookieOf(w, cookie), `{"attempt":"` + challenge.Attempt + `"}`
}

func (h *profileHarness) finishSilo(t *testing.T, path string, cookie *http.Cookie, body string) *httptest.ResponseRecorder {
	t.Helper()
	h.sweep(t)
	return request(t, h.router, http.MethodPost, path+"/poll", body, cookie, "")
}

func TestSiloProfileSignIn(t *testing.T) {
	f := &siloServerFake{t: t, compat: "https://compat.silo.test", account: "soren", profiles: []siloProfile{{"soren", true}, {"Kid", false}, {"Partner", false}}}
	h := newProfileHarness(t, f)
	p := h.enableSilo(t)
	assert.Equal(t, siloServer, p.ServerID, "the installation is Silo's native identity, not the shared compat ID")

	guest := h.guest(t)
	cookie, body := h.startSilo(t, siloLink, p, guest)
	f.approve = "soren#Kid"
	require.Equal(t, http.StatusNoContent, h.finishSilo(t, siloLink, cookie, body).Code)
	user, err := h.db.UserByUsername(t.Context(), "guest")
	require.NoError(t, err)
	links, err := h.db.ProfileLinks(t.Context(), user.ID)
	require.NoError(t, err)
	require.Equal(t, []store.ProfileLink{{ID: links[0].ID, Kind: "silo", ServerID: siloServer, Name: "soren#Kid"}}, links)
	accounts, err := h.db.LinkedAccounts(t.Context(), user.ID)
	require.NoError(t, err)
	assert.Empty(t, accounts, "a Silo profile link covers no viewers and forms no person")
	require.Equal(t, 204, request(t, h.router, http.MethodPost, "/api/household/sign-out", "", cookie, "").Code)

	for _, tc := range []struct {
		name, approve string
		status        int
	}{
		{"another profile on the same account", "soren#Partner", http.StatusUnauthorized},
		{"a profile nobody linked", "other#Soren", http.StatusUnauthorized},
		{"the linked profile", "soren#Kid", http.StatusOK},
	} {
		f.approve = ""
		cookie, body := h.startSilo(t, siloLogin, p, nil)
		f.approve = tc.approve
		w := h.finishSilo(t, siloLogin, cookie, body)
		require.Equal(t, tc.status, w.Code, tc.name)
		session := cookieOf(w, cookie)
		if tc.status != http.StatusOK {
			assert.JSONEq(t, anonymousStatus, request(t, h.router, http.MethodGet, "/auth/status", "", session, "").Body.String(), tc.name)
			continue
		}
		assert.JSONEq(t, `{"username":"guest"}`, w.Body.String())
		assert.Equal(t, 30*24*60*60, session.MaxAge, "a Silo sign-in lasts 30 days")
		assert.JSONEq(t, guestStatus, request(t, h.router, http.MethodGet, "/auth/status", "", session, "").Body.String())
		assert.Equal(t, 403, request(t, h.router, http.MethodGet, "/api/auth/me", "", session, "").Code, "a requester stays a requester")
		require.Equal(t, 204, request(t, h.router, http.MethodPost, "/api/household/sign-out", "", session, "").Code)
		assert.JSONEq(t, anonymousStatus, request(t, h.router, http.MethodGet, "/auth/status", "", session, "").Body.String())
	}
	h.pending(t, 0)
	assert.Equal(t, f.exchanges, f.logouts, "every Silo login curatebrr receives is signed out")
	_, err = h.db.UserByUsername(t.Context(), "soren#Partner")
	require.ErrorIs(t, err, store.ErrUserNotFound, "an unlinked profile creates no user")
}

func TestSiloOwnerProfileNeedsProtection(t *testing.T) {
	for _, tc := range []struct {
		name     string
		account  string
		profiles []siloProfile
		approve  string
		foreign  bool
		linked   bool
	}{
		{"the account's only profile", "soren", []siloProfile{{"soren", false}}, "soren", false, true},
		{"a PIN on a shared account", "soren", []siloProfile{{"soren", true}, {"Kid", false}}, "soren", false, true},
		{"no PIN on a shared account", "soren", []siloProfile{{"soren", false}, {"Kid", false}}, "soren", false, false},
		{"the account-named profile in another case", "soren", []siloProfile{{"Soren", true}, {"Kid", false}}, "soren", false, true},
		{"another account the connection cannot see", "soren", []siloProfile{{"soren", true}}, "other#Soren", false, false},
		{"a same-named profile on another account", "other", []siloProfile{{"Soren", true}, {"Kid", false}}, "soren#Soren", false, false},
		{"another account named after a protected profile", "soren", []siloProfile{{"Soren", true}, {"Kid", false}}, "soren#Soren", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &siloServerFake{t: t, compat: "https://compat.silo.test", account: tc.account, profiles: tc.profiles, foreign: tc.foreign}
			h := newProfileHarness(t, f)
			p := h.enableSilo(t)
			cookie, body := h.startSilo(t, siloLink, p, h.owner)
			f.approve = tc.approve
			w := h.finishSilo(t, siloLink, cookie, body)
			if !tc.linked {
				require.Equal(t, http.StatusForbidden, w.Code)
				assert.Contains(t, w.Body.String(), "PIN")
				require.JSONEq(t, noProfiles, request(t, h.router, http.MethodGet, myProfiles, "", h.owner, "").Body.String())
				return
			}
			require.Equal(t, http.StatusNoContent, w.Code, w.Body.String())
			require.Equal(t, 204, request(t, h.router, http.MethodPost, "/api/auth/sign-out", "", h.owner, "").Code)

			signIn := func() *httptest.ResponseRecorder {
				f.approve = ""
				cookie, body := h.startSilo(t, siloLogin, p, nil)
				f.approve = tc.approve
				w := h.finishSilo(t, siloLogin, cookie, body)
				if w.Code == http.StatusOK {
					session := cookieOf(w, cookie)
					assert.Equal(t, 200, request(t, h.router, http.MethodGet, "/api/auth/me", "", session, "").Code)
					require.Equal(t, 204, request(t, h.router, http.MethodPost, "/api/auth/sign-out", "", session, "").Code)
				}
				return w
			}
			require.Equal(t, http.StatusOK, signIn().Code)
			f.profiles = append(f.profiles, siloProfile{"Guest", false})
			f.profiles[0].hasPIN = false
			require.Equal(t, http.StatusUnauthorized, signIn().Code)
			assert.Equal(t, f.exchanges, f.logouts)
		})
	}
}

func TestSiloOwnerApprovalNeedsPINThroughout(t *testing.T) {
	for _, tc := range []struct {
		name   string
		during func(f *siloServerFake)
		before func(f *siloServerFake)
		status int
	}{
		{"nothing changes", nil, nil, http.StatusOK},
		{"another profile changes", func(f *siloServerFake) { f.edits["Kid"]++ }, nil, http.StatusOK},
		{"PIN set after an approval made without one", func(f *siloServerFake) {
			f.profiles[0].hasPIN = true
			f.edits["soren"]++
		}, func(f *siloServerFake) {
			f.profiles[0].hasPIN = false
			f.edits["soren"]++
		}, http.StatusUnauthorized},
		{"PIN cleared and set again", func(f *siloServerFake) { f.edits["soren"] += 2 }, nil, http.StatusUnauthorized},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &siloServerFake{t: t, compat: "https://compat.silo.test", account: "soren", profiles: []siloProfile{{"soren", true}, {"Kid", false}}, edits: map[string]int{}}
			h := newProfileHarness(t, f)
			p := h.enableSilo(t)
			cookie, body := h.startSilo(t, siloLink, p, h.owner)
			f.approve = "soren"
			require.Equal(t, http.StatusNoContent, h.finishSilo(t, siloLink, cookie, body).Code)
			require.Equal(t, 204, request(t, h.router, http.MethodPost, "/api/auth/sign-out", "", h.owner, "").Code)

			f.approve = ""
			if tc.before != nil {
				tc.before(f)
			}
			cookie, body = h.startSilo(t, siloLogin, p, nil)
			f.approve = "soren"
			if tc.during != nil {
				tc.during(f)
			}
			w := h.finishSilo(t, siloLogin, cookie, body)
			require.Equal(t, tc.status, w.Code, w.Body.String())
			assert.Equal(t, f.exchanges, f.logouts)
		})
	}
}

func TestSiloSignInSettings(t *testing.T) {
	for _, tc := range []struct {
		name, connection, compat string
		noWeb, allowHTTP         bool
		status                   int
		insecure                 bool
	}{
		{"private backend, HTTPS public addresses", siloBackend, "https://compat.silo.test", false, false, http.StatusNoContent, false},
		{"HTTP compat address needs consent", siloBackend, "http://compat.silo.test:8096", false, false, http.StatusBadRequest, false},
		{"HTTP compat address allowed", siloBackend, "http://compat.silo.test:8096", false, true, http.StatusNoContent, true},
		{"no public address, private backend", siloBackend, "https://compat.silo.test", true, true, http.StatusBadRequest, false},
		{"no public address, HTTPS connection", "https://silo.test", "https://compat.silo.test", true, false, http.StatusBadRequest, false},
		{"unreachable loopback default", siloBackend, "http://127.0.0.1:8096", false, true, http.StatusBadGateway, false},
		{"loopback reachable on the same host", siloBackend, "http://127.0.0.1:8097", false, true, http.StatusNoContent, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &siloServerFake{t: t, compat: tc.compat, noWeb: tc.noWeb, account: "soren"}
			h := newProfileHarness(t, &loopbackRefusal{f})
			c := h.connection(t, "silo", tc.connection, "Silo")
			body := fmt.Sprintf(`{"label":"Silo","allowHTTP":%t}`, tc.allowHTTP)
			w := request(t, h.router, http.MethodPut, providerSettings+"/"+c.ID, body, h.owner, "")
			require.Equal(t, tc.status, w.Code, w.Body.String())
			if tc.noWeb {
				require.Contains(t, w.Body.String(), "Public URL")
				require.NotContains(t, w.Body.String(), "silo")
			}
			if tc.status != http.StatusNoContent {
				return
			}
			w = request(t, h.router, http.MethodGet, "/auth/profile-providers", "", nil, "")
			require.Equal(t, http.StatusOK, w.Code, w.Body.String())
			var listed struct{ Items []struct{ Insecure bool } }
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &listed))
			require.Len(t, listed.Items, 1)
			require.Equal(t, tc.insecure, listed.Items[0].Insecure)
		})
	}
}

// loopbackRefusal stands in for curatebrr on another host than a Silo still on
// its loopback default, which only the same host reaches.
type loopbackRefusal struct{ next http.RoundTripper }

func (l *loopbackRefusal) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Host == "127.0.0.1:8096" {
		return nil, http.ErrServerClosed
	}
	return l.next.RoundTrip(r)
}

func TestSiloAbandonedApprovalIsSignedOut(t *testing.T) {
	f := &siloServerFake{t: t, compat: "https://compat.silo.test", account: "soren", profiles: []siloProfile{{"soren", true}}}
	h := newProfileHarness(t, f)
	p := h.enableSilo(t)
	h.startSilo(t, siloLink, p, h.owner)
	h.restart(f)
	f.approve = "soren"
	h.sweep(t)
	h.pending(t, 0)
	assert.Equal(t, 1, f.exchanges)
	assert.Equal(t, 1, f.logouts)
	require.JSONEq(t, noProfiles, request(t, h.router, http.MethodGet, myProfiles, "", h.owner, "").Body.String())
}

func TestSiloOwnerRevokedDuringCheck(t *testing.T) {
	for _, revoke := range []string{"unlink", "disable"} {
		t.Run(revoke, func(t *testing.T) {
			f := &siloServerFake{t: t, compat: "https://compat.silo.test", account: "soren", profiles: []siloProfile{{"soren", true}, {"Kid", false}}}
			h := newProfileHarness(t, f)
			p := h.enableSilo(t)
			cookie, body := h.startSilo(t, siloLink, p, h.owner)
			f.approve = "soren"
			require.Equal(t, http.StatusNoContent, h.finishSilo(t, siloLink, cookie, body).Code)
			var links struct{ Items []struct{ ID int } }
			require.NoError(t, json.Unmarshal(request(t, h.router, http.MethodGet, myProfiles, "", h.owner, "").Body.Bytes(), &links))
			require.Len(t, links.Items, 1)

			f.approve = ""
			cookie, body = h.startSilo(t, siloLogin, p, nil)
			f.approve = "soren"
			f.onProfiles = func() {
				f.onProfiles = nil
				path := fmt.Sprintf("%s/%d", myProfiles, links.Items[0].ID)
				if revoke == "disable" {
					path = providerSettings + "/" + p.ConnectionID
				}
				require.Equal(t, http.StatusNoContent, request(t, h.router, http.MethodDelete, path, "", h.owner, "").Code)
			}
			w := h.finishSilo(t, siloLogin, cookie, body)
			require.Equal(t, http.StatusUnauthorized, w.Code, w.Body.String())
			assert.JSONEq(t, anonymousStatus, request(t, h.router, http.MethodGet, "/auth/status", "", cookieOf(w, cookie), "").Body.String())
		})
	}
}

func TestSiloExchangeStaysOnCheckedAddress(t *testing.T) {
	f := &siloServerFake{t: t, compat: "https://compat.silo.test", account: "soren", profiles: []siloProfile{{"soren", true}}}
	h := newProfileHarness(t, f)
	p := h.enableSilo(t)
	cookie, body := h.startSilo(t, siloLogin, p, nil)
	f.compat = "http://compat.silo.test"
	f.approve = "soren"
	w := h.finishSilo(t, siloLogin, cookie, body)
	assert.NotEqual(t, http.StatusOK, w.Code, w.Body.String())
	assert.Zero(t, f.plainHTTP, "neither the challenge nor its login went over HTTP")
	h.pending(t, 0)
	assert.Equal(t, 1, f.exchanges)
	assert.Equal(t, 1, f.logouts)
}

func TestSiloAttemptPollsOnlyAsSilo(t *testing.T) {
	f := &siloServerFake{t: t, compat: "https://compat.silo.test", account: "soren", profiles: []siloProfile{{"soren", true}}}
	h := newProfileHarness(t, f)
	p := h.enableSilo(t)
	cookie, body := h.startSilo(t, siloLink, p, h.owner)
	f.approve = "soren"
	h.sweep(t)
	w := request(t, h.router, http.MethodPost, "/auth/profiles/jellyfin/poll", body, cookie, "")
	require.Equal(t, http.StatusGone, w.Code, w.Body.String())
	require.JSONEq(t, noProfiles, request(t, h.router, http.MethodGet, myProfiles, "", h.owner, "").Body.String())
}

func TestSiloCancelSkipsPairingWithdrawal(t *testing.T) {
	f := &siloServerFake{t: t, compat: "https://compat.silo.test", account: "soren", profiles: []siloProfile{{"soren", true}}}
	h := newProfileHarness(t, f)
	p := h.enableSilo(t)
	cookie, _ := h.startSilo(t, siloLogin, p, nil)
	require.Equal(t, http.StatusNoContent, request(t, h.router, http.MethodPost, "/auth/sign-in/cancel", "", cookie, "").Code)
	f.approve = "soren"
	h.sweep(t)
	h.pending(t, 0)
	assert.Equal(t, f.exchanges, f.logouts)
	assert.NotContains(t, h.log.String(), `"action":"withdraw"`)
}
