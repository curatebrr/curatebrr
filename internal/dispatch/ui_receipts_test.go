// SPDX-License-Identifier: GPL-2.0-or-later

package dispatch_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
)

func TestPassRecordsCompletionEvenWithoutDueConfirmations(t *testing.T) {
	f := newPassFixture(t)
	servers, err := f.db.Connections(t.Context())
	require.NoError(t, err)
	for _, server := range servers {
		last, err := f.db.LastPass(t.Context(), server.ID)
		require.NoError(t, err)
		require.Zero(t, last, "no historical pass is invented")
	}
	require.NoError(t, f.service.Pass(t.Context(), f.now))
	for _, server := range servers {
		last, err := f.db.LastPass(t.Context(), server.ID)
		require.NoError(t, err)
		if server.Kind == "silo" {
			require.Equal(t, f.now, last)
		} else {
			require.Zero(t, last, "an arr has no confirmation pass")
		}
	}
}

func TestLidarrRecordsSentReceiptWithoutConfirmation(t *testing.T) {
	f := newPassFixture(t)
	source, err := f.db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Refreshes: true}, Kind: "lidarr", Webhook: &store.WebhookCredentials{Username: "test", PasswordHash: "fixture"}, URL: "http://lidarr.invalid"}, "token")
	require.NoError(t, err)
	folder := "/Movies/Music"
	require.NoError(t, f.db.SaveLidarrWebhook(t.Context(), source, store.ArrEvent{Type: "Download", Date: f.now, Payload: json.RawMessage(`{}`)}, []string{folder}))
	receipts, err := f.db.LidarrSent(t.Context())
	require.NoError(t, err)
	require.Empty(t, receipts, "receipt requires an accepted refresh")
	f.now = f.now.Add(2 * time.Minute)
	require.NoError(t, f.service.Dispatch(t.Context(), f.now))
	receipts, err = f.db.LidarrSent(t.Context())
	require.NoError(t, err)
	require.Len(t, receipts, 1)
	require.Equal(t, folder, receipts[0].Folder)
	require.Equal(t, f.now, receipts[0].SentAt)
	require.NotEmpty(t, receipts[0].ServerID)
	require.NoError(t, f.service.Pass(t.Context(), f.now.Add(3*time.Hour)))
	confirmations, err := f.db.RefreshConfirmations(t.Context())
	require.NoError(t, err)
	require.Empty(t, confirmations, "Lidarr has album evidence, not file confirmation")
}
