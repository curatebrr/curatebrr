// SPDX-License-Identifier: GPL-2.0-or-later

package connections_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/connections"
	"github.com/curatebrr/curatebrr/internal/health"
	"github.com/curatebrr/curatebrr/internal/profile"
	"github.com/curatebrr/curatebrr/internal/store"
	"github.com/curatebrr/curatebrr/internal/store/storetest"
)

const (
	loginServer   = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	loginPassword = "private-password"
	filmsFolder   = "11111111111111111111111111111111"
	secretFolder  = "22222222222222222222222222222222"
)

var (
	tokenHeader  = regexp.MustCompile(`Token="([^"]+)"`)
	deviceHeader = regexp.MustCompile(` Device="([^"]+)"`)
)

// loginLab is one server with an administrator, a restricted viewer and
// tokens that stop working once they sign out.
type loginLab struct {
	t            *testing.T
	kind         string
	users        map[string]string // name to profile ID
	active       map[string]string // token to profile ID
	issued       []string
	devices      map[string]string // token to device name
	refuseLogout bool
	refuseViews  bool
	otherServer  bool
	db           *store.Store
	log          bytes.Buffer
	router       http.Handler
}

func (l *loginLab) RoundTrip(r *http.Request) (*http.Response, error) {
	reply := func(code int, value any) (*http.Response, error) {
		data, err := json.Marshal(value)
		require.NoError(l.t, err)
		return &http.Response{StatusCode: code, Body: io.NopCloser(bytes.NewReader(data))}, nil
	}
	token := r.Header.Get("X-Emby-Token")
	if found := tokenHeader.FindStringSubmatch(r.Header.Get("Authorization")); found != nil {
		token = found[1]
	}
	path := strings.TrimPrefix(r.URL.Path, "/base/")
	if path == "Users/AuthenticateByName" {
		var body struct{ Username, Pw string }
		require.NoError(l.t, json.NewDecoder(r.Body).Decode(&body))
		id := l.users[body.Username]
		if id == "" || body.Pw != loginPassword {
			return reply(http.StatusUnauthorized, nil)
		}
		token = fmt.Sprintf("issued-%d", len(l.issued))
		l.issued = append(l.issued, token)
		l.active[token] = id
		l.devices[token] = deviceHeader.FindStringSubmatch(r.Header.Get("Authorization") + r.Header.Get("X-Emby-Authorization"))[1]
		server := loginServer
		if l.otherServer {
			server = secretFolder
		}
		return reply(http.StatusOK, map[string]any{"AccessToken": token, "ServerId": server, "User": map[string]any{"Id": id, "ServerId": loginServer}})
	}
	id := l.active[token]
	if id == "" {
		return reply(http.StatusUnauthorized, nil)
	}
	admin := id == l.users["keeper"]
	folders := []map[string]string{{"Id": filmsFolder, "Guid": filmsFolder, "ServerId": loginServer, "Name": "Films", "Type": "CollectionFolder"}}
	switch path {
	case "Sessions/Logout":
		if l.refuseLogout {
			return reply(http.StatusServiceUnavailable, nil)
		}
		delete(l.active, token)
		return reply(http.StatusNoContent, nil)
	case "System/Info":
		return reply(http.StatusOK, map[string]string{"Id": loginServer, "Version": "1.0", "ProductName": "Jellyfin Server"})
	case "Users/Me", "Users/" + id:
		name := "Mara"
		if admin {
			name = "keeper"
		}
		return reply(http.StatusOK, map[string]any{"Id": id, "ServerId": loginServer, "Name": name,
			"Policy": map[string]any{"IsAdministrator": admin, "EnableAllFolders": admin, "EnabledFolders": []string{filmsFolder}}})
	case "UserViews", "Users/" + id + "/Views":
		if l.refuseViews {
			return reply(http.StatusServiceUnavailable, nil)
		}
		return reply(http.StatusOK, map[string]any{"Items": folders})
	case "Library/MediaFolders":
		require.True(l.t, admin)
		if l.refuseViews {
			return reply(http.StatusServiceUnavailable, nil)
		}
		folders = append(folders, map[string]string{"Id": secretFolder, "Guid": secretFolder, "ServerId": loginServer, "Name": "Secret", "Type": "CollectionFolder"})
		return reply(http.StatusOK, map[string]any{"Items": folders})
	}
	l.t.Fatalf("unexpected %s %s", r.Method, path)
	return nil, nil
}

func (l *loginLab) tokens() []string {
	var active []string
	for _, token := range append([]string{"supplied"}, l.issued...) {
		if l.active[token] != "" {
			active = append(active, token)
		}
	}
	return active
}

func newLoginLab(t *testing.T, kind string) *loginLab {
	lab := &loginLab{t: t, kind: kind, users: map[string]string{"keeper": strings.Repeat("b", 32), "Mara": strings.Repeat("c", 32)}, devices: map[string]string{}}
	lab.active = map[string]string{"supplied": lab.users["Mara"]}
	db, err := storetest.Open(t.Context(), filepath.Join(t.TempDir(), "login.db"))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	lab.db = db
	logger := zerolog.New(&lab.log)
	remote := connections.HTTPRemote{Transport: lab, JellyfinTimeout: time.Second, EmbyTimeout: time.Second}
	lab.router = connections.New(db, remote, logger, connections.WithHealth(health.New(db, "", logger, lab))).Routes()
	return lab
}

func (l *loginLab) send(method, target string, fields map[string]any, want int) *httptest.ResponseRecorder {
	l.t.Helper()
	body := map[string]any{"kind": l.kind, "name": "Lab", "url": "https://lab.invalid/base", "uses": map[string]bool{"playback": true}, "selectedLibraries": []string{}}
	maps.Copy(body, fields)
	data, err := json.Marshal(body)
	require.NoError(l.t, err)
	w := l.request(method, target, string(data))
	require.Equal(l.t, want, w.Code, w.Body)
	for _, secret := range append([]string{loginPassword, "supplied", `"token"`}, l.issued...) {
		require.NotContains(l.t, w.Body.String(), secret)
		require.NotContains(l.t, fmt.Sprint(w.Header()), secret)
		require.NotContains(l.t, l.log.String(), secret)
	}
	return w
}

func (l *loginLab) request(method, target, body string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	request := httptest.NewRequestWithContext(l.t.Context(), method, target, strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	l.router.ServeHTTP(w, request)
	return w
}

func login(name, password string) map[string]string {
	return map[string]string{"username": name, "password": password}
}

func TestConnectionLogin(t *testing.T) {
	for _, kind := range []string{"jellyfin", "emby"} {
		t.Run(kind, func(t *testing.T) {
			ctx := t.Context()
			lab := newLoginLab(t, kind)
			db, log, send, mara := lab.db, &lab.log, lab.send, lab.users["Mara"]
			check := func(target, name string) (store.Account, map[string]string) {
				t.Helper()
				var result struct {
					Account   store.Account
					Libraries []store.Library
				}
				w := send("POST", target, map[string]any{"login": login(name, loginPassword)}, 200)
				require.Equal(t, "no-store", w.Header().Get("Cache-Control"))
				require.NoError(t, json.Unmarshal(w.Body.Bytes(), &result))
				ids := map[string]string{}
				for _, library := range result.Libraries {
					ids[library.Name] = library.ID
				}
				return result.Account, ids
			}

			require.Contains(t, send("POST", "/sign-in", map[string]any{"login": login("keeper", "wrong")}, 400).Body.String(), "sign_in_refused")
			send("POST", "/sign-in", nil, 400)
			created := profile.Login{DeviceID: "device", UserID: mara, Token: "forged"}
			for _, fields := range []map[string]any{
				{"credential": created.Credential()},
				{"credential": "supplied", "login": login("Mara", loginPassword)},
				{"kind": "plex", "login": login("Mara", loginPassword)},
			} {
				send("POST", "/", fields, 400)
			}
			require.Empty(t, lab.issued)

			account, libraries := check("/sign-in", "Mara")
			require.Equal(t, store.Account{Name: "Mara"}, account)
			require.Len(t, libraries, 1)
			account, libraries = check("/sign-in", "keeper")
			require.Equal(t, store.Account{Name: "keeper", Administrator: true, EveryProfile: true}, account)
			require.Len(t, libraries, 2)
			send("POST", "/", map[string]any{"login": login("keeper", loginPassword), "selectedLibraries": []string{"unknown"}}, 400)
			require.Equal(t, []string{"supplied"}, lab.tokens(), "checks and failed saves sign out")

			var saved store.Connection
			chosen := []string{libraries["Films"]}
			require.NoError(t, json.Unmarshal(send("POST", "/", map[string]any{"login": login("keeper", loginPassword), "selectedLibraries": chosen}, 201).Body.Bytes(), &saved))
			require.Equal(t, &account, saved.Account)
			require.Equal(t, chosen, saved.SelectedLibraries)
			first := lab.tokens()
			require.Len(t, first, 2)
			address := "/" + saved.ID
			_, credential, err := db.ConnectionWithCredential(ctx, saved.ID)
			require.NoError(t, err)
			kept, ok := profile.ParseLogin(credential)
			require.True(t, ok)
			require.Equal(t, first[1], kept.Token)
			require.NotContains(t, credential, loginPassword)

			w := send("PUT", address, map[string]any{"selectedLibraries": chosen}, 200)
			require.Empty(t, w.Header().Get("Curatebrr-Sign-Out"))
			require.Equal(t, first, lab.tokens(), "an edit without a login keeps the current one")
			check(address+"/sign-in", "Mara")
			require.Equal(t, first, lab.tokens(), "checking a new login keeps the saved one")

			w = send("PUT", address, map[string]any{"login": login("Mara", loginPassword)}, 200)
			require.Empty(t, w.Header().Get("Curatebrr-Sign-Out"))
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &saved))
			require.Equal(t, "Mara", saved.Account.Name)
			require.NotContains(t, lab.tokens(), first[1], "the replaced login signs out")

			supplied := "supplied"
			if kind == "emby" {
				supplied = mara + ":supplied"
			}
			w = send("PUT", address, map[string]any{"credential": supplied}, 200)
			require.Empty(t, w.Header().Get("Curatebrr-Sign-Out"))
			require.Equal(t, []string{"supplied"}, lab.tokens())
			w = send("PUT", address, map[string]any{"login": login("keeper", loginPassword)}, 200)
			require.Equal(t, "incomplete", w.Header().Get("Curatebrr-Sign-Out"))
			require.Empty(t, w.Header().Get("Curatebrr-Sign-Out-Device"))
			require.Contains(t, lab.tokens(), "supplied", "a supplied credential is never signed out")

			lab.refuseLogout = true
			w = send("PUT", address, map[string]any{"login": login("keeper", loginPassword)}, 200)
			require.Equal(t, "incomplete", w.Header().Get("Curatebrr-Sign-Out"))
			require.Contains(t, log.String(), "Media server sign-out unconfirmed")
			lab.refuseLogout = false
			current := lab.issued[len(lab.issued)-1]
			w = send("DELETE", address, nil, 204)
			require.Empty(t, w.Header().Get("Curatebrr-Sign-Out"))
			require.NotContains(t, lab.tokens(), current, "removal signs out")

			require.NoError(t, json.Unmarshal(send("POST", "/", map[string]any{"credential": supplied}, 201).Body.Bytes(), &saved))
			lab.users["keeper"] = mara
			w = lab.request("POST", "/"+saved.ID+"/test", "{}")
			if kind == "jellyfin" {
				require.Equal(t, http.StatusOK, w.Code, "a supplied token's profile is not checked")
			} else {
				require.Equal(t, http.StatusBadGateway, w.Code, "Emby checks the profile is still restricted")
			}
			w = send("DELETE", "/"+saved.ID, nil, 204)
			require.Equal(t, "incomplete", w.Header().Get("Curatebrr-Sign-Out"))
			require.Contains(t, lab.tokens(), "supplied")
		})
	}
}

// A login the server will not end must be named in the same response, because
// nothing in curatebrr can sign it out later.
func TestUnconfirmedSignOut(t *testing.T) {
	for _, kind := range []string{"jellyfin", "emby"} {
		t.Run(kind, func(t *testing.T) {
			lab := newLoginLab(t, kind)
			keeper := map[string]any{"login": login("keeper", loginPassword)}
			var saved store.Connection
			require.NoError(t, json.Unmarshal(lab.send("POST", "/", keeper, 201).Body.Bytes(), &saved))
			address, current := "/"+saved.ID, lab.issued[0]
			with := func(key string, value any) map[string]any {
				return map[string]any{"login": keeper["login"], key: value}
			}
			unknown := with("selectedLibraries", []string{"unknown"})
			for _, test := range []struct {
				name, method, target string
				fields               map[string]any
				want                 int
				fault                *bool
			}{
				{"check a new login", "POST", "/sign-in", keeper, 200, nil},
				{"check a replacement", "POST", address + "/sign-in", keeper, 200, nil},
				{"list libraries", "POST", "/libraries", keeper, 200, nil},
				{"list saved libraries", "POST", address + "/libraries", keeper, 200, nil},
				{"check fails", "POST", "/sign-in", keeper, 502, &lab.refuseViews},
				{"libraries fail", "POST", address + "/libraries", keeper, 502, &lab.refuseViews},
				{"new save fails", "POST", "/", unknown, 400, nil},
				{"edit fails", "PUT", address, unknown, 400, nil},
				{"edit conflicts", "PUT", address, with("groupVersion", "stale"), 409, nil},
				{"new save conflicts", "POST", "/", with("groupVersion", "stale"), 409, nil},
				{"unusable sign-in", "POST", "/sign-in", keeper, 502, &lab.otherServer},
			} {
				t.Run(test.name, func(t *testing.T) {
					if test.fault != nil {
						*test.fault = true
						defer func() { *test.fault = false }()
					}
					before := lab.tokens()
					w := lab.send(test.method, test.target, test.fields, test.want)
					require.Empty(t, w.Header().Get("Curatebrr-Sign-Out"))
					require.Empty(t, w.Header().Get("Curatebrr-Sign-Out-Device"))
					require.Equal(t, before, lab.tokens())

					lab.refuseLogout = true
					defer func() { lab.refuseLogout = false }()
					w = lab.send(test.method, test.target, test.fields, test.want)
					left := lab.issued[len(lab.issued)-1]
					require.Contains(t, lab.tokens(), left)
					require.Equal(t, "incomplete", w.Header().Get("Curatebrr-Sign-Out"))
					require.Equal(t, lab.devices[left], w.Header().Get("Curatebrr-Sign-Out-Device"))
					require.Contains(t, lab.log.String(), "Media server sign-out unconfirmed")
					delete(lab.active, left)
				})
			}
			require.Equal(t, []string{"supplied", current}, lab.tokens(), "the saved login is untouched")
			names := map[string]bool{}
			for _, device := range lab.devices {
				names[device] = true
			}
			require.Len(t, names, len(lab.issued), "each login has its own device name")

			lab.refuseLogout = true
			w := lab.send("PUT", address, keeper, 200)
			require.Equal(t, lab.devices[current], w.Header().Get("Curatebrr-Sign-Out-Device"), "the replaced login is named, not the saved one")
			current = lab.issued[len(lab.issued)-1]
			w = lab.send("DELETE", address, nil, 204)
			require.Equal(t, lab.devices[current], w.Header().Get("Curatebrr-Sign-Out-Device"))
		})
	}
}
