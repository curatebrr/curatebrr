// SPDX-License-Identifier: GPL-2.0-or-later

package silo_test

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/silo"
)

func TestProfilesReadsNativeHouseholdWithoutProfileHeader(t *testing.T) {
	// Shape from Silo aa8b53eb contracts/api/v2/fixtures/list_profiles_ok.json.
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodGet, r.Method)
		assert.Equal(t, "/api/v2/profiles", r.URL.Path)
		assert.Equal(t, "Bearer test-secret", r.Header.Get("Authorization"))
		assert.NotContains(t, r.Header, "X-Profile-Id")
		_, _ = w.Write([]byte(`{"items":[{"id":"p-owner","name":"Laura","is_primary":true,"has_pin":false}],"avatar_upload_enabled":false,"max_advisory_age_supported":true,"require_advisory_age_supported":true}`))
	}))
	defer server.Close()
	c := connection()
	c.URL, c.ProfileID = server.URL, "nonexistent-profile"
	client, err := silo.New(c, "test-secret", time.Second, zerolog.Nop(), nil)
	require.NoError(t, err)
	profiles, err := client.Profiles(t.Context())
	require.NoError(t, err)
	require.Equal(t, []silo.Profile{{ID: "p-owner", Name: "Laura"}}, profiles)
}

func TestProfilesRejectsMalformedCollections(t *testing.T) {
	for _, body := range []string{`{}`, `{"items":null}`, `{"items":[{"name":"Laura"}]}`, `{"items":[{"id":"p-owner"}]}`} {
		t.Run(body, func(t *testing.T) {
			client, err := silo.New(connection(), "test-secret", time.Second, zerolog.Nop(), transportFunc(func(*http.Request) (*http.Response, error) {
				return response(http.StatusOK, body), nil
			}))
			require.NoError(t, err)
			_, err = client.Profiles(t.Context())
			require.ErrorIs(t, err, silo.ErrResponse)
		})
	}
}
