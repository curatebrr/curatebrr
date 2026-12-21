// SPDX-License-Identifier: GPL-2.0-or-later

package plex

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/store"
)

func TestSessionlessValidation(t *testing.T) {
	for _, tc := range []struct {
		name, items   string
		kept, skipped int
	}{
		{"Plexamp", `[{"sessionKey":"39","ratingKey":"3120","User":{"id":"1"},"Player":{"product":"Plexamp"}}]`, 1, 0},
		{"empty id", `[{"sessionKey":"39","ratingKey":"3120","User":{"id":"1"},"Session":{"id":""}}]`, 1, 0},
		{"missing key", `[{"ratingKey":"3120","User":{"id":"1"}}]`, 0, 1},
		{"missing item", `[{"sessionKey":"39","User":{"id":"1"}}]`, 0, 1},
		{"missing viewer", `[{"sessionKey":"39","ratingKey":"3120"}]`, 0, 1},
		{"duplicate key", `[{"sessionKey":"39","ratingKey":"3120","User":{"id":"1"}},{"sessionKey":"39","ratingKey":"3121","User":{"id":"42"},"Session":{"id":"other"}}]`, 0, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = fmt.Fprintf(w, `{"MediaContainer":{"Metadata":%s}}`, tc.items)
			}))
			defer srv.Close()
			client, err := New(store.Connection{URL: srv.URL}, "fake", time.Second, zerolog.Nop(), nil)
			require.NoError(t, err)
			poll, err := client.Sessions(t.Context())
			require.NoError(t, err)
			require.Len(t, poll.Items, tc.kept)
			require.Equal(t, tc.skipped, poll.Skipped)
			if tc.name == "duplicate key" {
				require.True(t, poll.SkippedKeys["39"])
			}
		})
	}
}
