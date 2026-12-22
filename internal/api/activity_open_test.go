// SPDX-License-Identifier: GPL-2.0-or-later

package api_test

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
)

func TestActivityOpen(t *testing.T) {
	for _, kind := range []string{"plex", "silo"} {
		for _, scenario := range []string{"hit", "legacy revision", "token rotated", "changed URL", "deselected", "deleted", "unsupported", "miss"} {
			// These refusals happen before the server kind matters, so one kind covers them.
			if kind == "silo" && (scenario == "deselected" || scenario == "deleted" || scenario == "unsupported") {
				continue
			}
			t.Run(kind+"/"+scenario, func(t *testing.T) {
				reads := 0
				f := newMovieAPI(t, requestTransport(func(r *http.Request) (*http.Response, error) {
					reads++
					if scenario == "token rotated" {
						if kind == "plex" {
							require.Equal(t, "rotated-token", r.Header.Get("X-Plex-Token"))
						} else {
							require.Equal(t, "Bearer rotated-token", r.Header.Get("Authorization"))
						}
					}
					if scenario == "miss" {
						return radarrResponse(404, `{}`), nil
					}
					switch r.URL.Path {
					case "/identity":
						return radarrResponse(200, `{"MediaContainer":{"machineIdentifier":"fixture-machine"}}`), nil
					case "/library/sections/chosen/all":
						return radarrResponse(200, `{"MediaContainer":{"size":1,"Metadata":[{"ratingKey":"live-key","Guid":[{"id":"tmdb://603"}]}]}}`), nil
					case "/api/v2/catalog/items/movie-tmdb-603":
						return radarrResponse(200, `{"content_id":"movie-tmdb-603","type":"movie"}`), nil
					default:
						t.Fatalf("unexpected upstream %s", r.URL)
						return nil, nil
					}
				}))
				server, err := f.db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Requests: true, Refreshes: true}, Kind: kind, Name: kind, URL: "http://" + kind + ".invalid", Libraries: []store.Library{{ID: "chosen", Type: "movie"}}, SelectedLibraries: []string{"chosen"}}, "secret")
				require.NoError(t, err)
				q := url.Values{"connectionId": {server.ID}, "libraryId": {"chosen"}, "identity": {"tmdb:603"}}
				if scenario == "legacy revision" || scenario == "token rotated" {
					q.Set("revision", server.Revision)
				}
				if scenario == "changed URL" {
					server.URL = "http://replacement.invalid"
					_, err = f.db.UpdateConnection(t.Context(), server, nil)
					require.NoError(t, err)
				}
				if scenario == "token rotated" {
					_, err = f.db.UpdateConnection(t.Context(), server, new("rotated-token"))
					require.NoError(t, err)
				}
				if scenario == "deselected" {
					server.SelectedLibraries = nil
					_, err = f.db.UpdateConnection(t.Context(), server, nil)
					require.NoError(t, err)
				}
				if scenario == "deleted" {
					require.NoError(t, f.db.DeleteConnection(t.Context(), server.ID))
				}
				if scenario == "unsupported" {
					server, err = f.db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Requests: true, Refreshes: true}, Kind: "radarr", URL: "http://radarr.invalid"}, "secret")
					require.NoError(t, err)
					q.Set("connectionId", server.ID)
				}
				w := f.call("GET", "/api/activity/open?"+q.Encode(), nil, true)
				switch scenario {
				case "hit", "legacy revision", "token rotated", "changed URL":
					require.Equal(t, 302, w.Code, w.Body.String())
					expected := "http://silo.invalid/item/movie-tmdb-603"
					if kind == "plex" {
						expected = "http://plex.invalid/web/index.html#!/server/fixture-machine/details?key=%2Flibrary%2Fmetadata%2Flive-key"
					}
					if scenario == "changed URL" {
						expected = strings.Replace(expected, kind+".invalid", "replacement.invalid", 1)
					}
					require.Equal(t, expected, w.Header().Get("Location"))
					require.Positive(t, reads)
				default:
					require.Equal(t, 404, w.Code, w.Body.String())
					require.Empty(t, w.Header().Get("Location"))
					if scenario != "miss" {
						require.Zero(t, reads)
					}
				}
			})
		}
	}
}
