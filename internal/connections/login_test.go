// SPDX-License-Identifier: GPL-2.0-or-later

package connections_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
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

var tokenHeader = regexp.MustCompile(`Token="([^"]+)"`)

// loginLab is one server with an administrator, a restricted viewer and
// tokens that stop working once they sign out.
type loginLab struct {
	t            *testing.T
	kind         string
	users        map[string]string // name to profile ID
	active       map[string]string // token to profile ID
	issued       []string
	refuseLogout bool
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
		return reply(http.StatusOK, map[string]any{"AccessToken": token, "ServerId": loginServer, "User": map[string]any{"Id": id, "ServerId": loginServer}})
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
		return reply(http.StatusOK, map[string]any{"Items": folders})
	case "Library/MediaFolders":
		require.True(l.t, admin)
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

func TestConnectionLogin(t *testing.T) {
	for _, kind := range []string{"jellyfin", "emby"} {
		t.Run(kind, func(t *testing.T) {
			ctx := t.Context()
			keeper, mara := strings.Repeat("b", 32), strings.Repeat("c", 32)
			lab := &loginLab{t: t, kind: kind, users: map[string]string{"keeper": keeper, "Mara": mara}, active: map[string]string{"supplied": mara}}
			db, err := storetest.Open(ctx, filepath.Join(t.TempDir(), "login.db"))
			require.NoError(t, err)
			t.Cleanup(func() { require.NoError(t, db.Close()) })
			var log bytes.Buffer
			logger := zerolog.New(&log)
			remote := connections.HTTPRemote{Transport: lab, JellyfinTimeout: time.Second, EmbyTimeout: time.Second}
			router := connections.New(db, remote, logger, connections.WithHealth(health.New(db, "", logger, lab))).Routes()
			send := func(method, target string, fields map[string]any, want int) *httptest.ResponseRecorder {
				t.Helper()
				body := map[string]any{"kind": kind, "name": "Lab", "url": "https://lab.invalid/base", "uses": map[string]bool{"playback": true}, "selectedLibraries": []string{}}
				for key, value := range fields {
					body[key] = value
				}
				data, err := json.Marshal(body)
				require.NoError(t, err)
				w := httptest.NewRecorder()
				request := httptest.NewRequestWithContext(ctx, method, target, bytes.NewReader(data))
				request.Header.Set("Content-Type", "application/json")
				router.ServeHTTP(w, request)
				require.Equal(t, want, w.Code, w.Body)
				for _, secret := range append([]string{loginPassword, "supplied", `"token"`}, lab.issued...) {
					require.NotContains(t, w.Body.String(), secret)
					require.NotContains(t, log.String(), secret)
				}
				return w
			}
			login := func(name, password string) map[string]string {
				return map[string]string{"username": name, "password": password}
			}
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
			w = send("DELETE", "/"+saved.ID, nil, 204)
			require.Equal(t, "incomplete", w.Header().Get("Curatebrr-Sign-Out"))
			require.Contains(t, lab.tokens(), "supplied")
		})
	}
}
