// SPDX-License-Identifier: GPL-2.0-or-later

package api_test

import (
	"encoding/json"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
	"github.com/curatebrr/curatebrr/internal/store/storetest"
)

// A newer confirmation of the same album moves the link to where Plex holds it
// now, while the digest keeps the first confirmation time.
func TestActivityAlbumLinkFollowsNewerConfirmation(t *testing.T) {
	group := "22222222-2222-4222-8222-222222222222"
	first := "33333333-3333-4333-8333-333333333333"
	for _, scenario := range []struct {
		name, edition, library, folder, key string
	}{
		{name: "edition upgrade", edition: "44444444-4444-4444-8444-444444444444", library: "music", folder: "/Music/Artist/Album", key: "upgraded-album"},
		{name: "library move", edition: first, library: "other", folder: "/Other/Artist/Album", key: "moved-album"},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			reads := 0
			section, edition, key := "music", first, "first-album"
			f := newMovieAPI(t, requestTransport(func(r *http.Request) (*http.Response, error) {
				if r.URL.Host == "lidarr.invalid" {
					return radarrResponse(200, `[{"id":8,"title":"Album","foreignAlbumId":"`+group+`","statistics":{"totalTrackCount":2},"releases":[{"foreignReleaseId":"`+edition+`","trackCount":2,"monitored":true}]}]`), nil
				}
				reads++
				switch r.URL.Path {
				case "/identity":
					return radarrResponse(200, `{"MediaContainer":{"machineIdentifier":"machine"}}`), nil
				case "/library/sections/" + section + "/all":
					return radarrResponse(200, `{"MediaContainer":{"size":1,"Metadata":[{"ratingKey":"`+key+`","type":"album","title":"Album","parentTitle":"Artist","Guid":[{"id":"mbid://`+edition+`"}]}]}}`), nil
				case "/library/sections/music/all", "/library/sections/other/all":
					return radarrResponse(200, `{"MediaContainer":{"size":0,"Metadata":[]}}`), nil
				case "/library/metadata/" + key + "/children":
					return radarrResponse(200, `{"MediaContainer":{"size":2,"Metadata":[{"ratingKey":"t1","type":"track","index":1},{"ratingKey":"t2","type":"track","index":2}]}}`), nil
				default:
					t.Fatalf("unexpected upstream %s", r.URL)
					return nil, nil
				}
			}))
			f.restart(storetest.BeforeHistory())
			ctx := t.Context()
			lidarr, err := f.db.CreateConnection(ctx, store.Connection{Uses: &groups.Uses{Requests: true, Refreshes: true}, Kind: "lidarr", Webhook: &store.WebhookCredentials{Username: "test", PasswordHash: "fixture"}, URL: "http://lidarr.invalid"}, "key")
			require.NoError(t, err)
			server, err := f.db.CreateConnection(ctx, store.Connection{Uses: &groups.Uses{Refreshes: true}, Kind: "plex", URL: "http://plex.invalid", Libraries: []store.Library{
				{ID: "music", Type: "artist", Paths: []string{"/Music"}},
				{ID: "other", Type: "artist", Paths: []string{"/Other"}},
			}, SelectedLibraries: []string{"music", "other"}}, "token")
			require.NoError(t, err)
			payload := []byte(`{"album":{"mbId":"` + group + `","title":"Album"},"artist":{"name":"Artist"}}`)
			confirm := func(at time.Time, folder string) {
				t.Helper()
				require.NoError(t, f.db.SaveLidarrWebhook(ctx, lidarr, store.ArrEvent{Type: "Download", Date: at, Payload: payload}, []string{folder}))
				require.NoError(t, f.db.RecordAlbumRefreshSent(ctx, server, folder, at, at))
				confirmAlbums(t, f, at)
			}
			at := time.Now().UTC().Truncate(time.Second)
			confirm(at, "/Music/Artist/Album")
			link := "/api/activity/open?" + url.Values{"connectionId": {server.ID}, "lidarrId": {lidarr.ID}, "identity": {group}}.Encode()
			before := f.call("GET", link, nil, true)
			require.Equal(t, 302, before.Code, before.Body.String())

			section, edition, key = scenario.library, scenario.edition, scenario.key
			confirm(at.Add(time.Hour), scenario.folder)
			reads = 0
			after := f.call("GET", link, nil, true)
			require.Equal(t, 302, after.Code, after.Body.String())
			require.Contains(t, after.Header().Get("Location"), url.QueryEscape("/library/metadata/"+scenario.key))
			require.Equal(t, 2, reads)

			digest := f.call("GET", "/api/activity?since="+url.QueryEscape(at.Add(-time.Second).Format(time.RFC3339Nano)), nil, true)
			require.Equal(t, 200, digest.Code, digest.Body.String())
			var result struct {
				Albums []struct {
					ConfirmedAt  time.Time `json:"confirmedAt"`
					MediaServers []any     `json:"mediaServers"`
				} `json:"albums"`
			}
			require.NoError(t, json.Unmarshal(digest.Body.Bytes(), &result))
			require.Len(t, result.Albums, 1)
			require.Len(t, result.Albums[0].MediaServers, 1, "the newer confirmation replaces the server's earlier one")
			require.True(t, result.Albums[0].ConfirmedAt.Equal(at), "the digest keeps the first confirmation time")
		})
	}
}
