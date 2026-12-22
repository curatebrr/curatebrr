// SPDX-License-Identifier: GPL-2.0-or-later

package auth_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/auth"
	"github.com/curatebrr/curatebrr/internal/store"
	"github.com/curatebrr/curatebrr/internal/store/storetest"
)

const (
	providerSettings = "/api/auth/profile-providers"
	publicProviders  = "/auth/profile-providers"
	myProfiles       = "/auth/profiles"
	observerID       = "ed88884265c2475298f60b08ebb5d76f"
)

type profileHarness struct {
	db        *store.Store
	auth      auth.Service
	router    http.Handler
	clock     *clock
	log       *lockedLog
	owner     *http.Cookie
	publicURL string
	dbPath    string
}

func newProfileHarness(t *testing.T, transport http.RoundTripper) *profileHarness {
	t.Helper()
	path := filepath.Join(t.TempDir(), "profiles.db")
	db, err := storetest.Open(t.Context(), path)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	h := &profileHarness{db: db, dbPath: path, clock: &clock{now: time.Now()}, log: &lockedLog{}, publicURL: "https://example.com"}
	h.restart(transport)
	h.owner = setup(t, h.router)
	return h
}

func (h *profileHarness) restart(transport http.RoundTripper) {
	a := auth.New(h.db, false, auth.WithTransport(transport), auth.WithClock(h.clock.Now), auth.WithLogger(zerolog.New(h.log)),
		auth.WithQuickCleanup(), auth.WithPublicURL(h.publicURL))
	r := chi.NewRouter()
	r.Use(a.Middleware)
	r.Mount("/auth", a.PublicRoutes())
	r.Mount("/api/auth", a.RequireOwner(a.ProtectedRoutes()))
	r.With(a.RequireRequester).Post("/api/household/sign-out", a.RequesterSignOut)
	h.router, h.auth = r, a
}

func (h *profileHarness) connection(t *testing.T, kind, baseURL, label string) store.Connection {
	t.Helper()
	credential := "connection-token"
	if kind == "emby" {
		credential = observerID + ":" + credential
	}
	c, err := h.db.CreateConnection(t.Context(), store.Connection{Kind: kind, Name: "Private " + label, URL: baseURL}, credential)
	require.NoError(t, err)
	return c
}

func (h *profileHarness) enable(t *testing.T, kind, baseURL, label string) store.ProfileProvider {
	t.Helper()
	c := h.connection(t, kind, baseURL, label)
	w := request(t, h.router, http.MethodPut, providerSettings+"/"+c.ID, `{"label":"`+label+`","allowHTTP":false}`, h.owner, "")
	require.Equal(t, http.StatusNoContent, w.Code, w.Body.String())
	providers, err := h.db.ProfileProviders(t.Context())
	require.NoError(t, err)
	for _, p := range providers {
		if p.ConnectionID == c.ID {
			return p
		}
	}
	t.Fatal("missing enabled provider")
	return store.ProfileProvider{}
}

func (h *profileHarness) guest(t *testing.T) *http.Cookie {
	t.Helper()
	w := request(t, h.router, http.MethodPost, requestersPath, newRequester, h.owner, "")
	require.Equal(t, http.StatusCreated, w.Code)
	w = request(t, h.router, http.MethodPost, "/auth/sign-in", guestSignIn, nil, "")
	require.Equal(t, http.StatusOK, w.Code)
	return w.Result().Cookies()[0]
}

const (
	homeBase      = "https://home.test/emby"
	cabinBase     = "https://cabin.test/emby"
	homeServer    = "7846a48d6fd747d78f9e8c45b26b2829"
	cabinServer   = "a98276aa0b314c43901850a0468e491f"
	nativeProfile = "abc9c95671de42b1b685bef02afc66ff"
	deviceToken   = "temporary-device-token"
	nativePass    = "temporary-passphrase"
)

// Each password submission must create its own device on just the chosen host.
// Connection authentication is separate from proof of the user's profile.
type profileUpstream struct {
	t            *testing.T
	homeID       string
	profileID    string
	fault        string
	logoutHook   func()
	identityHook func()
	requests     int
	submitted    []string
	devices      []string
	logouts      []string
}

func newProfileUpstream(t *testing.T) *profileUpstream {
	return &profileUpstream{t: t, homeID: homeServer, profileID: nativeProfile}
}

func (u *profileUpstream) RoundTrip(r *http.Request) (*http.Response, error) {
	t := u.t
	u.requests++
	w := httptest.NewRecorder()
	write := func(value any) { require.NoError(t, json.NewEncoder(w).Encode(value)) }
	require.False(t, strings.Contains(r.URL.String(), nativePass) || strings.Contains(r.URL.String(), deviceToken))
	id := u.homeID
	switch r.URL.Host {
	case "cabin.test":
		id = cabinServer
	case "home.test", "127.0.0.1", "jellyfin.test":
	default:
		t.Fatal("unexpected request to a non-fixture host")
	}
	if r.Body != nil {
		defer r.Body.Close()
	}
	token := r.Header.Get("X-Emby-Token")
	switch r.URL.Path {
	case "/jellyfin/QuickConnect/Initiate":
		_, rest, _ := strings.Cut(r.Header.Get("Authorization"), `DeviceId="`)
		device, _, _ := strings.Cut(rest, `"`)
		write(map[string]string{"DeviceId": device, "Code": "123456", "Secret": "disposable-challenge"})
	case "/jellyfin/System/Info":
		require.Equal(t, `MediaBrowser Token="connection-token"`, r.Header.Get("Authorization"))
		write(map[string]string{"Id": id, "ProductName": "Jellyfin Server", "Version": "12.4.0"})
	case "/emby/System/Info":
		if u.identityHook != nil {
			u.identityHook()
		}
		require.Equal(t, "connection-token", token)
		if u.fault == "offline" {
			w.WriteHeader(http.StatusBadGateway)
			write("private server error")
		} else {
			write(map[string]string{"Id": id, "Version": "4.10.3.0"})
		}
	case "/emby/Users/" + observerID:
		require.Equal(t, "connection-token", token)
		write(map[string]any{"Id": observerID, "ServerId": id, "Policy": map[string]any{
			"IsAdministrator": false, "EnableAllFolders": false, "EnabledFolders": []string{},
		}})
	default:
		u.device(r, w, id, write)
	}
	return w.Result(), nil
}

func (u *profileUpstream) device(r *http.Request, w *httptest.ResponseRecorder, server string, write func(any)) {
	t := u.t
	_, rest, ok := strings.Cut(r.Header.Get("X-Emby-Authorization"), `DeviceId="`)
	require.True(t, ok)
	device, _, _ := strings.Cut(rest, `"`)
	require.NotEmpty(t, device)
	session := map[string]string{"Id": "session", "DeviceId": device, "UserId": u.profileID, "ServerId": server}
	user := map[string]any{"Id": u.profileID, "Name": "Guest", "ServerId": server, "HasPassword": true,
		"HasConfiguredPassword": true, "Policy": map[string]bool{"IsDisabled": u.fault == "disabled", "IsAdministrator": true}}
	if r.URL.Path == "/emby/Users/AuthenticateByName" {
		require.Equal(t, http.MethodPost, r.Method)
		require.Empty(t, r.Header.Get("X-Emby-Token"))
		var form map[string]string
		require.NoError(t, json.NewDecoder(r.Body).Decode(&form))
		require.True(t, len(form) == 2 && form["Username"] == "guest" && form["Pw"] == nativePass)
		require.NotContains(t, u.devices, device)
		u.submitted = append(u.submitted, r.URL.Host)
		u.devices = append(u.devices, device)
		switch u.fault {
		case "redirect":
			w.Header().Set("Location", "https://elsewhere.invalid/emby/Users/AuthenticateByName")
			w.WriteHeader(http.StatusTemporaryRedirect)
		case "denied":
			w.WriteHeader(http.StatusUnauthorized)
			write("private server error " + nativePass)
		default:
			write(map[string]any{"AccessToken": deviceToken, "SessionInfo": session, "User": user, "ServerId": server})
		}
		return
	}
	require.Equal(t, deviceToken, r.Header.Get("X-Emby-Token"))
	require.Equal(t, u.devices[len(u.devices)-1], device)
	switch r.URL.Path {
	case "/emby/Users/" + u.profileID:
		write(user)
	case "/emby/Sessions":
		require.Equal(t, device, r.URL.Query().Get("DeviceId"))
		write([]map[string]string{session})
	case "/emby/Sessions/Logout":
		require.Equal(t, http.MethodPost, r.Method)
		u.logouts = append(u.logouts, device)
		if u.logoutHook != nil {
			u.logoutHook()
		}
		if u.fault == "logout" {
			w.WriteHeader(http.StatusBadGateway)
		} else {
			w.WriteHeader(http.StatusNoContent)
		}
	default:
		t.Fatal("unexpected device endpoint")
	}
}
