// SPDX-License-Identifier: GPL-2.0-or-later

package api_test

import (
	"encoding/json/v2"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
)

func TestActivityAlbumLinks(t *testing.T) {
	for _, scenario := range []string{"hit", "release alias", "artist credit", "gone", "wrong artist", "ambiguous", "paginated", "rotated", "deselected", "deleted", "legacy"} {
		t.Run(scenario, func(t *testing.T) {
			reads := 0
			group := "22222222-2222-4222-8222-222222222222"
			release := "33333333-3333-4333-8333-333333333333"
			f := newMovieAPI(t, requestTransport(func(r *http.Request) (*http.Response, error) {
				reads++
				if scenario == "rotated" {
					require.Equal(t, "new-token", r.Header.Get("X-Plex-Token"))
				}
				switch r.URL.Path {
				case "/identity":
					return radarrResponse(200, `{"MediaContainer":{"machineIdentifier":"album-machine"}}`), nil
				case "/library/sections/music/all":
					require.Equal(t, "9", r.URL.Query().Get("type"))
					require.Equal(t, "Album", r.URL.Query().Get("title"))
					require.Equal(t, "1", r.URL.Query().Get("includeGuids"))
					if scenario == "gone" {
						return radarrResponse(200, `{"MediaContainer":{"size":0,"Metadata":[]}}`), nil
					}
					if scenario == "ambiguous" {
						return radarrResponse(200, `{"MediaContainer":{"size":2,"Metadata":[{"ratingKey":"a","type":"album","title":"Album","parentTitle":"Artist"},{"ratingKey":"b","type":"album","title":"Album","parentTitle":"Artist"}]}}`), nil
					}
					id, artist := group, "Someone Else"
					if scenario == "release alias" {
						id = release
					}
					if scenario == "artist credit" || scenario == "wrong artist" || scenario == "paginated" {
						id = ""
						artist = "Artist"
					}
					if scenario == "wrong artist" {
						artist = "Someone Else"
					}
					metadata := map[string]any{"ratingKey": "live-album", "type": "album", "title": "Album", "parentTitle": artist}
					if id != "" {
						metadata["Guid"] = []map[string]string{{"id": "mbid://" + id}}
					}
					container := map[string]any{"size": 1, "Metadata": []any{metadata}}
					if scenario == "paginated" {
						container["totalSize"] = 10
						container["offset"] = 0
					}
					data, err := json.Marshal(map[string]any{"MediaContainer": container})
					require.NoError(t, err)
					return radarrResponse(200, string(data)), nil
				default:
					t.Fatalf("unexpected upstream %s", r.URL)
					return nil, nil
				}
			}))
			ctx := t.Context()
			lidarr, err := f.db.CreateConnection(ctx, store.Connection{Uses: &groups.Uses{Requests: true, Refreshes: true}, Kind: "lidarr", Webhook: &store.WebhookCredentials{Username: "test", PasswordHash: "fixture"}, URL: "http://lidarr.invalid"}, "key")
			require.NoError(t, err)
			server, err := f.db.CreateConnection(ctx, store.Connection{Uses: &groups.Uses{Refreshes: true}, Kind: "plex", URL: "http://plex.invalid", Libraries: []store.Library{{ID: "music", Type: "artist", Paths: []string{"/Music"}}}, SelectedLibraries: []string{"music"}}, "token")
			require.NoError(t, err)
			at := time.Now().UTC()
			payload := []byte(`{"album":{"mbId":"` + group + `","title":"Album"},"artist":{"mbId":"artist","name":"Artist"}}`)
			require.NoError(t, f.db.SaveLidarrWebhook(ctx, lidarr, store.ArrEvent{Type: "Download", Date: at, Payload: payload}, []string{"/Music/Artist/Album"}))
			require.NoError(t, f.db.RecordAlbumRefreshSent(ctx, server, "/Music/Artist/Album", at, at))
			checks, err := f.db.AlbumChecks(ctx)
			require.NoError(t, err)
			require.Len(t, checks, 1)
			scope := store.AlbumScope{Tracks: 2, ReleaseIDs: []string{release}}
			require.NoError(t, f.db.SaveAlbumScope(ctx, checks[0], scope))
			library := "music"
			if scenario == "legacy" {
				library = ""
			}
			require.NoError(t, f.db.ConfirmAlbum(ctx, checks[0], at, 2, 2, store.AlbumMatch{LibraryID: library}))
			digest := f.call("GET", "/api/activity?since="+url.QueryEscape(at.Add(-time.Second).Format(time.RFC3339Nano)), nil, true)
			require.Equal(t, 200, digest.Code, digest.Body.String())
			var result struct {
				Albums []struct {
					MediaServers []struct {
						NativeURL string `json:"nativeUrl"`
					} `json:"mediaServers"`
				} `json:"albums"`
			}
			require.NoError(t, json.Unmarshal(digest.Body.Bytes(), &result))
			require.Len(t, result.Albums, 1)
			require.Len(t, result.Albums[0].MediaServers, 1)
			require.Zero(t, reads, "digest makes no upstream requests")
			link := result.Albums[0].MediaServers[0].NativeURL
			if scenario == "legacy" {
				require.Empty(t, link)
				return
			}
			require.NotEmpty(t, link)
			require.NotContains(t, link, "revision=")
			switch scenario {
			case "rotated":
				_, err = f.db.UpdateConnection(ctx, server, new("new-token"))
				require.NoError(t, err)
			case "deselected":
				server.SelectedLibraries = nil
				_, err = f.db.UpdateConnection(ctx, server, nil)
				require.NoError(t, err)
			case "deleted":
				require.NoError(t, f.db.DeleteConnection(ctx, server.ID))
			}
			opened := f.call("GET", link, nil, true)
			switch scenario {
			case "hit", "release alias", "artist credit", "rotated":
				require.Equal(t, 302, opened.Code, opened.Body.String())
				require.Equal(t, "http://plex.invalid/web/index.html#!/server/album-machine/details?key=%2Flibrary%2Fmetadata%2Flive-album", opened.Header().Get("Location"))
				require.Equal(t, 2, reads)
			default:
				require.Equal(t, 404, opened.Code, opened.Body.String())
				require.Empty(t, opened.Header().Get("Location"))
				want := 1 // One album listing finds no single match.
				if scenario == "deselected" || scenario == "deleted" {
					want = 0
				}
				require.Equal(t, want, reads)
			}
		})
	}
}
