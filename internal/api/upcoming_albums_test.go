// SPDX-License-Identifier: GPL-2.0-or-later

package api_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/api"
	"github.com/curatebrr/curatebrr/internal/auth"
	"github.com/curatebrr/curatebrr/internal/connections"
	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
)

func TestReadSelectedUpcomingAlbumSource(t *testing.T) {
	for _, row := range []struct {
		name                          string
		monitored, empty, unavailable bool
	}{
		{name: "Calendar artist monitored", monitored: true},
		{name: "Calendar artist unmonitored"},
		{name: "Calendar empty", empty: true},
		{name: "Calendar unavailable", unavailable: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			reads := 0
			remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/api/v1/calendar" {
					t.Errorf("upcoming albums must not read the media server: %s", r.URL.Path)
					w.WriteHeader(404)
					return
				}
				assert.Equal(t, "GET", r.Method)
				assert.Equal(t, "true", r.URL.Query().Get("unmonitored"))
				assert.Equal(t, "true", r.URL.Query().Get("includeArtist"))
				assert.Empty(t, r.URL.Query().Get("start"))
				assert.Empty(t, r.URL.Query().Get("end"))
				reads++
				if row.unavailable {
					w.WriteHeader(503)
					return
				}
				if row.empty {
					_, err := w.Write([]byte(`[]`))
					assert.NoError(t, err)
					return
				}
				assert.NoError(t, json.NewEncoder(w).Encode([]map[string]any{{"id": 9, "foreignAlbumId": "release-id", "title": "Tomorrow", "releaseDate": "2026-11-22T00:00:00Z", "artist": map[string]any{"id": 7, "foreignArtistId": "artist-id", "artistName": "Known artist", "monitored": row.monitored}}}))
			}))
			defer remote.Close()
			f := newMovieAPI(t, http.DefaultTransport)
			_, err := f.db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Requests: true}, Kind: "lidarr", Name: "Music", URL: remote.URL}, "lidarr-key")
			require.NoError(t, err)
			_, err = f.db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Requests: true}, Kind: "plex", Name: "Plex", URL: remote.URL, Libraries: []store.Library{{ID: "music", Name: "Music", Type: "artist"}}, SelectedLibraries: []string{"music"}}, "plex-key")
			require.NoError(t, err)
			f.router, err = api.NewRouter(auth.New(f.db, false), connections.New(f.db, nil, zerolog.Nop()), api.WithRequests(f.requests.Routes()), api.WithDiscover(f.requests.Discovery()))
			require.NoError(t, err)
			response := f.call("GET", "/api/discover", nil, true)
			require.Equal(t, 200, response.Code)
			type albumRow struct {
				Kind, Row, Status, Reason string
				Albums                    []struct {
					Title, ReleaseDate string
					Artist             struct{ Monitored bool }
				}
			}
			var result struct{ Rows []albumRow }
			require.NoError(t, json.Unmarshal(response.Body.Bytes(), &result))
			index := slices.IndexFunc(result.Rows, func(r albumRow) bool { return r.Kind == "album" && r.Row == "upcoming" })
			require.NotEqual(t, -1, index, "discovery carries the upcoming albums row")
			albums := result.Rows[index]
			require.Equal(t, 1, reads)
			if row.unavailable {
				require.Equal(t, "unknown", albums.Status)
				require.NotEmpty(t, albums.Reason)
				return
			}
			require.Equal(t, "available", albums.Status)
			if row.empty {
				require.Empty(t, albums.Albums)
				require.NotEmpty(t, albums.Reason)
				return
			}
			require.Len(t, albums.Albums, 1)
			require.Equal(t, "Tomorrow", albums.Albums[0].Title)
			require.Equal(t, "2026-11-22T00:00:00Z", albums.Albums[0].ReleaseDate)
			require.Equal(t, row.monitored, albums.Albums[0].Artist.Monitored)
			require.NotContains(t, response.Body.String(), "libraryStatus", "upcoming albums carry no per-album library status")
		})
	}
}
