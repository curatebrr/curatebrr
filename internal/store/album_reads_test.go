// SPDX-License-Identifier: GPL-2.0-or-later

package store_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
)

func TestAlbumConfirmationsSinceKeepsAllServersOfNewAlbums(t *testing.T) {
	for _, scenario := range []struct {
		name       string
		first      time.Duration
		second     time.Duration
		serverKind string
		since      time.Duration
		want       int
	}{
		{name: "earlier Plex confirmation excludes album", first: -time.Second, second: time.Second, serverKind: "plex"},
		{name: "all servers after cutoff", first: time.Second, second: 2 * time.Second, serverKind: "plex", want: 2},
		{name: "fractional confirmation after whole second", first: 500 * time.Millisecond, second: time.Second, serverKind: "plex", want: 2},
		{name: "same second candidates kept for exact comparison", first: 0, second: time.Second, serverKind: "plex", since: 500 * time.Millisecond, want: 2},
		{name: "earlier non-Plex confirmation cannot exclude album", first: -time.Second, second: time.Second, serverKind: "silo", want: 1},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			f := newAlbumFixture(t)
			first := f.plex
			if scenario.serverKind != "plex" {
				var err error
				first, err = f.db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Refreshes: true}, Kind: scenario.serverKind, Libraries: f.plex.Libraries, SelectedLibraries: f.plex.SelectedLibraries, URL: "http://silo.invalid"}, "key")
				require.NoError(t, err)
			}
			second, err := f.db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Refreshes: true}, Kind: "plex", Libraries: f.plex.Libraries, SelectedLibraries: f.plex.SelectedLibraries, URL: "http://second.invalid"}, "key")
			require.NoError(t, err)
			folder := "/Music/Artist/Album"
			payload := []byte(`{"album":{"mbId":"` + albumGroup + `","title":"Album"},"artist":{"name":"Artist"}}`)
			require.NoError(t, f.db.SaveLidarrWebhook(t.Context(), f.lidarr, store.ArrEvent{Type: "Download", Date: f.at.Add(-time.Minute), Payload: payload}, []string{folder}))
			for i, server := range []store.Connection{first, second} {
				require.NoError(t, f.db.RecordAlbumRefreshSent(t.Context(), server, folder, f.at, f.at))
				checks, err := f.db.AlbumChecks(t.Context())
				require.NoError(t, err)
				require.Len(t, checks, 1)
				at := f.at.Add(scenario.first)
				if i == 1 {
					at = f.at.Add(scenario.second)
				}
				require.NoError(t, f.db.ConfirmAlbum(t.Context(), checks[0], at, 1, 1, store.AlbumMatch{}))
			}
			rows, err := f.db.AlbumConfirmations(t.Context(), f.at.Add(scenario.since))
			require.NoError(t, err)
			require.Len(t, rows, scenario.want)
			for _, row := range rows {
				require.Equal(t, albumGroup, row.ReleaseGroupID)
				if row.ServerID == first.ID {
					require.Equal(t, f.at.Add(scenario.first), row.ConfirmedAt)
				} else {
					require.Equal(t, second.ID, row.ServerID)
					require.Equal(t, f.at.Add(scenario.second), row.ConfirmedAt)
				}
			}
		})
	}
}
