// SPDX-License-Identifier: GPL-2.0-or-later

package emby_test

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/emby"
	"github.com/curatebrr/curatebrr/internal/store"
)

const (
	deviceSession = `{"DeviceId":"fresh","Id":"new-session","UserId":"` + profileID + `","ServerId":"` + serverID + `"}`
	loginResult   = `{"AccessToken":"temporary","User":` + profile + `,"SessionInfo":` + deviceSession + `,"ServerId":"` + serverID + `"}`
	verified      = `{"Id":"` + profileID + `","ServerId":"` + serverID + `","Name":"Ellis","HasPassword":true,"HasConfiguredPassword":true,"Policy":{"IsDisabled":false}}`
)

func TestPasswordProof(t *testing.T) {
	for _, tc := range []struct {
		name, user string
		logout     int
		want       error
	}{
		{"verified", verified, http.StatusNoContent, nil},
		{"password not required", strings.Replace(verified, `"HasPassword":true`, `"HasPassword":false`, 1), http.StatusNoContent, emby.ErrInvalidProfile},
		{"no configured password", strings.Replace(verified, `"HasConfiguredPassword":true`, `"HasConfiguredPassword":false`, 1), http.StatusNoContent, emby.ErrInvalidProfile},
		{"wrong user", strings.Replace(verified, profileID, serverID, 1), http.StatusNoContent, emby.ErrInvalidProfile},
		{"wrong installation", strings.Replace(verified, serverID, profileID, 1), http.StatusNoContent, emby.ErrInvalidProfile},
		{"proxy page", verified, http.StatusOK, emby.ErrCleanup},
		{"logout unconfirmed", verified, http.StatusForbidden, emby.ErrCleanup},
		{"logout unauthorized", verified, http.StatusUnauthorized, emby.ErrCleanup},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var logouts atomic.Int32
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assert.Contains(t, r.Header.Get("X-Emby-Authorization"), `DeviceId="fresh"`)
				assert.Empty(t, r.Header.Get("Authorization"))
				assert.NotContains(t, r.RequestURI, "passphrase")
				assert.NotContains(t, r.RequestURI, "temporary")
				if r.URL.Path != "/prefix/emby/Users/AuthenticateByName" {
					assert.Equal(t, "temporary", r.Header.Get("X-Emby-Token"))
				}
				switch r.URL.Path {
				case "/prefix/emby/Users/AuthenticateByName":
					assert.Equal(t, http.MethodPost, r.Method)
					assert.Empty(t, r.Header.Get("X-Emby-Token"))
					body, err := io.ReadAll(r.Body)
					assert.NoError(t, err)
					assert.JSONEq(t, `{"Username":"profile","Pw":" passphrase "}`, string(body))
					_, _ = io.WriteString(w, loginResult)
				case "/prefix/emby/" + userPath:
					_, _ = io.WriteString(w, tc.user)
				case "/prefix/emby/Sessions":
					assert.Equal(t, "fresh", r.URL.Query().Get("DeviceId"))
					_, _ = io.WriteString(w, "["+deviceSession+"]")
				case "/prefix/emby/Sessions/Logout":
					assert.Equal(t, http.MethodPost, r.Method)
					logouts.Add(1)
					if tc.logout == http.StatusOK {
						w.Header().Set("Content-Type", "text/html")
						_, _ = io.WriteString(w, "<html>Sign in</html>")
						return
					}
					w.WriteHeader(tc.logout)
				default:
					t.Errorf("unexpected request %s", r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer server.Close()
			client, err := emby.New(store.Connection{URL: server.URL + "/prefix/emby/"}, credential, time.Second, server.Client().Transport)
			require.NoError(t, err)
			got, err := client.ProvePassword(t.Context(), "fresh", "profile", " passphrase ", serverID)
			require.ErrorIs(t, err, tc.want)
			require.EqualValues(t, 1, logouts.Load())
			if tc.want != nil {
				require.Zero(t, got)
			} else {
				require.Equal(t, emby.Profile{ID: profileID, Name: "Ellis"}, got)
			}
		})
	}
}

func TestPasswordProofProtectsCredentials(t *testing.T) {
	for _, tc := range []struct {
		name, password string
		status         int
	}{
		{"empty password", "", 0},
		{"denied", "passphrase", http.StatusUnauthorized},
		{"redirect", "passphrase", http.StatusTemporaryRedirect},
		{"connection token returned", "passphrase", http.StatusOK},
		{"transport error", "passphrase", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			c := newClient(t, func(r *http.Request) (*http.Response, error) {
				calls++
				require.Equal(t, base+"Users/AuthenticateByName", r.URL.String())
				if tc.status == 0 {
					return nil, errors.New("passphrase")
				}
				return &http.Response{StatusCode: tc.status, Header: http.Header{"Location": {"https://redirect.invalid/passphrase"}}, Body: io.NopCloser(strings.NewReader(strings.Replace(loginResult, "temporary", "private-token", 1)))}, nil
			})
			got, err := c.ProvePassword(t.Context(), "fresh", "profile", tc.password, serverID)
			require.Error(t, err)
			require.Zero(t, got)
			require.NotContains(t, err.Error(), "passphrase")
			require.NotContains(t, err.Error(), "private-token")
			if tc.password == "" {
				require.Zero(t, calls)
			} else {
				require.Equal(t, 1, calls)
			}
		})
	}
}
