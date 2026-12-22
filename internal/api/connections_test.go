// SPDX-License-Identifier: GPL-2.0-or-later

package api_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/api"
	"github.com/curatebrr/curatebrr/internal/auth"
	"github.com/curatebrr/curatebrr/internal/connections"
	"github.com/curatebrr/curatebrr/internal/store"
	"github.com/curatebrr/curatebrr/internal/store/storetest"
)

type fakeConnections struct {
	path         string
	title        string
	url          string
	credential   string
	err          error
	librariesErr error
}

func (f *fakeConnections) Libraries(_ context.Context, c store.Connection, _ string) ([]store.Library, error) {
	if f.librariesErr != nil {
		return nil, f.librariesErr
	}
	root := "/arr/library"
	if c.Kind == "silo" {
		root = "/server/library"
	}
	return []store.Library{
		{ID: "movies", Name: "Movies", Paths: []string{root + "/Movies"}},
		{ID: "music", Name: "Music", Paths: []string{root + "/Music"}},
	}, nil
}

func (f *fakeConnections) Test(_ context.Context, c store.Connection, credential string, probe connections.Probe) (bool, error) {
	f.path, f.title, f.url, f.credential = probe.Path, probe.TitleID, c.URL, credential
	return probe.TitleID != "", f.err
}

// TestConnectionsAPIAndSecretProof is the one home for two connection guards:
// an origin change without a fresh credential is refused, and no secret reaches
// a response, the log or the database file in plain text. Every secret here
// starts with connection-proof-.
func TestConnectionsAPIAndSecretProof(t *testing.T) {
	// CI's plaintext grep reads the database and log this test leaves in the proof directory.
	dir := os.Getenv("CURATEBRR_CONNECTIONS_PROOF_DIR")
	if dir == "" {
		dir = t.TempDir()
	}
	require.NoError(t, os.MkdirAll(dir, 0o700)) // #nosec G703 -- Test proof directory is explicitly configured by the test operator.
	name := filepath.Join(dir, "connections.db")
	db, err := storetest.Open(t.Context(), name)
	require.NoError(t, err)
	defer func() { require.NoError(t, db.Close()) }()
	_, err = db.CreateOwner(t.Context(), "owner", "soren", "not-used-by-api-key")
	require.NoError(t, err)
	key := sha256.Sum256([]byte("connections-test-integration-key"))
	require.NoError(t, db.RotateAPIKey(t.Context(), "owner", hex.EncodeToString(key[:])))
	var logs logBuffer
	remote := &fakeConnections{}
	router, err := api.NewRouter(auth.New(db, false), connections.New(db, remote, zerolog.New(&logs)))
	require.NoError(t, err)
	request := func(method, target string, value any) *httptest.ResponseRecorder {
		data, e := json.Marshal(value)
		require.NoError(t, e)
		req := httptest.NewRequestWithContext(t.Context(), method, target, bytes.NewReader(data))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-API-Key", "connections-test-integration-key")
		response := httptest.NewRecorder()
		router.ServeHTTP(response, req)
		require.NotContains(t, response.Body.String(), "connection-proof-")
		return response
	}
	read := func(id string) string {
		t.Helper()
		response := request(http.MethodGet, "/api/connections/"+id, nil)
		require.Equal(t, http.StatusOK, response.Code, response.Body.String())
		return response.Body.String()
	}
	for _, kind := range []string{"plex", "silo", "radarr", "sonarr", "lidarr", "discord"} {
		t.Run(kind, func(t *testing.T) {
			input := map[string]any{"kind": kind, "name": kind, "url": "http://example.invalid", "credential": "connection-proof-api-secret", "profileId": "owner-profile", "selectedLibraries": []string{"movies"}}
			if kind == "silo" {
				input["pathMapping"] = store.PathMapping{From: "/arr/library/", To: "/server/library/"}
			}
			if kind == "discord" {
				input["url"] = "https://discord.com/api/webhooks/id/connection-proof-url-secret"
				input["credential"] = "https://discord.com/api/webhooks/id/connection-proof-discord-secret"
			}
			if kind == "radarr" {
				input["url"] = "http://user:connection-proof-url-secret@arr.invalid:7878/proxy?apiKey=connection-proof-url-secret"
			}
			if kind == "radarr" || kind == "sonarr" || kind == "lidarr" {
				input["webhookUsername"], input["webhookPassword"] = "connection-proof-webhook-user", "connection-proof-webhook-password"
			}
			credential, address := input["credential"].(string), input["url"].(string)
			response := request(http.MethodPost, "/api/connections", input)
			require.Equal(t, http.StatusCreated, response.Code, response.Body.String())
			var c store.Connection
			require.NoError(t, json.Unmarshal(response.Body.Bytes(), &c))
			require.NotEmpty(t, c.ID)
			if kind == "plex" || kind == "silo" {
				require.Len(t, c.Libraries, 2)
				discovery := map[string]any{"kind": kind, "name": c.Name, "url": c.URL, "profileId": c.ProfileID, "selectedLibraries": []string{}}
				listed := request(http.MethodPost, "/api/connections/"+c.ID+"/libraries", discovery)
				require.Equal(t, http.StatusOK, listed.Code, listed.Body.String())
				before := read(c.ID)
				input["selectedLibraries"] = []string{"unknown"}
				input["credential"] = "connection-proof-rotated-secret"
				failed := request(http.MethodPut, "/api/connections/"+c.ID, input)
				require.Equal(t, http.StatusBadRequest, failed.Code)
				input["selectedLibraries"] = []string{"movies"}
				remote.librariesErr = errors.New("connection-proof-api-secret")
				failed = request(http.MethodPut, "/api/connections/"+c.ID, input)
				require.Equal(t, http.StatusBadGateway, failed.Code)
				remote.librariesErr = nil
				require.Equal(t, before, read(c.ID), "a failed edit changes nothing")
				input["credential"] = credential
				for _, path := range []string{"/arr/library/Music/Album", "/arr/library/Movies2/Title", "/arr/library/Movies/../Music/Album"} {
					_, eligible := connections.EligiblePath(c, path)
					require.False(t, eligible, path)
				}
				mapped, eligible := connections.EligiblePath(c, "/arr/library/Movies/Known Title")
				require.True(t, eligible)
				if kind == "silo" {
					require.Equal(t, "/server/library/Movies/Known Title", mapped)
				}
			}
			response = request(http.MethodPost, "/api/connections/"+c.ID+"/test", map[string]string{"path": "/arr/library/Movies/Known Title", "titleId": "known-title"})
			require.Equal(t, http.StatusOK, response.Code, response.Body.String())
			require.Equal(t, credential, remote.credential, "failed edits keep the saved credential")
			if kind == "silo" {
				require.Equal(t, "/server/library/Movies/Known Title", remote.path)
				require.Equal(t, "known-title", remote.title)
				require.Contains(t, response.Body.String(), `"resolved":true`)
			}
			delete(input, "credential")
			input["name"] = "Updated"
			if kind == "discord" {
				input["url"] = ""
			}
			response = request(http.MethodPut, "/api/connections/"+c.ID, input)
			require.Equal(t, http.StatusOK, response.Code, response.Body.String())
			require.Contains(t, read(c.ID), `"name":"Updated"`)
			if kind == "discord" {
				require.Equal(t, http.StatusOK, request(http.MethodPost, "/api/connections/"+c.ID+"/test", map[string]string{}).Code)
				require.Equal(t, address, remote.url, "an empty Discord address keeps the saved one")
				address = "https://discord.com/api/webhooks/replacement/connection-proof-url-secret"
				input["url"] = address
				response = request(http.MethodPut, "/api/connections/"+c.ID, input)
				require.Equal(t, http.StatusOK, response.Code, response.Body.String())
			} else {
				before := read(c.ID)
				input["url"] = "http://changed-host.invalid"
				refused := request(http.MethodPut, "/api/connections/"+c.ID, input)
				require.Equal(t, http.StatusBadRequest, refused.Code, "a new origin needs the credential again")
				require.Equal(t, before, read(c.ID))
				input["url"] = address
			}
			remote.err = errors.New("upstream echoed connection-proof-api-secret")
			response = request(http.MethodPost, "/api/connections/"+c.ID+"/test", map[string]string{})
			require.Equal(t, http.StatusBadGateway, response.Code)
			remote.err = nil
			require.Equal(t, credential, remote.credential, "an edit without a credential keeps the saved one")
			require.Equal(t, address, remote.url)
			if kind == "plex" || kind == "silo" {
				input["selectedLibraries"] = []string{}
				response = request(http.MethodPut, "/api/connections/"+c.ID, input)
				require.Equal(t, http.StatusOK, response.Code)
				var saved store.Connection
				require.NoError(t, json.Unmarshal([]byte(read(c.ID)), &saved))
				require.Empty(t, saved.SelectedLibraries)
				_, eligible := connections.EligiblePath(saved, "/arr/library/Movies/Known Title")
				require.False(t, eligible)
			}
			response = request(http.MethodDelete, "/api/connections/"+c.ID, nil)
			require.Equal(t, http.StatusNoContent, response.Code)
			response = request(http.MethodGet, "/api/connections/"+c.ID, nil)
			require.Equal(t, http.StatusNotFound, response.Code)
		})
	}
	response := request(http.MethodGet, "/api/connections", nil)
	require.Equal(t, http.StatusOK, response.Code)
	require.JSONEq(t, "[]", response.Body.String())
	require.NotEmpty(t, logs.String(), "the scan needs real connection activity")
	require.NoError(t, os.WriteFile(filepath.Join(dir, "captured.log"), logs.Bytes(), 0o600)) // #nosec G703 -- Test proof directory is explicitly configured by the test operator.
	data, err := os.ReadFile(name)                                                            // #nosec G304 G703 -- Test proof directory is explicitly configured by the test operator.
	require.NoError(t, err)
	require.NotContains(t, logs.String(), "connection-proof-")
	require.NotContains(t, string(data), "connection-proof-")
}
