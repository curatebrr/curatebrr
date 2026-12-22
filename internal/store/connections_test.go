// SPDX-License-Identifier: GPL-2.0-or-later

package store_test

import (
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/store"
	"github.com/curatebrr/curatebrr/internal/store/storetest"
)

func connectionProofDir(t *testing.T) string {
	t.Helper()
	dir := os.Getenv("CURATEBRR_CONNECTIONS_PROOF_DIR")
	if dir == "" {
		return t.TempDir()
	}
	require.NoError(t, os.MkdirAll(dir, 0o700)) // #nosec G703 -- The test operator selects this directory for CI to inspect.
	return dir
}

func TestConnectionsPersistEncryptedCredentials(t *testing.T) {
	dir := connectionProofDir(t)
	path := filepath.Join(dir, "persistence.db")
	db, err := storetest.Open(t.Context(), path)
	require.NoError(t, err)
	c := store.Connection{Kind: "silo", Name: "Primary", URL: "http://silo:8080", ProfileID: "owner-profile",
		Mapping:           store.PathMapping{From: "/arr/library/", To: "/server/library/"},
		Libraries:         []store.Library{{ID: "movies", Name: "Movies", Paths: []string{"/server/library/Movies"}}},
		SelectedLibraries: []string{"movies"}}
	created, err := db.CreateConnection(t.Context(), c, "connection-proof-original-secret")
	require.NoError(t, err)
	require.NotEmpty(t, created.ID)
	credential, err := db.ConnectionCredential(t.Context(), created.ID)
	require.NoError(t, err)
	require.Equal(t, "connection-proof-original-secret", credential)
	encoded, err := json.Marshal(created)
	require.NoError(t, err)
	require.NotContains(t, string(encoded), credential)
	created.Name = "Renamed"
	updated, err := db.UpdateConnection(t.Context(), created, nil)
	require.NoError(t, err)
	require.Equal(t, "Renamed", updated.Name)
	replacement := "connection-proof-rotated-secret"
	updated, err = db.UpdateConnection(t.Context(), updated, &replacement)
	require.NoError(t, err)
	require.NoError(t, db.Close())
	data, err := os.ReadFile(filepath.Clean(path))
	require.NoError(t, err)
	require.NotContains(t, string(data), "connection-proof-original-secret")
	require.NotContains(t, string(data), replacement)
	db, err = storetest.Open(t.Context(), path)
	require.NoError(t, err)
	defer func() { require.NoError(t, db.Close()) }()
	read, err := db.Connection(t.Context(), created.ID)
	require.NoError(t, err)
	require.Equal(t, updated, read)
	credential, err = db.ConnectionCredential(t.Context(), created.ID)
	require.NoError(t, err)
	require.Equal(t, replacement, credential)
	all, err := db.Connections(t.Context())
	require.NoError(t, err)
	require.Len(t, all, 1)
	require.NoError(t, db.DeleteConnection(t.Context(), created.ID))
	_, err = db.Connection(t.Context(), created.ID)
	require.ErrorIs(t, err, store.ErrConnectionNotFound)
}

func TestConnectionURLsDoNotLeakSecrets(t *testing.T) {
	dir := connectionProofDir(t)
	path := filepath.Join(dir, "urls.db")
	db, err := storetest.Open(t.Context(), path)
	require.NoError(t, err)
	const marker = "connection-proof-url-secret"
	radarr := url.URL{Scheme: "http", Host: "arr.invalid:7878", Path: "/proxy",
		User: url.UserPassword("user", marker), RawQuery: "apiKey=" + marker, Fragment: marker}
	for _, c := range []store.Connection{
		{Kind: "radarr", URL: radarr.String()},
		{Kind: "discord", URL: "https://discord.com/api/webhooks/id/" + marker},
	} {
		created, err := db.CreateConnection(t.Context(), c, "credential")
		require.NoError(t, err)
		encoded, err := json.Marshal(created)
		require.NoError(t, err)
		assert.NotContains(t, string(encoded), marker)
		read, err := db.Connection(t.Context(), created.ID)
		require.NoError(t, err)
		encoded, err = json.Marshal(read)
		require.NoError(t, err)
		assert.NotContains(t, string(encoded), marker)
	}
	require.NoError(t, db.Close())
	data, err := os.ReadFile(filepath.Clean(path))
	require.NoError(t, err)
	assert.NotContains(t, string(data), marker)
}
