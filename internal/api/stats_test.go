// SPDX-License-Identifier: GPL-2.0-or-later

package api_test

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"
	"go.yaml.in/yaml/v3"

	"github.com/curatebrr/curatebrr/internal/api"
	"github.com/curatebrr/curatebrr/internal/auth"
	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
	"github.com/curatebrr/curatebrr/internal/store/storetest"
)

func TestWatchStatsAuthValidationAndNulls(t *testing.T) {
	db, err := storetest.Open(t.Context(), filepath.Join(t.TempDir(), "stats.db"))
	require.NoError(t, err)
	defer func() { require.NoError(t, db.Close()) }()
	_, err = db.CreateOwner(t.Context(), "owner", "owner", "unused")
	require.NoError(t, err)
	hash := sha256.Sum256([]byte("stats-test-key"))
	require.NoError(t, db.RotateAPIKey(t.Context(), "owner", hex.EncodeToString(hash[:])))
	c, err := db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Playback: true}, Kind: "silo", Name: "Silo", URL: "http://example.test"}, "fake")
	require.NoError(t, err)
	require.NoError(t, db.BeginWatchSync(t.Context(), c, "server"))
	require.NoError(t, db.SaveWatchPage(t.Context(), c, "server", []store.ViewerPlay{{
		Viewer: store.Viewer{NativeID: "u/p", Name: "Viewer"},
		Play:   store.Play{ServerKind: "silo", ServerID: "server", NativeID: "1", Source: "silo", MediaType: new("movie"), Title: new("Movie"), StartedAt: "2026-12-05T01:00:00.000000000Z", EndedAt: "2026-12-05T02:00:00.000000000Z"},
	}}, nil, true))
	router, err := api.NewRouter(auth.New(db, false), nil, api.WithWatchStats(db, nil, zerolog.Nop()))
	require.NoError(t, err)
	call := func(query, key string) *httptest.ResponseRecorder {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/stats/watch"+query, nil)
		if key != "" {
			req.Header.Set("X-API-Key", key)
		}
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		return w
	}
	require.Equal(t, 401, call("", "").Code)
	for _, query := range []string{"?period=2d", "?type=book", "?group=year", "?show=bytes", "?split=library", "?viewer=0", "?viewer=x", "?person=0", "?viewer=1&person=1", "?tz=Mars/Base", "?tz=Local"} {
		require.Equal(t, 400, call(query, "stats-test-key").Code, query)
	}
	w := call("?period=all&tz=America/Chicago", "stats-test-key")
	require.Equal(t, 200, w.Code)
	body := w.Body.String()
	require.Contains(t, body, `"plays":1`)
	require.Contains(t, body, `"watchedSeconds":null`, "no play reported a watched time")
	require.Contains(t, body, `"platforms":[{"value":null,"plays":1}]`)
	require.Contains(t, body, `"artistId":null`)
	require.Contains(t, body, `{"value":"server","off":"one-server"}`)
}

func TestWatchStatsOpenAPIContract(t *testing.T) {
	data, err := os.ReadFile("../../docs/openapi.yaml")
	require.NoError(t, err)
	var document struct {
		Paths      map[string]any `yaml:"paths"`
		Components struct {
			Schemas map[string]struct {
				Required []string `yaml:"required"`
			} `yaml:"schemas"`
		} `yaml:"components"`
	}
	require.NoError(t, yaml.Unmarshal(data, &document))
	require.Contains(t, document.Paths, "/api/stats/watch")
	for name, value := range map[string]any{"WatchStats": store.WatchStats{}, "StatsCount": store.StatsCount{}, "StatsShare": store.StatsShare{}} {
		var fields []string
		kind := reflect.TypeOf(value)
		for i := range kind.NumField() {
			if tag, _, _ := strings.Cut(kind.Field(i).Tag.Get("json"), ","); tag != "" && tag != "-" {
				fields = append(fields, tag)
			}
		}
		require.ElementsMatch(t, fields, document.Components.Schemas[name].Required, name)
	}
}
