// SPDX-License-Identifier: GPL-2.0-or-later

package jellyfin_test

import (
	"context"
	"encoding/json"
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

	"github.com/curatebrr/curatebrr/internal/jellyfin"
	"github.com/curatebrr/curatebrr/internal/store"
)

const (
	deviceSession = `{"Id":"session","ServerId":"server","DeviceId":"fresh","UserId":"` + id + `"}`
	liveUser      = `{"ServerId":"server","Id":"` + id + `","Name":"Jules","Policy":{"IsDisabled":false}}`
	approved      = `{"AccessToken":"temporary","ServerId":"server","User":` + liveUser + `,"SessionInfo":` + deviceSession + `}`
)

func TestQuickConnectDevice(t *testing.T) {
	var polls, logouts atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		header := r.Header.Get("Authorization")
		assert.Contains(t, header, `DeviceId="fresh"`)
		assert.NotContains(t, header, "connection-token")
		assert.Empty(t, r.Header.Get("X-Emby-Token"))
		assert.NotContains(t, r.RequestURI, "private-challenge")
		assert.NotContains(t, r.RequestURI, "temporary")
		switch r.URL.Path {
		case "/prefix/QuickConnect/Initiate":
			assert.Equal(t, http.MethodPost, r.Method)
			assert.NotContains(t, header, "Token=")
			_, _ = io.WriteString(w, `{"Code":"123456","Secret":"private-challenge","DeviceId":"fresh","Authenticated":false}`)
		case "/prefix/Users/AuthenticateWithQuickConnect":
			assert.Equal(t, http.MethodPost, r.Method)
			assert.NotContains(t, header, "Token=")
			body, err := io.ReadAll(r.Body)
			assert.NoError(t, err)
			assert.JSONEq(t, `{"Secret":"private-challenge"}`, string(body))
			if polls.Add(1) == 1 {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			_, _ = io.WriteString(w, approved)
		case "/prefix/Users/Me":
			assert.Contains(t, header, `Token="temporary"`)
			if logouts.Load() > 0 {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_, _ = io.WriteString(w, liveUser)
		case "/prefix/Sessions":
			assert.Contains(t, header, `Token="temporary"`)
			assert.Equal(t, "fresh", r.URL.Query().Get("DeviceId"))
			_, _ = io.WriteString(w, "["+deviceSession+"]")
		case "/prefix/Sessions/Logout":
			assert.Contains(t, header, `Token="temporary"`)
			assert.Equal(t, http.MethodPost, r.Method)
			if logouts.Add(1) > 1 {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	client, err := jellyfin.New(store.Connection{URL: server.URL + "/prefix"}, "connection-token", time.Second, nil)
	require.NoError(t, err)
	q, err := client.StartQuickConnect(t.Context(), "fresh")
	require.NoError(t, err)
	require.Equal(t, jellyfin.QuickConnect{Code: "123456", Secret: "private-challenge"}, q)
	public, err := json.Marshal(q)
	require.NoError(t, err)
	assert.NotContains(t, string(public), q.Secret)
	for _, tc := range []struct {
		name string
		want jellyfin.Profile
		err  error
	}{
		{"pending", jellyfin.Profile{}, jellyfin.ErrPending},
		{"approved", jellyfin.Profile{ID: id, Name: "Jules"}, nil},
		{"stale success after logout", jellyfin.Profile{}, jellyfin.ErrInvalidProfile},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := client.ProveQuickConnect(t.Context(), "fresh", q.Secret, "server")
			require.ErrorIs(t, err, tc.err)
			require.Equal(t, tc.want, got)
		})
	}
	require.EqualValues(t, 2, logouts.Load())
}

func TestQuickConnectRejectsSubstitutionAndRevokes(t *testing.T) {
	for _, tc := range []struct {
		name, exchange, live, sessions string
	}{
		{"device changed", strings.Replace(approved, "fresh", "other", 1), "", ""},
		{"server changed", strings.ReplaceAll(approved, "server", "other"), "", ""},
		{"session user changed", approved, liveUser, "[" + strings.Replace(deviceSession, id, "different", 1) + "]"},
		{"user disabled", approved, strings.Replace(liveUser, "false", "true", 1), ""},
		{"missing profile", `{"AccessToken":"temporary"}`, "", ""},
		{"truncated payload", `{"AccessToken":"temporary","User":`, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			loggedOut := false
			c := newClient(t, func(r *http.Request) (*http.Response, error) {
				switch r.URL.Path {
				case "/jellyfin/Users/AuthenticateWithQuickConnect":
					return reply(tc.exchange)
				case "/jellyfin/Users/Me":
					return reply(tc.live)
				case "/jellyfin/Sessions":
					return reply(tc.sessions)
				case "/jellyfin/Sessions/Logout":
					require.Contains(t, r.Header.Get("Authorization"), `Token="temporary"`)
					loggedOut = true
					return &http.Response{StatusCode: http.StatusNoContent, Body: http.NoBody}, nil
				default:
					t.Fatal("unexpected endpoint")
					return nil, nil
				}
			})
			got, err := c.ProveQuickConnect(t.Context(), "fresh", "private-challenge", "server")
			require.Error(t, err)
			require.Zero(t, got)
			require.True(t, loggedOut)
		})
	}
}

func TestQuickConnectCleanupAfterCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	loggedOut := false
	c := newClient(t, func(r *http.Request) (*http.Response, error) {
		switch r.URL.Path {
		case "/jellyfin/Users/AuthenticateWithQuickConnect":
			cancel()
			require.NoError(t, r.Context().Err())
			return reply(approved)
		case "/jellyfin/Sessions/Logout":
			require.NoError(t, r.Context().Err())
			loggedOut = true
			return &http.Response{StatusCode: http.StatusNoContent, Body: http.NoBody}, nil
		default:
			return nil, errors.New("temporary")
		}
	})
	got, err := c.ProveQuickConnect(ctx, "fresh", "private-challenge", "server")
	require.ErrorIs(t, err, context.Canceled)
	require.NotContains(t, err.Error(), "temporary")
	require.Zero(t, got)
	require.True(t, loggedOut)
}

func TestQuickConnectRejectsUnrelatedChallenges(t *testing.T) {
	for _, body := range []string{
		`{"Code":"123456","Secret":"secret","DeviceId":"other"}`,
		`{"Code":"123456","Secret":"secret","DeviceId":"fresh","Authenticated":true}`,
		`{"Code":"123456","DeviceId":"fresh"}`,
	} {
		c := newClient(t, func(*http.Request) (*http.Response, error) { return reply(body) })
		got, err := c.StartQuickConnect(t.Context(), "fresh")
		require.ErrorIs(t, err, jellyfin.ErrResponse)
		require.Zero(t, got)
	}
}

func TestQuickConnectRejectsProxyLogout(t *testing.T) {
	for _, status := range []int{http.StatusOK, http.StatusUnauthorized, http.StatusForbidden} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			c := newClient(t, func(r *http.Request) (*http.Response, error) {
				switch r.URL.Path {
				case "/jellyfin/Users/AuthenticateWithQuickConnect":
					return reply(approved)
				case "/jellyfin/Users/Me":
					return reply(liveUser)
				case "/jellyfin/Sessions":
					return reply("[" + deviceSession + "]")
				case "/jellyfin/Sessions/Logout":
					return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"text/html"}}, Body: io.NopCloser(strings.NewReader("<html>Sign in</html>"))}, nil
				default:
					t.Fatal("unexpected endpoint")
					return nil, nil
				}
			})
			got, err := c.ProveQuickConnect(t.Context(), "fresh", "private-challenge", "server")
			require.ErrorIs(t, err, jellyfin.ErrCleanup)
			require.Zero(t, got)
		})
	}
}
