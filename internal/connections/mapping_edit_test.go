// SPDX-License-Identifier: GPL-2.0-or-later

package connections_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/connections"
	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
	"github.com/curatebrr/curatebrr/internal/store/storetest"
)

type mappingEditRemote struct {
	pinRemote
	duringDiscovery func()
}

func (r mappingEditRemote) Libraries(context.Context, store.Connection, string) ([]store.Library, error) {
	r.duringDiscovery()
	return nil, nil
}

func TestOmittedMappingKeepsClearDuringLibraryDiscovery(t *testing.T) {
	db, err := storetest.Open(t.Context(), filepath.Join(t.TempDir(), "connections.db"))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	server, err := db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Playback: true},
		Kind: "plex", URL: "http://plex.invalid", Mapping: store.PathMapping{From: "/imports", To: "/library"},
	}, "token")
	require.NoError(t, err)
	remote := mappingEditRemote{duringDiscovery: func() {
		server.Mapping = store.PathMapping{}
		cleared, err := db.UpdateConnection(t.Context(), server, nil)
		require.NoError(t, err)
		require.Zero(t, cleared.Mapping)
	}}
	router := connections.New(db, &remote, zerolog.Nop()).Routes()
	body := strings.NewReader(`{"kind":"plex","name":"Renamed","url":"http://plex.invalid"}`)
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPut, "/"+server.ID, body)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	saved, err := db.Connection(t.Context(), server.ID)
	require.NoError(t, err)
	require.Equal(t, "Renamed", saved.Name)
	require.Zero(t, saved.Mapping)
}
