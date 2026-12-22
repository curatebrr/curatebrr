// SPDX-License-Identifier: GPL-2.0-or-later

package api_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/api"
	"github.com/curatebrr/curatebrr/internal/auth"
	"github.com/curatebrr/curatebrr/internal/connections"
	"github.com/curatebrr/curatebrr/internal/store"
	"github.com/curatebrr/curatebrr/internal/store/storetest"
)

func TestAuthenticatedSiloConnectSelectionAndMappedTitle(t *testing.T) {
	catalogReads := 0
	silo := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodGet, r.Method, "connecting and testing Silo only reads")
		assert.Equal(t, "Bearer connection-proof-api-secret", r.Header.Get("Authorization"))
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v2/libraries":
			assert.NotContains(t, r.Header, "X-Profile-Id")
			_, _ = w.Write([]byte(`{"items":[{"id":"movies","name":"Movies","paths":["/library/Movies"]},{"id":"music","name":"Music","paths":["/library/Music"]}]}`))
		case "/api/v2/catalog/items/known-title":
			assert.Equal(t, "admin-profile", r.Header.Get("X-Profile-Id"))
			catalogReads++
			_, _ = w.Write([]byte(`{"content_id":"known-title","folder_paths":["/library/Movies/Known Title"],"versions":[{"file_path":"/library/Movies/Known Title/movie.mkv"}]}`))
		default:
			t.Errorf("unexpected outbound path %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer silo.Close()
	path := filepath.Join(t.TempDir(), "integrated.db")
	db, err := storetest.Open(t.Context(), path)
	require.NoError(t, err)
	defer func() { require.NoError(t, db.Close()) }()
	_, err = db.CreateOwner(t.Context(), "owner", "soren", "unused")
	require.NoError(t, err)
	key := sha256.Sum256([]byte("integration-test-key"))
	require.NoError(t, db.RotateAPIKey(t.Context(), "owner", hex.EncodeToString(key[:])))
	router, err := api.NewRouter(auth.New(db, false), connections.New(db, nil, zerolog.Nop()))
	require.NoError(t, err)
	request := func(method, target string, value any) *httptest.ResponseRecorder {
		data, e := json.Marshal(value)
		require.NoError(t, e)
		r := httptest.NewRequestWithContext(t.Context(), method, target, bytes.NewReader(data))
		r.Header.Set("X-API-Key", "integration-test-key")
		r.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		router.ServeHTTP(response, r)
		require.NotContains(t, response.Body.String(), "connection-proof-api-secret")
		return response
	}
	input := map[string]any{"kind": "silo", "url": silo.URL, "profileId": "admin-profile", "credential": "connection-proof-api-secret", "selectedLibraries": []string{"movies"}}
	response := request(http.MethodPost, "/api/connections/libraries", input)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	var libraries []store.Library
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &libraries))
	require.Len(t, libraries, 2)
	response = request(http.MethodPost, "/api/connections", input)
	require.Equal(t, http.StatusCreated, response.Code, response.Body.String())
	var c store.Connection
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &c))
	require.Zero(t, c.Mapping)
	mapped, eligible := connections.EligiblePath(c, "/library/Movies/Known Title")
	require.True(t, eligible)
	require.Equal(t, "/library/Movies/Known Title", mapped)

	delete(input, "credential")
	mapping := store.PathMapping{From: "/imports/", To: "/library/"}
	input["pathMapping"] = mapping
	response = request(http.MethodPut, "/api/connections/"+c.ID, input)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	delete(input, "pathMapping")
	input["name"] = "Renamed"
	response = request(http.MethodPut, "/api/connections/"+c.ID, input)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &c))
	require.Equal(t, mapping, c.Mapping)
	response = request(http.MethodPost, "/api/connections/"+c.ID+"/test", connections.Probe{TitleID: "known-title", Path: "/imports/Movies/Known Title"})
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.JSONEq(t, `{"ok":true,"resolved":true}`, response.Body.String())
	_, eligible = connections.EligiblePath(c, "/imports/Music/Album")
	require.False(t, eligible)
	input["selectedLibraries"] = []string{}
	input["pathMapping"] = store.PathMapping{}
	response = request(http.MethodPut, "/api/connections/"+c.ID, input)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.NoError(t, db.Close())
	db, err = storetest.Open(t.Context(), path)
	require.NoError(t, err)
	reloaded, err := db.Connection(t.Context(), c.ID)
	require.NoError(t, err)
	require.Empty(t, reloaded.SelectedLibraries)
	require.Zero(t, reloaded.Mapping)
	_, eligible = connections.EligiblePath(reloaded, "/library/Movies/Known Title")
	require.False(t, eligible)
	require.Equal(t, 1, catalogReads, "the test resolves the title through Silo's catalog")
}
