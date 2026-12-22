// SPDX-License-Identifier: GPL-2.0-or-later

package dispatch_test

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
	"github.com/curatebrr/curatebrr/internal/store/storetest"
)

func TestRestartWithRecordedDestination(t *testing.T) {
	for _, tc := range []struct {
		name  string
		state store.ConfirmationState
		sends int
	}{
		{"receipt", store.ConfirmationPending, 0},
		{"confirmation disabled", store.ConfirmationSent, 0},
		{"new import", store.ConfirmationPending, 1},
		{"new server", store.ConfirmationPending, 1},
		{"shared with Lidarr", store.ConfirmationPending, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newPassFixture(t)
			ctx := t.Context()
			f.importTitle(t)
			servers, err := f.db.Connections(ctx)
			require.NoError(t, err)
			var server store.Connection
			for _, c := range servers {
				if c.Kind == "silo" {
					server = c
				}
			}
			title := f.title()
			pending, err := f.db.PendingRefreshFolder(ctx, title.Path)
			require.NoError(t, err)
			targets, err := f.db.RefreshTargets(ctx, server, title.Path, pending)
			require.NoError(t, err)
			require.Len(t, targets, 1)
			targets[0].State = tc.state
			require.NoError(t, f.db.RecordRefreshSent(ctx, server, targets, f.now, false))
			switch tc.name {
			case "new import":
				event := store.ArrEvent{HistoryID: 2, TitleID: title.ID, TitleKey: title.Key, Type: "downloadFolderImported", Date: f.now, Payload: json.RawMessage(`{"data":{"importedPath":"/Movies/Test {tmdb-7}/movie.mkv"}}`)}
				require.NoError(t, f.db.SaveArrPoll(ctx, f.source, f.now, []store.ArrEvent{event}, []store.ArrTitle{title}, false))
			case "new server":
				server.URL = "http://replacement.invalid"
				_, err = f.db.UpdateConnection(ctx, server, nil)
				require.NoError(t, err)
			case "shared with Lidarr":
				music, err := f.db.CreateConnection(ctx, store.Connection{Kind: "lidarr", URL: "http://music.invalid", Uses: &groups.Uses{Refreshes: true}, Webhook: &store.WebhookCredentials{Username: "test", PasswordHash: "fixture"}}, "key")
				require.NoError(t, err)
				require.NoError(t, f.db.SaveLidarrWebhook(ctx, music, store.ArrEvent{Type: "Download", Date: f.now, Payload: json.RawMessage(`{}`)}, []string{title.Path}))
			}
			require.NoError(t, f.service.Dispatch(ctx, f.now.Add(time.Hour)))
			require.Equal(t, tc.sends, f.refreshes)
			pending, err = f.db.PendingRefreshes(ctx)
			require.NoError(t, err)
			require.Empty(t, pending)
		})
	}
}

func TestInterruptedLidarrDelivery(t *testing.T) {
	for _, tc := range []struct {
		name                     string
		mixed, replaceDuringSend bool
		want                     int
	}{
		{"album", false, false, 1},
		{"album and movie", true, false, 1},
		{"same clock, new activity during HTTP", true, true, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			f := newPassFixture(t)
			music, err := f.db.CreateConnection(ctx, store.Connection{Kind: "lidarr", URL: "http://music.invalid", Uses: &groups.Uses{Refreshes: true}, Webhook: &store.WebhookCredentials{Username: "test", PasswordHash: "fixture"}}, "key")
			require.NoError(t, err)
			save := func() error {
				return f.db.SaveLidarrWebhook(ctx, music, store.ArrEvent{Type: "Download", Date: f.now, Payload: json.RawMessage(`{}`)}, []string{f.title().Path})
			}
			require.NoError(t, save())
			if tc.mixed {
				f.importTitle(t)
			}
			calls := 0
			transport := dispatchTransport(func(*http.Request) (*http.Response, error) {
				calls++
				if calls == 1 && tc.replaceDuringSend {
					if err := save(); err != nil {
						return nil, err
					}
				}
				return &http.Response{StatusCode: http.StatusAccepted, Body: http.NoBody}, nil
			})
			interrupted := &failingRefreshStore{Store: f.db, operation: "complete", failures: 1}
			first := newDispatcher(t, interrupted, 0, zerolog.Nop(), transport)
			require.ErrorContains(t, first.Dispatch(ctx, f.now), "complete refresh failed")
			require.Equal(t, 1, calls)
			require.NoError(t, f.db.Close())
			f.db, err = storetest.Open(ctx, f.dbPath)
			require.NoError(t, err)
			resumed := newDispatcher(t, f.db, 0, zerolog.Nop(), transport)
			require.NoError(t, resumed.Dispatch(ctx, f.now))
			require.Equal(t, tc.want, calls)
			rows, err := f.db.PendingRefreshes(ctx)
			require.NoError(t, err)
			require.Empty(t, rows)
		})
	}
}
