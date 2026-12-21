// SPDX-License-Identifier: GPL-2.0-or-later

package silo_test

import (
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/silo"
	"github.com/curatebrr/curatebrr/internal/store"
)

func TestPlaybackHistoryContractFixtures(t *testing.T) {
	for _, shape := range []string{"build-1353", "main"} {
		t.Run(shape, func(t *testing.T) {
			data, err := fs.ReadFile(os.DirFS("testdata/watch"), shape+".json")
			require.NoError(t, err)
			caps, err := os.ReadFile("testdata/watch/capabilities.json")
			require.NoError(t, err)
			remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, "Bearer synthetic", r.Header.Get("Authorization"))
				assert.Empty(t, r.Header.Get("X-Profile-Id"))
				switch r.URL.Path {
				case "/api/v2/system/identity":
					_, err := w.Write([]byte(`{"server_id":"installation"}`))
					assert.NoError(t, err)
				case "/api/v2/admin/playback-history/capabilities":
					if shape == "build-1353" {
						w.WriteHeader(404)
						return
					}
					_, err := w.Write(caps)
					assert.NoError(t, err)
				case "/api/v2/admin/playback-history":
					assert.Equal(t, "200", r.URL.Query().Get("limit"))
					assert.Equal(t, "opaque", r.URL.Query().Get("cursor"))
					assert.Equal(t, "2026-01-01T00:00:00Z", r.URL.Query().Get("ended_after"))
					_, err := w.Write(data)
					assert.NoError(t, err)
				default:
					t.Errorf("unexpected path %s", r.URL.Path)
					w.WriteHeader(404)
				}
			}))
			defer remote.Close()
			c, err := silo.New(store.Connection{URL: remote.URL, ProfileID: "secondary-profile"}, "synthetic", time.Second, zerolog.Nop(), nil)
			require.NoError(t, err)
			id, err := c.Identity(t.Context())
			require.NoError(t, err)
			require.Equal(t, "installation", id)
			available, err := c.HistoryAvailable(t.Context())
			require.NoError(t, err)
			require.True(t, available)
			page, err := c.PlaybackHistory(t.Context(), "opaque", "2026-01-01T00:00:00Z")
			require.NoError(t, err)
			require.Len(t, page.Items, 1)
			require.True(t, page.Page.HasMore)
			require.NotEmpty(t, page.Page.NextCursor)
			require.Equal(t, "sess-9007199254740993", page.Items[0].SessionID)
			if shape == "build-1353" {
				require.Nil(t, page.Items[0].PlayedSeconds)
				require.Nil(t, page.Items[0].PausedSeconds)
			} else {
				require.Nil(t, page.Items[0].WatchedSeconds)
				require.Equal(t, new(float64(120)), page.Items[0].PlayedSeconds)
			}
		})
	}
}
