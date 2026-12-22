// SPDX-License-Identifier: GPL-2.0-or-later

package api

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/auth"
	"github.com/curatebrr/curatebrr/internal/connections"
	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
	"github.com/curatebrr/curatebrr/internal/store/storetest"
)

func TestTautulliAuthenticatedProgress(t *testing.T) {
	db, err := storetest.Open(t.Context(), filepath.Join(t.TempDir(), "app.db"))
	require.NoError(t, err)
	defer db.Close()
	hash := sha256.Sum256([]byte("owner-key"))
	_, err = db.CreateOwner(t.Context(), "owner", "owner", "unused")
	require.NoError(t, err)
	require.NoError(t, db.RotateAPIKey(t.Context(), "owner", hex.EncodeToString(hash[:])))
	_, err = db.CreateConnection(t.Context(), store.Connection{Kind: "plex", URL: "http://plex.invalid", Uses: &groups.Uses{Playback: true}}, "key")
	require.NoError(t, err)
	c, err := db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Playback: true}, Kind: "tautulli", URL: "http://localhost?apikey=private-api-key"}, "private-api-key")
	require.NoError(t, err)
	wakes := 0
	router, err := NewRouter(auth.New(db, false), connections.New(db, nil, zerolog.Nop()), WithTautulli(db, func(id string) { require.Equal(t, c.ID, id); wakes++ }))
	require.NoError(t, err)
	for method, status := range map[string]int{http.MethodGet: 200, http.MethodPost: 202} {
		r := httptest.NewRequestWithContext(t.Context(), method, "/api/watch/tautulli/"+c.ID, nil)
		r.Header.Set("X-API-Key", "owner-key")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		require.Equal(t, status, w.Code, method)
		require.NotContains(t, w.Body.String(), "private-api-key")
		require.NotContains(t, w.Header().Get("Location"), "private-api-key")
	}
	require.Equal(t, 1, wakes)
}
