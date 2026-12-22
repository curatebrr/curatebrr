// SPDX-License-Identifier: GPL-2.0-or-later

package api

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
	"github.com/curatebrr/curatebrr/internal/store/storetest"
)

func TestManualImportRequiresEligibleSource(t *testing.T) {
	ctx := t.Context()
	db, err := storetest.Open(ctx, filepath.Join(t.TempDir(), "import.db"))
	require.NoError(t, err)
	defer func() { require.NoError(t, db.Close()) }()
	create := func(kind, url string) store.Connection {
		c, err := db.CreateConnection(ctx, store.Connection{Uses: &groups.Uses{Playback: true}, Kind: kind, URL: url}, "key")
		require.NoError(t, err)
		return c
	}
	create("plex", "http://plex.test")
	create("tautulli", "http://other.test")
	source := create("tautulli", "http://source.test")
	var o routerOptions
	wakes := 0
	WithTautulli(db, func(string) { wakes++ })(&o)
	for _, tc := range []struct {
		record, enabled, paused bool
		status                  int
	}{
		{false, true, false, http.StatusNotFound},
		{true, false, false, http.StatusNotFound},
		{true, true, true, http.StatusNotFound},
		{true, true, false, http.StatusAccepted},
	} {
		snap, err := db.GroupSettings(ctx, groups.Providers{})
		require.NoError(t, err)
		snap.Settings.Groups[groups.Playback].Options[groups.Recording] = tc.record
		snap.Settings.Groups[groups.Playback].Options[groups.Tautulli] = tc.enabled
		snap.Settings.Connections[source.ID] = groups.Uses{Playback: true, Paused: tc.paused}
		require.NoError(t, db.SaveGroupSettings(ctx, snap, snap.Settings))
		response := httptest.NewRecorder()
		o.tautulli.ServeHTTP(response, httptest.NewRequestWithContext(ctx, http.MethodPost, "/"+source.ID, nil))
		require.Equal(t, tc.status, response.Code)
		if tc.status == http.StatusNotFound {
			require.ErrorIs(t, db.StartTautulli(ctx, source), store.ErrPaused)
			state, err := db.TautulliImport(ctx, source.ID)
			require.NoError(t, err)
			require.Equal(t, "idle", state.Status)
		}
	}
	require.Equal(t, 1, wakes)
}
