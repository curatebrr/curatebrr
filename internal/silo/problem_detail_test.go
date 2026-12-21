// SPDX-License-Identifier: GPL-2.0-or-later

package silo_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/silo"
)

func TestEmptyLibraryProblemUsesHTTPStatus(t *testing.T) {
	for _, body := range []string{`{}`, `{"detail":""}`, `not json`, `{"detail":"   "}`} {
		t.Run(body, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, "/api/v2/libraries", r.URL.Path)
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(body))
			}))
			defer server.Close()
			c := connection()
			c.URL = server.URL
			client, err := silo.New(c, "configured-key", time.Second, zerolog.Nop(), nil)
			require.NoError(t, err)
			_, err = client.Libraries(t.Context())
			require.ErrorIs(t, err, silo.ErrNotFound)
			require.EqualError(t, err, "GET /api/v2/libraries: 404 Not Found")
		})
	}
}

func TestProblemDetailPreservesProseAndRedactsSecrets(t *testing.T) {
	for _, tc := range []struct {
		name, detail string
		keep, hide   []string
	}{
		{"basic prose", "The basic configuration failed? Check the server.", []string{"The basic configuration failed? Check the server."}, nil},
		{"basic settings", "Review basic settings. No token? Use basic authentication.", []string{"Review basic settings. No token? Use basic authentication."}, nil},
		{"harmless prose", "The password is required. Check signature settings and try again.", []string{"The password is required. Check signature settings and try again."}, nil},
		{"quoted header", `"Authorization": "Basic dXNlcjpwYXNz". Check the account.`, []string{"Check the account."}, []string{"Authorization", "dXNlcjpwYXNz"}},
		{"question and query", "Why? Try /api/v2/libraries?page=2&sort=name", []string{"Why? Try /api/v2/libraries?page=[redacted]&sort=[redacted]"}, []string{"page=2", "sort=name"}},
		{"password query", "Denied /login?password=upstream-secret", []string{"Denied /login?password=[redacted]"}, []string{"upstream-secret"}},
		{"arbitrary query name", "Denied /login?sig=upstream-signature", []string{"Denied /login?sig=[redacted]"}, []string{"upstream-signature"}},
		{"encoded URL credentials", "Failed https://user:foo%20bar@silo.example/path?token=secret-value. Why?", []string{"/path", "Why?"}, []string{"user", "foo", "bar", "secret-value"}},
		{"nested relative query", "Failed /login?return=/api/v2/items?token=reflected-secret&page=2", []string{"?return=[redacted]&page=[redacted]"}, []string{"/api/v2/items", "reflected-secret", "page=2"}},
		{"nested encoded query name", "Failed /login?return=/items?%74oken=reflected-secret&page=2", []string{"?return=[redacted]&page=[redacted]"}, []string{"/items", "reflected-secret", "page=2"}},
		{"quoted query", `Denied ?token="space secret"&page=2`, []string{"?token=[redacted]&page=[redacted]"}, []string{"space secret", "page=2"}},
		{"unterminated quoted query", `Denied ?token="space secret`, []string{"Denied"}, []string{"space secret"}},
		{"encoded query names", "Failed /path?%74oken=reflected-secret&page=2&%41PI_KEY=another-secret", []string{"?%74oken=[redacted]&page=[redacted]&%41PI_KEY=[redacted]"}, []string{"reflected-secret", "another-secret", "page=2"}},
		{"key query", "Denied /path?key=reflected-secret&page=2", []string{"?key=[redacted]&page=[redacted]"}, []string{"reflected-secret", "page=2"}},
		{"encoded query value", "Failed /path?token=foo%20bar&page=2. Why?", []string{"?token=[redacted]&page=[redacted]", "Why?"}, []string{"foo", "bar", "page=2"}},
		{"lowercase escape", "configured%2dkey is invalid", []string{"is invalid"}, []string{"configured%2dkey"}},
		{"quoted bearer", `Denied "Authorization": "Bearer reflected-token". Check the account.`, []string{"Denied", "Check the account."}, []string{"Authorization", "reflected-token"}},
		{"bare header", "Denied Authorization: reflected-secret", []string{"Denied"}, []string{"reflected-secret", "Authorization"}},
		{"padded basic empty password", "Basic dTo= denied. Check configuration.", []string{"denied.", "Check configuration."}, []string{"dTo="}},
		{"bearer", "Denied Bearer reflected-token. Check the account.", []string{"Denied", "Check the account."}, []string{"reflected-token"}},
		{"basic", "Denied Basic dXNlcjpwYXNz. Check the account.", []string{"Denied", "Check the account."}, []string{"dXNlcjpwYXNz"}},
		{"authorization", "Authorization: Basic dXNlcjpwYXNz denied. Check the account.", []string{"Check the account."}, []string{"Authorization", "dXNlcjpwYXNz"}},
		{"header credential", "Authorization=Bearer token-value rejected. Check configuration.", []string{"Check configuration."}, []string{"Authorization", "token-value"}},
		{"query secrets", "Failed /api/v2/libraries?apikey=query-key&token=query-token&page=2. Why?", []string{"?apikey=[redacted]&token=[redacted]&page=[redacted]", "Why?"}, []string{"query-key", "query-token", "page=2"}},
		{"query aliases", "Failed ?API_KEY=api-value&access_token=access-value&refresh_token=refresh-value", []string{"Failed"}, []string{"api-value", "access-value", "refresh-value"}},
		{"configured key", "configured-key and configured%2Dkey are invalid. Why?", []string{"Why?"}, []string{"configured-key", "configured%2Dkey"}},
		{"URL secrets", "Failed https://user:password@silo.example/api/v2/libraries?token=url-token. Why?", []string{"/api/v2/libraries", "Why?"}, []string{"user", "password", "url-token"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusForbidden)
				_ = json.NewEncoder(w).Encode(map[string]string{"detail": tc.detail})
			}))
			defer server.Close()
			c := connection()
			c.URL = server.URL
			client, err := silo.New(c, "configured-key", time.Second, zerolog.Nop(), nil)
			require.NoError(t, err)
			_, err = client.Libraries(t.Context())
			require.ErrorIs(t, err, silo.ErrUnauthorized)
			for _, value := range tc.keep {
				require.Contains(t, err.Error(), value)
			}
			for _, secret := range tc.hide {
				require.NotContains(t, err.Error(), secret)
			}
		})
	}
}
