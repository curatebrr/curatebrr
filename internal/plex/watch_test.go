// SPDX-License-Identifier: GPL-2.0-or-later

package plex

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/store"
)

func TestWatchReads(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		rows       int
		err        error
	}{
		{name: "numeric account", body: `{"MediaContainer":{"Metadata":[{"ratingKey":"1","sessionKey":"2","librarySectionID":"","Session":{"id":"s"},"User":{"id":42,"title":"Shared"}}]}}`, rows: 1},
		{name: "string account", body: `{"MediaContainer":{"Metadata":[{"ratingKey":"1","sessionKey":"2","Session":{"id":"s"},"User":{"id":"42","title":"Shared"}}]}}`, rows: 1},
		{name: "empty", body: `{"MediaContainer":{"size":0}}`},
		{name: "bad container", body: `{}`, err: ErrResponse},
		{name: "missing rows", body: `{"MediaContainer":{}}`, err: ErrResponse},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, "application/json", r.Header.Get("Accept"))
				assert.Equal(t, "token", r.Header.Get("X-Plex-Token"))
				switch r.URL.Path {
				case "/identity":
					_, _ = w.Write([]byte(`{"MediaContainer":{"machineIdentifier":"machine"}}`))
				case "/status/sessions":
					_, _ = w.Write([]byte(tc.body))
				case "/library/metadata/1":
					assert.Equal(t, "1", r.URL.Query().Get("includeGuids"))
					_, _ = w.Write([]byte(`{"MediaContainer":{"Metadata":[{"ratingKey":"1"}]}}`))
				default:
					w.WriteHeader(404)
				}
			}))
			defer srv.Close()
			c, err := New(store.Connection{URL: srv.URL}, "token", time.Second, zerolog.Nop(), nil)
			require.NoError(t, err)
			id, err := c.Identity(t.Context())
			require.NoError(t, err)
			require.Equal(t, "machine", id)
			poll, err := c.Sessions(t.Context())
			if tc.err != nil {
				require.ErrorIs(t, err, tc.err)
				return
			}
			require.NoError(t, err)
			require.Len(t, poll.Items, tc.rows)
			for _, row := range poll.Items {
				require.Equal(t, "42", row.User.ID.String())
				require.Empty(t, row.LibraryID())
				require.Nil(t, row.Duration)
				require.Nil(t, row.ViewOffset)
			}
			_, err = c.WatchMetadata(t.Context(), "1")
			require.NoError(t, err)
		})
	}
}
