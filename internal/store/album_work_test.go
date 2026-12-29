// SPDX-License-Identifier: GPL-2.0-or-later

package store_test

import (
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
	"github.com/curatebrr/curatebrr/internal/store/storetest"
)

func TestHeldAlbumsNameTheirInstallation(t *testing.T) {
	const folder = "/Music/Artist"
	for _, tc := range []struct {
		name            string
		paid            string
		owed            []string
		replaced, reuse bool
		want            []string
		known           bool
	}{
		{name: "only unpaid albums", paid: "a", owed: []string{"b"}, want: []string{"b"}, known: true},
		{name: "every unpaid album", paid: "a", owed: []string{"b", "c"}, want: []string{"b", "c"}, known: true},
		{name: "replaced installation", owed: []string{"b"}, replaced: true},
		{name: "replacement imports the same album", owed: []string{"b"}, replaced: true, reuse: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			now := time.Date(2026, 11, 5, 12, 0, 0, 0, time.UTC)
			db, err := storetest.Open(ctx, filepath.Join(t.TempDir(), "albums.db"), store.WithClock(func() time.Time { return now }))
			require.NoError(t, err)
			defer func() { require.NoError(t, db.Close()) }()
			server, err := db.CreateConnection(ctx, store.Connection{Kind: "silo", URL: "http://silo.invalid", ProfileID: "admin", Uses: &groups.Uses{Refreshes: true},
				Libraries: []store.Library{{ID: "music", Paths: []string{"/Music"}}}, SelectedLibraries: []string{"music"}}, "token")
			require.NoError(t, err)
			source, err := db.CreateConnection(ctx, store.Connection{Kind: "lidarr", URL: "http://one.invalid", Uses: &groups.Uses{Refreshes: true}, Webhook: &store.WebhookCredentials{Username: "test", PasswordHash: "fixture"}}, "key")
			require.NoError(t, err)
			album := func(id string) {
				now = now.Add(time.Minute)
				require.NoError(t, db.SaveLidarrWebhook(ctx, source, store.ArrEvent{Type: "Download", Date: now, Payload: json.RawMessage(`{"album":{"mbId":"` + id + `"}}`)}, []string{folder}))
			}
			if tc.paid != "" {
				album(tc.paid)
				rows, err := db.PendingRefreshes(ctx)
				require.NoError(t, err)
				require.NoError(t, db.RecordRefreshSent(ctx, server, nil, now, false, store.RefreshWork{Pending: rows}))
			}
			for _, id := range tc.owed {
				album(id)
			}
			rows, err := db.PendingRefreshes(ctx)
			require.NoError(t, err)
			require.NoError(t, db.HoldPendingRefresh(ctx, server, rows))
			require.NoError(t, db.CompleteRefresh(ctx, rows, []store.Connection{server}))
			if tc.replaced {
				source.URL = "http://two.invalid"
				key := "changed"
				source, err = db.UpdateConnection(ctx, source, &key)
				require.NoError(t, err)
			}
			if tc.reuse {
				album(tc.owed[0])
				rows, err := db.PendingRefreshes(ctx)
				require.NoError(t, err)
				require.NoError(t, db.CompleteRefresh(ctx, rows, []store.Connection{server}))
			}
			held, err := db.HeldRefresh(ctx, server.ID, folder)
			require.NoError(t, err)
			claimed, err := db.ClaimHeldRefresh(ctx, *held)
			require.NoError(t, err)
			require.NotNil(t, claimed)
			events, known, err := db.OwedAlbums(ctx, folder, claimed.Albums)
			require.NoError(t, err)
			require.Equal(t, tc.known, known)
			got := make([]string, 0, len(events))
			for _, e := range events {
				got = append(got, e.Album)
			}
			require.ElementsMatch(t, tc.want, got)
		})
	}
}
