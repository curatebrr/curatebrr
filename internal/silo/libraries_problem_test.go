// SPDX-License-Identifier: GPL-2.0-or-later

package silo_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/silo"
	"github.com/curatebrr/curatebrr/internal/store"
)

// Synthetic values with the response shape from Silo build aa8b53eb:
// contracts/api/v2/fixtures/list_libraries_ok.json in Silo-Server/silo-server.
const librariesFixture = `{"items":[{"id":"movies","name":"Movies","type":"movies","paths":["/server/library/Movies"]}]}`

func TestLibrariesOmitsProfileHeader(t *testing.T) {
	c := connection()
	c.ProfileID = "nonexistent-profile"
	client, err := silo.New(c, "test-secret", time.Second, zerolog.Nop(), transportFunc(func(r *http.Request) (*http.Response, error) {
		require.Equal(t, http.MethodGet, r.Method)
		require.Equal(t, "/api/v2/libraries", r.URL.Path)
		require.Equal(t, "Bearer test-secret", r.Header.Get("Authorization"))
		require.NotContains(t, r.Header, "X-Profile-Id")
		return response(200, librariesFixture), nil
	}))
	require.NoError(t, err)
	libraries, err := client.Libraries(t.Context())
	require.NoError(t, err)
	require.Equal(t, []store.Library{{ID: "movies", Name: "Movies", Type: "movies", Paths: []string{"/server/library/Movies"}}}, libraries)
}

func TestLibrariesProblemNamesEndpointStatusAndDetail(t *testing.T) {
	client, err := silo.New(connection(), "test-secret", time.Second, zerolog.Nop(), transportFunc(func(*http.Request) (*http.Response, error) {
		return response(404, `{"status":404,"detail":"Profile not found"}`), nil
	}))
	require.NoError(t, err)
	_, err = client.Libraries(t.Context())
	require.ErrorIs(t, err, silo.ErrNotFound)
	require.EqualError(t, err, "GET /api/v2/libraries: 404 Profile not found")
}

func TestProblemRedactsCredentialsAndQuery(t *testing.T) {
	c := connection()
	c.URL = "http://url-user:url-password@silo:8080?token=query-secret"
	client, err := silo.New(c, "test-secret", time.Second, zerolog.Nop(), transportFunc(func(*http.Request) (*http.Response, error) {
		return response(403, `{"detail":"Denied Bearer test-secret Authorization: Bearer test-secret http://url-user:url-password@silo:8080/api/v2/libraries?token=query-secret"}`), nil
	}))
	require.NoError(t, err)
	_, err = client.Libraries(t.Context())
	require.ErrorIs(t, err, silo.ErrUnauthorized)
	require.Contains(t, err.Error(), "GET /api/v2/libraries: 403 Denied")
	for _, secret := range []string{"test-secret", "url-user", "url-password", "query-secret", "Authorization", "Bearer", "?token="} {
		require.NotContains(t, err.Error(), secret)
	}
}

func TestProfileRequiredRequestsKeepHeadersAndReportProblems(t *testing.T) {
	for _, tc := range []struct {
		name     string
		method   string
		endpoint string
		call     func(context.Context, *silo.Client) error
	}{
		{"scan", http.MethodPost, "/api/v2/scan", func(ctx context.Context, c *silo.Client) error {
			return c.Refresh(ctx, "/server/library/Movies/Title")
		}},
		{"catalog", http.MethodGet, "/api/v2/catalog/items/known-title", func(ctx context.Context, c *silo.Client) error {
			_, err := c.Files(ctx, "known-title")
			return err
		}},
		{"system info", http.MethodGet, "/api/v2/system/info", func(ctx context.Context, c *silo.Client) error {
			_, err := c.Probe(ctx, "")
			return err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client, err := silo.New(connection(), "test-secret", time.Second, zerolog.Nop(), transportFunc(func(r *http.Request) (*http.Response, error) {
				require.Equal(t, tc.method, r.Method)
				require.Equal(t, tc.endpoint, r.URL.Path)
				require.Equal(t, "admin-profile", r.Header.Get("X-Profile-Id"))
				require.Equal(t, "Bearer test-secret", r.Header.Get("Authorization"))
				return response(404, `{"detail":"Profile not found"}`), nil
			}))
			require.NoError(t, err)
			err = tc.call(t.Context(), client)
			require.ErrorIs(t, err, silo.ErrProfileNotFound)
			require.Contains(t, err.Error(), tc.method+" "+tc.endpoint+": 404 Profile not found")
			require.Contains(t, err.Error(), "Silo profile admin-profile not found")
		})
	}
}

// Silo problems may carry their reason in "message" instead of "detail".
func TestMessageOnlyProblemKeepsReasonAndClassification(t *testing.T) {
	t.Run("missing scan path", func(t *testing.T) {
		client, err := silo.New(connection(), "test-secret", time.Second, zerolog.Nop(), transportFunc(func(*http.Request) (*http.Response, error) {
			return response(400, `{"message":"Path does not exist"}`), nil
		}))
		require.NoError(t, err)
		err = client.Refresh(t.Context(), "/server/library/Movies/Title")
		require.ErrorIs(t, err, silo.ErrPathNotFound)
		require.EqualError(t, err, "POST /api/v2/scan: 400 Path does not exist")
	})
	t.Run("rejected profile", func(t *testing.T) {
		client, err := silo.New(connection(), "test-secret", time.Second, zerolog.Nop(), transportFunc(func(*http.Request) (*http.Response, error) {
			return response(404, `{"message":"Profile not found"}`), nil
		}))
		require.NoError(t, err)
		_, err = client.Files(t.Context(), "known-title")
		require.ErrorIs(t, err, silo.ErrProfileNotFound)
		require.Contains(t, err.Error(), "GET /api/v2/catalog/items/known-title: 404 Profile not found; Silo profile admin-profile not found")
	})
}
