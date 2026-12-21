// SPDX-License-Identifier: GPL-2.0-or-later

package store_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/store"
)

func TestSupersededAlbumReceiptCannotOweOrConfirm(t *testing.T) {
	for _, oldSentAfterNewImport := range []bool{false, true} {
		t.Run(map[bool]string{false: "receipt delayed", true: "send delayed"}[oldSentAfterNewImport], func(t *testing.T) {
			f := newAlbumFixture(t)
			payload := []byte(`{"album":{"mbId":"` + albumGroup + `","title":"Album"},"artist":{"name":"Artist"}}`)
			oldFolder, newFolder := "/Music/Old/Album", "/Music/New/Album"
			require.NoError(t, f.db.SaveLidarrWebhook(t.Context(), f.lidarr, store.ArrEvent{Type: "Download", Date: f.at, Payload: payload}, []string{oldFolder}))
			require.NoError(t, f.db.SaveLidarrWebhook(t.Context(), f.lidarr, store.ArrEvent{Type: "Download", Date: f.at.Add(time.Minute), Payload: payload}, []string{newFolder}))
			sent := f.at.Add(30 * time.Second)
			if oldSentAfterNewImport {
				sent = f.at.Add(2 * time.Minute)
			}
			require.NoError(t, f.db.RecordAlbumRefreshSent(t.Context(), f.plex, oldFolder, sent, f.at.Add(3*time.Minute)))
			checks, err := f.db.AlbumChecks(t.Context())
			require.NoError(t, err)
			for _, check := range checks {
				require.NoError(t, f.db.ConfirmAlbum(t.Context(), check, f.at.Add(3*time.Minute), 2, 2, store.AlbumMatch{}))
			}
			require.Empty(t, f.confirmations(t), "superseded import must not set the first arrival time")
			require.Empty(t, checks, "only the newest Download across folders owes a check")
			require.NoError(t, f.db.RecordAlbumRefreshSent(t.Context(), f.plex, newFolder, f.at.Add(4*time.Minute), f.at.Add(6*time.Minute)))
			checks, err = f.db.AlbumChecks(t.Context())
			require.NoError(t, err)
			require.Len(t, checks, 1)
			require.NoError(t, f.db.ConfirmAlbum(t.Context(), checks[0], f.at.Add(6*time.Minute), 2, 2, store.AlbumMatch{}))
			rows := f.confirmations(t)
			require.Len(t, rows, 1)
			require.Equal(t, f.at.Add(6*time.Minute), rows[0].ConfirmedAt)
		})
	}
}

func TestLidarrDeletionRetiresAlbumChecksAndKeepsEvidence(t *testing.T) {
	for _, eventType := range []string{"AlbumDelete", "ArtistDelete"} {
		for _, receiptLate := range []bool{false, true} {
			t.Run(eventType+map[bool]string{false: "/owed", true: "/late receipt"}[receiptLate], func(t *testing.T) {
				f := newAlbumFixture(t)
				check := f.imported(t, "/Music/Artist/Album", f.at)
				require.NoError(t, f.db.ConfirmAlbum(t.Context(), check, f.at.Add(2*time.Minute), 2, 2, store.AlbumMatch{}))
				evidence := f.confirmations(t)
				newFolder := "/Music/Artist/Album"
				if receiptLate {
					newFolder = "/Music/Artist/New Album"
				}
				payload := []byte(`{"artist":{"mbId":"11111111-1111-1111-1111-111111111111","name":"Artist"},"album":{"mbId":"` + albumGroup + `","title":"Album"}}`)
				require.NoError(t, f.db.SaveLidarrWebhook(t.Context(), f.lidarr, store.ArrEvent{Type: "Download", Date: f.at.Add(time.Hour), Payload: payload}, []string{newFolder}))
				if !receiptLate {
					require.NoError(t, f.db.RecordAlbumRefreshSent(t.Context(), f.plex, newFolder, f.at.Add(61*time.Minute), f.at.Add(63*time.Minute)))
				}
				payload = []byte(`{"artist":{"mbId":"11111111-1111-1111-1111-111111111111","path":"/Music/Artist"},"album":{"mbId":"` + albumGroup + `"}}`)
				require.NoError(t, f.db.SaveLidarrWebhook(t.Context(), f.lidarr, store.ArrEvent{Type: eventType, Date: f.at.Add(2 * time.Hour), Payload: payload}, []string{"/Music/Artist"}))
				if receiptLate {
					require.NoError(t, f.db.RecordAlbumRefreshSent(t.Context(), f.plex, newFolder, f.at.Add(3*time.Hour), f.at.Add(3*time.Hour)))
				}
				checks, err := f.db.AlbumChecks(t.Context())
				require.NoError(t, err)
				require.Empty(t, checks, "Lidarr no longer has this album")
				require.NoError(t, f.db.ConfirmAlbum(t.Context(), check, f.at.Add(4*time.Hour), 2, 2, store.AlbumMatch{}))
				require.Equal(t, evidence, f.confirmations(t), "deletion keeps an album that did arrive")
			})
		}
	}
}
