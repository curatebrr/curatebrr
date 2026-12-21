// SPDX-License-Identifier: GPL-2.0-or-later

package jellyfin_test

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/jellyfin"
	"github.com/curatebrr/curatebrr/internal/store"
)

const (
	info  = `{"Id":"server","ProductName":"Jellyfin Server","Version":"12.4.0"}`
	views = `{"Items":[{"Name":"CuratebrrLab","ServerId":"server","Id":"library","Type":"CollectionFolder","Path":"/config/root/default/CuratebrrLab","CollectionType":"homevideos"}]}`
	id    = "d0ec62a6d1b34b61a35e76064d967605"
	path  = "/config/curatebrr-lab-jellyfin/Target/Isolated.mp4"
	video = `{"Id":"` + id + `","ServerId":"server","Path":"` + path + `","MediaSources":[{"Path":"` + path + `","Size":3826}]}`
)

type transport func(*http.Request) (*http.Response, error)

func (f transport) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func newClient(t *testing.T, send transport) *jellyfin.Client {
	t.Helper()
	client, err := jellyfin.New(store.Connection{URL: "https://example.invalid/jellyfin/"}, "private-token", time.Second, send)
	require.NoError(t, err)
	return client
}

func reply(body string) (*http.Response, error) {
	return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
}

const responseLimit = 2 << 20

func padded(body string, size int) string {
	return body + strings.Repeat(" ", size-len(body))
}

func TestIdentityResponseLimit(t *testing.T) {
	for _, tc := range []struct {
		name string
		size int
		gzip bool
	}{
		{"chunked at limit", responseLimit, false},
		{"chunked over limit", responseLimit + 1, false},
		{"gzip at limit", responseLimit, true},
		{"gzip over limit", responseLimit + 1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := padded(info, tc.size)
			if tc.gzip {
				var buf bytes.Buffer
				w := gzip.NewWriter(&buf)
				_, err := io.WriteString(w, body)
				require.NoError(t, err)
				require.NoError(t, w.Close())
				require.Less(t, buf.Len(), responseLimit)
				body = buf.String()
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if tc.gzip {
					w.Header().Set("Content-Encoding", "gzip")
				}
				w.(http.Flusher).Flush()
				_, _ = io.WriteString(w, body)
			}))
			defer server.Close()
			client, err := jellyfin.New(store.Connection{URL: server.URL}, "private-token", time.Second, nil)
			require.NoError(t, err)
			got, err := client.Identity(t.Context())
			if tc.size > responseLimit {
				require.ErrorIs(t, err, jellyfin.ErrResponse)
				require.EqualError(t, err, jellyfin.ErrResponse.Error())
				require.Zero(t, got)
				return
			}
			require.NoError(t, err)
			require.Equal(t, jellyfin.Identity{ID: "server", Version: "12.4.0"}, got)
		})
	}
}

type responseBody struct {
	*strings.Reader
	terminalErr error
	closed      bool
}

func (b *responseBody) Read(p []byte) (int, error) {
	n, err := b.Reader.Read(p)
	if n > 0 && b.Len() == 0 {
		return n, b.terminalErr
	}
	return n, err
}

func (b *responseBody) Close() error {
	b.closed = true
	return nil
}

func TestUnknownLengthResponse(t *testing.T) {
	for _, tc := range []struct {
		name string
		size int
		want error
	}{
		{"stop before end", responseLimit + 100, jellyfin.ErrResponse},
		{"error with first excess byte", responseLimit + 1, jellyfin.ErrResponse},
		{"read failure at limit", responseLimit, jellyfin.ErrUnreachable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := &responseBody{Reader: strings.NewReader(padded(info, tc.size)), terminalErr: errors.New("private-token")}
			client := newClient(t, func(*http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: http.StatusOK, Body: body, ContentLength: -1}, nil
			})
			got, err := client.Identity(t.Context())
			require.True(t, body.closed)
			require.Equal(t, min(tc.size, responseLimit+1), tc.size-body.Len())
			require.ErrorIs(t, err, tc.want)
			require.EqualError(t, err, tc.want.Error())
			require.Zero(t, got)
		})
	}
}

func TestRestrictedDiscovery(t *testing.T) {
	libraries := []store.Library{{ID: "library", Name: "CuratebrrLab", Type: "homevideos", Paths: []string{}}}
	for _, tc := range []struct {
		name, identity, userViews string
		want                      []store.Library
	}{
		{"restricted collection", info, views, libraries},
		{"both responses at limit", padded(info, responseLimit), padded(views, responseLimit), libraries},
		{"views over limit", info, padded(views, responseLimit+1), nil},
		{"no libraries", info, `{"Items":[]}`, []store.Library{}},
		{"virtual view", info, `{"Items":[{"Type":"UserView"}]}`, []store.Library{}},
		{"different product", strings.Replace(info, "Jellyfin Server", "Emby Server", 1), "", nil},
		{"missing installation", strings.Replace(info, "server", "", 1), "", nil},
		{"missing version", strings.Replace(info, "12.4.0", "", 1), "", nil},
		{"missing list", info, `{}`, nil},
		{"wrong server", info, strings.Replace(views, "server", "other", 1), nil},
		{"missing ID", info, strings.Replace(views, "library", "", 1), nil},
		{"missing name", info, strings.Replace(views, "CuratebrrLab", "", 1), nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls []string
			client := newClient(t, func(r *http.Request) (*http.Response, error) {
				require.Equal(t, `MediaBrowser Token="private-token"`, r.Header.Get("Authorization"))
				calls = append(calls, r.Method+" "+r.URL.RequestURI())
				if r.URL.Path == "/jellyfin/System/Info" {
					return reply(tc.identity)
				}
				return reply(tc.userViews)
			})
			got, err := client.Libraries(t.Context())
			if tc.want == nil {
				require.ErrorIs(t, err, jellyfin.ErrResponse)
			} else {
				require.NoError(t, err)
			}
			require.Equal(t, tc.want, got)
			wantCalls := []string{"GET /jellyfin/System/Info"}
			if tc.userViews != "" {
				wantCalls = append(wantCalls, "GET /jellyfin/UserViews")
			}
			require.Equal(t, wantCalls, calls)
		})
	}
}

func TestOneKnownItem(t *testing.T) {
	files := []jellyfin.File{{Path: path, Size: new(int64(3826))}}
	for _, tc := range []struct {
		name, body string
		want       []jellyfin.File
	}{
		{"restricted file", video, files},
		{"item at limit", padded(video, responseLimit), files},
		{"item over limit", padded(video, responseLimit+1), nil},
		{"missing size", strings.Replace(video, `,"Size":3826`, "", 1), []jellyfin.File{{Path: path}}},
		{"wrong ID", strings.Replace(video, id, "different", 1), nil},
		{"wrong path", strings.Replace(video, path, "/wrong", 1), nil},
		{"invalid size", strings.Replace(video, "3826", "-1", 1), nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls []string
			client := newClient(t, func(r *http.Request) (*http.Response, error) {
				calls = append(calls, r.Method+" "+r.URL.RequestURI())
				return reply(tc.body)
			})
			got, err := client.Item(t.Context(), id)
			if tc.want == nil {
				require.ErrorIs(t, err, jellyfin.ErrResponse)
			} else {
				require.NoError(t, err)
			}
			require.Equal(t, tc.want, got)
			require.Equal(t, []string{"GET /jellyfin/Items/" + id}, calls)
		})
	}
}

func TestInvalidItemCannotAddressAnotherEndpoint(t *testing.T) {
	client := newClient(t, func(*http.Request) (*http.Response, error) {
		t.Fatal("invalid ID made an HTTP request")
		return nil, nil
	})
	for _, bad := range []string{"", "../System/Info", id + "?Recursive=true", strings.Repeat("/", 32)} {
		_, err := client.Item(t.Context(), bad)
		require.Error(t, err)
	}
}

func TestRejectedRequestsDiscloseOnlyStatus(t *testing.T) {
	for _, status := range []int{http.StatusFound, http.StatusUnauthorized, http.StatusForbidden, http.StatusServiceUnavailable} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			calls := 0
			client := newClient(t, func(*http.Request) (*http.Response, error) {
				calls++
				return &http.Response{StatusCode: status, Header: http.Header{"Location": {"https://elsewhere.invalid/private-token"}}, Body: io.NopCloser(strings.NewReader("private-token"))}, nil
			})
			_, err := client.Identity(t.Context())
			var failure *jellyfin.Error
			require.ErrorAs(t, err, &failure)
			require.Equal(t, status, failure.StatusCode)
			require.NotContains(t, err.Error(), "private-token")
			require.NotContains(t, err.Error(), "example.invalid")
			require.Equal(t, 1, calls)
		})
	}
}

func TestTransportFailureAndCancellation(t *testing.T) {
	client := newClient(t, func(*http.Request) (*http.Response, error) {
		return nil, errors.New("private-token")
	})
	_, err := client.Identity(t.Context())
	require.ErrorIs(t, err, jellyfin.ErrUnreachable)
	require.NotContains(t, err.Error(), "private-token")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err = client.Identity(ctx)
	require.ErrorIs(t, err, context.Canceled)
}

func TestRejectsCredentialsOutsideTokenHeader(t *testing.T) {
	for _, tc := range []struct {
		url, token string
	}{
		{"https://example.invalid", ""},
		{"https://example.invalid", "private-token\"\r\nX-Other: a"},
		{"https://example.invalid/?api_key=private-token", "private-token"},
		{"https://name:private-token@example.invalid/", "private-token"},
		{"https://example.invalid/#private-token", "private-token"},
	} {
		_, err := jellyfin.New(store.Connection{URL: tc.url}, tc.token, time.Second, nil)
		require.Error(t, err)
		require.NotContains(t, err.Error(), "private-token")
	}
}
