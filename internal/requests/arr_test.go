// SPDX-License-Identifier: GPL-2.0-or-later

package requests

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/arr"
	"github.com/curatebrr/curatebrr/internal/store"
)

func TestArrWriteExchange(t *testing.T) {
	for _, app := range []struct{ kind, endpoint string }{
		{"radarr", "/api/v3/movie"},
		{"sonarr", "/api/v3/series"},
		{"lidarr", "/api/v1/artist"},
	} {
		for _, status := range []int{201, 307, 422} {
			t.Run(app.kind+"/"+http.StatusText(status), func(t *testing.T) {
				base := url.URL{Scheme: "https", Host: "example.invalid", User: url.UserPassword("proxy", "pass"), Path: "/prefix", RawQuery: "keep=yes&tag=old"}
				c := store.Connection{Kind: app.kind, URL: base.String()}
				ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
				defer cancel()
				want, _ := ctx.Deadline()
				calls := 0
				transport := runtimeTransport(func(r *http.Request) (*http.Response, error) {
					calls++
					require.Equal(t, http.MethodPost, r.Method)
					require.Equal(t, "/prefix"+app.endpoint+"?keep=yes&tag=a+b&tag=c", r.URL.RequestURI())
					require.Equal(t, "application/json", r.Header.Get("Accept"))
					require.Equal(t, "application/json", r.Header.Get("Content-Type"))
					require.Equal(t, "fixture-key", r.Header.Get("X-Api-Key"))
					user, pass, ok := r.BasicAuth()
					require.True(t, ok)
					require.Equal(t, "proxy", user)
					require.Equal(t, "pass", pass)
					deadline, _ := r.Context().Deadline()
					require.Equal(t, want, deadline)
					body, err := io.ReadAll(r.Body)
					require.NoError(t, err)
					require.NoError(t, r.Body.Close())
					require.JSONEq(t, `{"monitored":true}`, string(body))
					w := httptest.NewRecorder()
					w.Header().Set("Location", "https://other.invalid")
					w.WriteHeader(status)
					if status == 201 {
						_, _ = w.WriteString(`{"id":42}`)
					} else {
						_, _ = w.WriteString(`[{"errorMessage":"rejected fixture-key"}]`)
					}
					return w.Result(), nil
				})
				var result struct{ ID int }
				request := arr.Request{Method: http.MethodPost, Endpoint: app.endpoint, Query: url.Values{"tag": {"a b", "c"}}, Body: map[string]bool{"monitored": true}}
				err := sendArr(ctx, transport, c, "fixture-key", request, &result)
				require.Equal(t, 1, calls)
				if status == 201 {
					require.NoError(t, err)
					require.Equal(t, 42, result.ID)
					return
				}
				var problem *upstreamError
				require.ErrorAs(t, err, &problem)
				require.Equal(t, status, problem.status)
				require.Contains(t, problem.Error(), "rejected")
				require.NotContains(t, problem.Error(), "fixture-key")
			})
		}
	}
}

func TestArrExchangeFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := store.Connection{Kind: "lidarr", URL: "https://example.invalid"}
		for _, fail := range []error{store.ErrPaused, context.DeadlineExceeded} {
			calls := 0
			transport := runtimeTransport(func(r *http.Request) (*http.Response, error) {
				calls++
				require.Nil(t, r.Body)
				require.Empty(t, r.Header.Get("Content-Type"))
				deadline, ok := r.Context().Deadline()
				require.True(t, ok)
				require.Equal(t, 2*time.Minute, time.Until(deadline))
				if errors.Is(fail, store.ErrPaused) {
					return nil, errors.Join(fail, errors.New("closed"))
				}
				<-r.Context().Done()
				return nil, r.Context().Err()
			})
			err := sendArr(t.Context(), transport, c, "key", arr.Request{Method: http.MethodGet, Endpoint: "/api/v1/album"}, nil)
			require.Equal(t, 1, calls)
			if errors.Is(fail, store.ErrPaused) {
				require.ErrorIs(t, err, store.ErrPaused)
			} else {
				var problem *upstreamError
				require.ErrorAs(t, err, &problem)
				require.Zero(t, problem.status)
				require.EqualError(t, err, "Lidarr request failed")
			}
		}
	})
}
