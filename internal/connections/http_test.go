// SPDX-License-Identifier: GPL-2.0-or-later

package connections_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/connections"
	"github.com/curatebrr/curatebrr/internal/store"
)

func TestPlexConnectionPreservesURLBasicAuthentication(t *testing.T) {
	calls := 0
	remote := connections.HTTPRemote{PlexTimeout: time.Second, Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		calls++
		user, password, ok := r.BasicAuth()
		status, body := http.StatusUnauthorized, "proxy-secret"
		if ok && user == "plex-user" && password == "proxy-secret" {
			status, body = http.StatusOK, `{"MediaContainer":{"Directory":[]}}`
		}
		require.Equal(t, "owner-token", r.Header.Get("X-Plex-Token"))
		return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}, nil
	})}
	c := store.Connection{Kind: "plex", URL: "https://plex-user:proxy-secret@plex.invalid/proxy"} //nolint:gosec // Deliberate URL credentials verify that Plex reads keep URL Basic authentication.
	_, err := remote.Libraries(t.Context(), c, "owner-token")
	require.NoError(t, err, "Plex reads must retain the registry's URL Basic authentication")
	_, err = remote.Test(t.Context(), c, "owner-token", connections.Probe{})
	require.NoError(t, err)
	require.Equal(t, 2, calls)
}

func TestPlexArrAndDiscordConnectionTestsOnlyRead(t *testing.T) {
	for _, kind := range []string{"plex", "radarr", "sonarr", "lidarr", "discord"} {
		t.Run(kind, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, http.MethodGet, r.Method)
				switch kind {
				case "plex":
					assert.Equal(t, "/library/sections", r.URL.Path)
					assert.Equal(t, "token", r.Header.Get("X-Plex-Token"))
					_, _ = w.Write([]byte(`{"MediaContainer":{"Directory":[{"key":"1","title":"Music","Location":[{"path":"/arr/library/Music"}]}]}}`))
				case "discord":
					assert.Equal(t, "/api/webhooks/id/token", r.URL.Path)
					w.WriteHeader(http.StatusOK)
				default:
					assert.Equal(t, "token", r.Header.Get("X-Api-Key"))
					if kind == "lidarr" {
						assert.Equal(t, "/api/v1/system/status", r.URL.Path)
					} else {
						assert.Equal(t, "/api/v3/system/status", r.URL.Path)
					}
					_, _ = w.Write([]byte(`{"version":"test"}`))
				}
			}))
			defer server.Close()
			credential := "token"
			if kind == "discord" {
				credential = server.URL + "/api/webhooks/id/token"
			}
			remote := connections.HTTPRemote{SiloTimeout: time.Second, PlexTimeout: time.Second}
			c := store.Connection{Kind: kind, URL: server.URL}
			_, err := remote.Test(t.Context(), c, credential, connections.Probe{})
			require.NoError(t, err)
			if kind == "plex" {
				libraries, err := remote.Libraries(t.Context(), c, credential)
				require.NoError(t, err)
				assert.Equal(t, []store.Library{{ID: "1", Name: "Music", Paths: []string{"/arr/library/Music"}}}, libraries)
			}
		})
	}
}

func TestArrProbePreservesAddressAndCallerDeadline(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	want, _ := ctx.Deadline()
	calls := 0
	remote := connections.HTTPRemote{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		calls++
		require.Equal(t, "/prefix/api/v1/system/status?z=one%20two&a=1", r.URL.RequestURI())
		require.Equal(t, "token", r.Header.Get("X-Api-Key"))
		got, _ := r.Context().Deadline()
		require.Equal(t, want, got)
		w := httptest.NewRecorder()
		w.Header().Set("Location", "https://other.invalid")
		w.WriteHeader(http.StatusTemporaryRedirect)
		return w.Result(), nil
	})}
	c := store.Connection{Kind: "lidarr", URL: "https://lidarr.invalid/prefix?z=one%20two&a=1"}
	_, err := remote.Test(ctx, c, "token", connections.Probe{})
	require.EqualError(t, err, "connection returned HTTP 307")
	require.Equal(t, 1, calls)
}
