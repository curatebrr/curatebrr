// SPDX-License-Identifier: GPL-2.0-or-later

package store_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
)

func TestReplacementDiscordGetsActiveDown(t *testing.T) {
	f := newCompareFixture(t)
	target, err := f.db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Requests: true, Playback: true, Refreshes: true}, Kind: "discord"}, "http://old.invalid/webhook")
	require.NoError(t, err)
	require.NoError(t, f.db.SaveServerHealth(t.Context(), f.server, store.ServerHealth{Unhealthy: true, OutageID: "active"}))
	rows, err := f.db.OutageDeliveries(t.Context(), f.server, "active")
	require.NoError(t, err)
	require.Len(t, rows, 1)
	rows[0].DownDelivered = true
	require.NoError(t, f.db.SaveOutageDelivery(t.Context(), f.server, rows[0]))
	_, err = f.db.UpdateConnection(t.Context(), target, new("http://replacement.invalid/webhook"))
	require.NoError(t, err)
	pending, err := f.db.OutageDeliveries(t.Context(), f.server, "active")
	require.NoError(t, err)
	require.Len(t, pending, 1, "replacement destination must receive the active outage's Down")
}
