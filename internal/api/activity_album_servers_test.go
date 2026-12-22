// SPDX-License-Identifier: GPL-2.0-or-later

package api_test

import (
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/dispatch"
	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/requests"
	"github.com/curatebrr/curatebrr/internal/store"
	"github.com/curatebrr/curatebrr/internal/store/storetest"
)

// confirmAlbums runs the dispatch album pass at now, which reads each due
// album's Lidarr scope and its Plex copy and records the confirmation.
func confirmAlbums(t *testing.T, f *movieAPI, now time.Time) {
	t.Helper()
	anchor := filepath.Join(t.TempDir(), "anchor")
	require.NoError(t, os.WriteFile(anchor, nil, 0o600))
	runner := dispatch.New(f.db, 2*time.Minute, zerolog.Nop(), f.transport,
		dispatch.WithAnchorPath(anchor), dispatch.WithAlbumReader(requests.NewMusicLookup(f.db, zerolog.Nop(), f.transport, time.Now)))
	_, err := runner.CheckAlbums(t.Context(), now)
	require.NoError(t, err)
}

func TestActivityAlbumCachedScopeLinksBothServers(t *testing.T) {
	const group = "22222222-2222-4222-8222-222222222222"
	const release = "33333333-3333-4333-8333-333333333333"
	reads := map[string]int{}
	scopeReads := 0
	f := newMovieAPI(t, requestTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host == "lidarr.invalid" {
			scopeReads++
			require.Equal(t, "/api/v1/album", r.URL.Path)
			return radarrResponse(200, `[{"id":8,"title":"Album","foreignAlbumId":"`+group+`","statistics":{"totalTrackCount":2},"releases":[{"foreignReleaseId":"`+release+`","trackCount":2,"monitored":true}]}]`), nil
		}
		reads[r.URL.Host]++
		switch r.URL.Path {
		case "/identity":
			return radarrResponse(200, `{"MediaContainer":{"machineIdentifier":"machine"}}`), nil
		case "/library/sections/music/all":
			return radarrResponse(200, `{"MediaContainer":{"size":1,"Metadata":[{"ratingKey":"album","type":"album","title":"Album","parentTitle":"Artist","Guid":[{"id":"mbid://`+release+`"}]}]}}`), nil
		case "/library/metadata/album/children":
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
	at := time.Now().UTC()
	folder := "/Music/Artist/Album"
	payload := []byte(`{"album":{"mbId":"` + group + `","title":"Album"},"artist":{"name":"Artist"}}`)
	servers := make([]store.Connection, 0, 2)
	for _, host := range []string{"first.invalid", "second.invalid"} {
		server, err := f.db.CreateConnection(ctx, store.Connection{Uses: &groups.Uses{Refreshes: true}, Kind: "plex", URL: "http://" + host,
			Libraries: []store.Library{{ID: "music", Type: "artist", Paths: []string{"/Music"}}}, SelectedLibraries: []string{"music"}}, "token")
		require.NoError(t, err)

		servers = append(servers, server)
	}
	require.NoError(t, f.db.SaveLidarrWebhook(ctx, lidarr, store.ArrEvent{Type: "Download", Date: at, Payload: payload}, []string{folder}))
	for _, server := range servers {
		require.NoError(t, f.db.RecordAlbumRefreshSent(ctx, server, folder, at, at))
	}
	confirmAlbums(t, f, at)
	require.Equal(t, 1, scopeReads, "the second server uses the cached Lidarr scope")
	for _, server := range servers {
		reads = map[string]int{}
		link := "/api/activity/open?" + url.Values{"connectionId": {server.ID}, "lidarrId": {lidarr.ID}, "identity": {group}}.Encode()
		opened := f.call("GET", link, nil, true)
		require.Equal(t, 302, opened.Code, opened.Body.String())
		address, err := url.Parse(server.URL)
		require.NoError(t, err)
		require.Equal(t, server.URL+"/web/index.html#!/server/machine/details?key=%2Flibrary%2Fmetadata%2Falbum", opened.Header().Get("Location"))
		require.Equal(t, map[string]int{address.Host: 2}, reads)
	}
}
