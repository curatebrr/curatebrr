// SPDX-License-Identifier: GPL-2.0-or-later

package api_test

import (
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
)

func TestActivityAlbumLinkRetainsConfirmationIdentity(t *testing.T) {
	for _, scenario := range []string{"new import pending", "rotated then new import pending"} {
		t.Run(scenario, func(t *testing.T) {
			reads := 0
			credential := "token"
			group := "22222222-2222-4222-8222-222222222222"
			edition := "33333333-3333-4333-8333-333333333333"
			f := newMovieAPI(t, requestTransport(func(r *http.Request) (*http.Response, error) {
				if r.URL.Host == "lidarr.invalid" {
					return radarrResponse(200, `[{"id":8,"title":"Album","foreignAlbumId":"`+group+`","statistics":{"totalTrackCount":2},"releases":[{"foreignReleaseId":"`+edition+`","trackCount":2,"monitored":true}]}]`), nil
				}
				reads++
				require.Equal(t, credential, r.Header.Get("X-Plex-Token"))
				switch r.URL.Path {
				case "/identity":
					return radarrResponse(200, `{"MediaContainer":{"machineIdentifier":"machine"}}`), nil
				case "/library/sections/music/all":
					return radarrResponse(200, `{"MediaContainer":{"size":1,"Metadata":[{"ratingKey":"same-album","type":"album","title":"Album","parentTitle":"Artist","Guid":[{"id":"mbid://`+edition+`"}]}]}}`), nil
				case "/library/metadata/same-album/children":
					return radarrResponse(200, `{"MediaContainer":{"size":2,"Metadata":[{"ratingKey":"t1","type":"track","index":1},{"ratingKey":"t2","type":"track","index":2}]}}`), nil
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
			payload := []byte(`{"album":{"mbId":"` + group + `","title":"Album"},"artist":{"name":"Artist"}}`)
			folder := "/Music/Artist/Album"
			require.NoError(t, f.db.SaveLidarrWebhook(ctx, lidarr, store.ArrEvent{Type: "Download", Date: at, Payload: payload}, []string{folder}))
			require.NoError(t, f.db.RecordAlbumRefreshSent(ctx, server, folder, at, at))
			confirmAlbums(t, f, at)
			reads = 0
			link := "/api/activity/open?" + url.Values{"connectionId": {server.ID}, "lidarrId": {lidarr.ID}, "identity": {group}}.Encode()
			before := f.call("GET", link, nil, true)
			require.Equal(t, 302, before.Code, before.Body.String())
			require.Equal(t, 2, reads)
			if scenario == "rotated then new import pending" {
				server, err = f.db.UpdateConnection(ctx, server, new("rotated-token"))
				require.NoError(t, err)
				credential = "rotated-token"
				reads = 0
				rotated := f.call("GET", link, nil, true)
				require.Equal(t, 302, rotated.Code, rotated.Body.String())
				require.Equal(t, before.Header().Get("Location"), rotated.Header().Get("Location"))
				require.Equal(t, 2, reads)
			}
			require.NoError(t, f.db.SaveLidarrWebhook(ctx, lidarr, store.ArrEvent{Type: "Download", Date: at.Add(time.Hour), Payload: payload}, []string{folder}))
			require.NoError(t, f.db.RecordAlbumRefreshSent(ctx, server, folder, at.Add(time.Hour), at.Add(time.Hour)))
			reads = 0
			after := f.call("GET", link, nil, true)
			require.Equal(t, 302, after.Code, "same Plex album still exists and its existing link must continue resolving")
			require.Equal(t, before.Header().Get("Location"), after.Header().Get("Location"))
			require.Equal(t, 2, reads)
		})
	}
}
