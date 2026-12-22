// SPDX-License-Identifier: GPL-2.0-or-later

package api_test

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
	"github.com/curatebrr/curatebrr/internal/store/storetest"
)

func TestActivityAlbumsReportEarliestConfirmation(t *testing.T) {
	for _, scenario := range []string{"after", "token rotation", "before", "equal", "removed", "generation", "revision", "several servers", "earlier server", "fraction after whole", "whole before fraction", "whole after fraction"} {
		t.Run(scenario, func(t *testing.T) {
			f := newMovieAPI(t, requestTransport(func(r *http.Request) (*http.Response, error) {
				t.Fatalf("digest contacted upstream %s", r.URL)
				return nil, nil
			}))
			f.restart(storetest.BeforeHistory())
			ctx := t.Context()
			lidarr, err := f.db.CreateConnection(ctx, store.Connection{Uses: &groups.Uses{Requests: true, Refreshes: true}, Kind: "lidarr", Webhook: &store.WebhookCredentials{Username: "test", PasswordHash: "fixture"}, Name: "Lidarr", URL: "http://lidarr.invalid"}, "key")
			require.NoError(t, err)
			server, err := f.db.CreateConnection(ctx, store.Connection{Uses: &groups.Uses{Refreshes: true}, Kind: "plex", Name: "Music", URL: "http://plex.invalid", Libraries: []store.Library{{ID: "music", Type: "artist", Paths: []string{"/Music"}}}, SelectedLibraries: []string{"music"}}, "token")
			require.NoError(t, err)
			at := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
			group := "22222222-2222-4222-8222-222222222222"
			payload := json.RawMessage(`{"eventType":"Download","artist":{"mbId":"11111111-1111-4111-8111-111111111111","name":"Artist"},"album":{"mbId":"` + group + `","title":"Album"},"trackFiles":[{"path":"/Music/Artist/Album/01.flac"}]}`)
			require.NoError(t, f.db.SaveLidarrWebhook(ctx, lidarr, store.ArrEvent{Type: "Download", Date: at.Add(-time.Hour), Payload: payload}, []string{"/Music/Artist/Album"}))
			servers := []store.Connection{server}
			if scenario == "several servers" || scenario == "earlier server" {
				second, err := f.db.CreateConnection(ctx, store.Connection{Uses: &groups.Uses{Refreshes: true}, Kind: "plex", Name: "Second", URL: "http://second.invalid", Libraries: server.Libraries, SelectedLibraries: server.SelectedLibraries}, "token")
				require.NoError(t, err)
				servers = append(servers, second)
			}
			for i, c := range servers {
				require.NoError(t, f.db.RecordAlbumRefreshSent(ctx, c, "/Music/Artist/Album", at.Add(-time.Minute), at))
				checks, err := f.db.AlbumChecks(ctx)
				require.NoError(t, err)
				require.Len(t, checks, 1)
				confirmedAt := at.Add(time.Duration(i) * time.Nanosecond)
				switch scenario {
				case "fraction after whole":
					confirmedAt = at.Add(500 * time.Millisecond)
				case "whole after fraction":
					confirmedAt = at.Add(time.Second)
				}
				require.NoError(t, f.db.ConfirmAlbum(ctx, checks[0], confirmedAt, 1, 1, store.AlbumMatch{}))
			}
			since := at.Add(-time.Second)
			switch scenario {
			case "fraction after whole":
				since = at
			case "whole before fraction", "whole after fraction":
				since = at.Add(500 * time.Millisecond)
			case "before":
				since = at.Add(time.Hour)
			case "equal":
				second, err := f.db.CreateConnection(ctx, store.Connection{Uses: &groups.Uses{Refreshes: true}, Kind: "plex", Name: "Fraction", URL: "http://fraction.invalid", Libraries: server.Libraries, SelectedLibraries: server.SelectedLibraries}, "token")
				require.NoError(t, err)
				require.NoError(t, f.db.RecordAlbumRefreshSent(ctx, second, "/Music/Artist/Album", at.Add(-time.Minute), at))
				checks, err := f.db.AlbumChecks(ctx)
				require.NoError(t, err)
				require.Len(t, checks, 1)
				require.NoError(t, f.db.ConfirmAlbum(ctx, checks[0], at.Add(time.Nanosecond), 1, 1, store.AlbumMatch{}))
				since = at
			case "earlier server":
				since = at.Add(30 * time.Second)
			case "removed":
				require.NoError(t, f.db.DeleteConnection(ctx, lidarr.ID))
			case "generation":
				lidarr.URL = "http://replacement.invalid"
				_, err = f.db.UpdateConnection(ctx, lidarr, nil)
				require.NoError(t, err)
			case "token rotation":
				_, err = f.db.UpdateConnection(ctx, server, new("rotated"))
				require.NoError(t, err)
			case "revision":
				server.URL = "http://replacement.invalid"
				_, err = f.db.UpdateConnection(ctx, server, nil)
				require.NoError(t, err)
			}
			w := f.call("GET", "/api/activity?since="+since.Format(time.RFC3339Nano), nil, true)
			require.Equal(t, 200, w.Code, w.Body.String())
			var result struct {
				Albums []struct {
					ConnectionID string `json:"connectionId"`
					Identity     string `json:"identity"`
					Title        string `json:"title"`
					Artist       struct {
						Identity string `json:"identity"`
						Name     string `json:"name"`
					} `json:"artist"`
					ArrURL       string    `json:"arrUrl"`
					ConfirmedAt  time.Time `json:"confirmedAt"`
					MediaServers []struct {
						ConnectionID string `json:"connectionId"`
						NativeURL    string `json:"nativeUrl"`
					} `json:"mediaServers"`
				} `json:"albums"`
				Unavailable map[string]string `json:"unavailable"`
			}
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &result))
			require.NotNil(t, result.Albums)
			require.Empty(t, result.Unavailable)
			if scenario != "after" && scenario != "token rotation" && scenario != "several servers" && scenario != "fraction after whole" && scenario != "whole after fraction" {
				require.Empty(t, result.Albums)
				return
			}
			require.Len(t, result.Albums, 1)
			album := result.Albums[0]
			require.Equal(t, lidarr.ID, album.ConnectionID)
			require.Equal(t, group, album.Identity)
			require.Equal(t, "Album", album.Title)
			require.Equal(t, "Artist", album.Artist.Name)
			require.Equal(t, "11111111-1111-4111-8111-111111111111", album.Artist.Identity)
			require.Equal(t, "http://lidarr.invalid/album/"+group, album.ArrURL)
			expectedAt := at
			switch scenario {
			case "fraction after whole":
				expectedAt = at.Add(500 * time.Millisecond)
			case "whole after fraction":
				expectedAt = at.Add(time.Second)
			}
			require.Equal(t, expectedAt, album.ConfirmedAt)
			require.Len(t, album.MediaServers, len(servers))
			for _, c := range album.MediaServers {
				require.Empty(t, c.NativeURL)
			}
		})
	}
}
