// SPDX-License-Identifier: GPL-2.0-or-later

package connections_test

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/connections"
	"github.com/curatebrr/curatebrr/internal/store/storetest"
)

func TestSiloLibraryProblemReachesConnectionResponseAndActivity(t *testing.T) {
	for _, target := range []string{"/libraries", "/"} {
		t.Run(target, func(t *testing.T) {
			db, err := storetest.Open(t.Context(), filepath.Join(t.TempDir(), "connections.db"))
			require.NoError(t, err)
			defer func() { require.NoError(t, db.Close()) }()
			var logs bytes.Buffer
			remote := connections.HTTPRemote{SiloTimeout: time.Second, Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: 404, Body: io.NopCloser(strings.NewReader(`{"detail":"Profile not found"}`))}, nil
			})}
			router := connections.New(db, remote, zerolog.New(&logs)).Routes()
			request := httptest.NewRequestWithContext(t.Context(), http.MethodPost, target, strings.NewReader(`{"kind":"silo","url":"http://silo.invalid?token=query-secret","profileId":"1","credential":"api-secret"}`))
			request.Header.Set("Content-Type", "application/json")
			result := httptest.NewRecorder()
			router.ServeHTTP(result, request)
			require.Equal(t, http.StatusBadGateway, result.Code)
			want := "GET /api/v2/libraries: 404 Profile not found"
			t.Run("UI response", func(t *testing.T) {
				require.JSONEq(t, `{"code":"silo_request_failed","error":"`+want+`"}`, result.Body.String())
			})
			var activity struct {
				Message string `json:"message"`
				OK      bool   `json:"ok"`
				Error   string `json:"error"`
			}
			require.NoError(t, json.Unmarshal(logs.Bytes(), &activity))
			require.Equal(t, "Connection activity", activity.Message)
			require.False(t, activity.OK)
			require.Equal(t, want, activity.Error)
			for _, secret := range []string{"api-secret", "query-secret", "Authorization", "Bearer", "?token="} {
				require.NotContains(t, logs.String()+result.Body.String(), secret)
			}
		})
	}
}
