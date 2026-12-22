// SPDX-License-Identifier: GPL-2.0-or-later

package api_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"go.yaml.in/yaml/v3"

	"github.com/curatebrr/curatebrr/internal/api"
	"github.com/curatebrr/curatebrr/internal/auth"
	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
	"github.com/curatebrr/curatebrr/internal/store/storetest"
	"github.com/curatebrr/curatebrr/internal/watch"
)

func TestPlaysAuthenticatedStablePagingAndNulls(t *testing.T) {
	db, err := storetest.Open(t.Context(), filepath.Join(t.TempDir(), "plays.db"))
	require.NoError(t, err)
	defer func() { require.NoError(t, db.Close()) }()
	_, err = db.CreateOwner(t.Context(), "owner", "owner", "unused")
	require.NoError(t, err)
	hash := sha256.Sum256([]byte("plays-test-key"))
	require.NoError(t, db.RotateAPIKey(t.Context(), "owner", hex.EncodeToString(hash[:])))
	c, err := db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Playback: true}, Kind: "silo", Name: "Silo", URL: "http://example.test"}, "fake")
	require.NoError(t, err)
	require.NoError(t, db.BeginWatchSync(t.Context(), c, "server"))
	plays := make([]store.ViewerPlay, 503)
	for i := range plays {
		plays[i] = store.ViewerPlay{Viewer: store.Viewer{NativeID: "u/p", Name: "Viewer"}, Play: store.Play{ServerKind: "silo", ServerID: "server", NativeID: strconv.Itoa(i), Source: "silo", MediaType: new("movie"), Title: new("Movie"), StartedAt: "2026-12-05T01:00:00.000000000Z", EndedAt: "2026-12-05T02:00:00.000000000Z"}}
	}
	plays[502].Play.Title, plays[502].Play.MediaType = nil, nil
	plays[501].Play.Measured = new(true)
	plays[500].Play.Measured = new(false)
	require.NoError(t, db.SaveWatchPage(t.Context(), c, "server", plays, nil, true))
	router, err := api.NewRouter(auth.New(db, false), nil, api.WithPlays(db, nil))
	require.NoError(t, err)
	call := func(query, key string) *httptest.ResponseRecorder {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/plays"+query, nil)
		if key != "" {
			req.Header.Set("X-API-Key", key)
		}
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		return w
	}
	require.Equal(t, 401, call("", "").Code)
	require.Equal(t, 401, call("", "wrong").Code)
	for _, query := range []string{"?limit=0", "?limit=-1", "?limit=bad", "?before=bogus", "?before=e30", "?q=" + strings.Repeat("a", 201)} {
		require.Equal(t, 400, call(query, "plays-test-key").Code)
	}
	require.Equal(t, 200, call("?q="+url.QueryEscape(strings.Repeat("映", 200)), "plays-test-key").Code, "the search limit counts characters, not bytes")
	type page struct {
		Items      []store.Play `json:"items"`
		NextCursor *string      `json:"nextCursor"`
	}
	read := func(query string) page {
		w := call(query, "plays-test-key")
		require.Equal(t, 200, w.Code)
		var p page
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &p))
		return p
	}
	first := read("")
	require.Len(t, first.Items, 50)
	require.NotNil(t, first.NextCursor)
	w := call("?limit=1", "plays-test-key")
	require.Contains(t, w.Body.String(), `"watchedSeconds":null`)
	require.Contains(t, w.Body.String(), `"measured":null`)
	require.Contains(t, w.Body.String(), `"title":null`)
	require.Contains(t, w.Body.String(), `"mediaType":null`)
	require.Contains(t, w.Body.String(), `"completed":null`)
	require.Contains(t, w.Body.String(), `"seriesTitle":null`)
	require.Contains(t, w.Body.String(), `"libraryId":null`)
	require.Contains(t, w.Body.String(), `"libraryName":null`)
	require.Equal(t, "Viewer", first.Items[0].ViewerName)
	capped := read("?limit=999")
	require.Len(t, capped.Items, 500)
	require.Equal(t, new(true), capped.Items[1].Measured)
	require.Equal(t, new(false), capped.Items[2].Measured)
	second := read("?limit=500&before=" + *capped.NextCursor)
	require.Len(t, second.Items, 3)
	require.Nil(t, second.NextCursor)
	for i := 1; i < len(capped.Items); i++ {
		require.Greater(t, capped.Items[i-1].ID, capped.Items[i].ID)
	}
	require.Greater(t, capped.Items[499].ID, second.Items[0].ID)
	newer := plays[0]
	newer.Play.NativeID = "newer"
	newer.Play.EndedAt = "2026-12-05T03:00:00.000000000Z"
	require.NoError(t, db.SaveWatchPage(t.Context(), c, "server", []store.ViewerPlay{newer}, nil, true))
	require.Equal(t, second, read("?limit=500&before="+*capped.NextCursor))
}

func TestPlaysOpenAPIContract(t *testing.T) {
	data, err := os.ReadFile("../../docs/openapi.yaml")
	require.NoError(t, err)
	var document struct {
		Paths      map[string]any `yaml:"paths"`
		Components struct {
			Schemas map[string]struct {
				Properties map[string]map[string]any `yaml:"properties"`
				Required   []string                  `yaml:"required"`
			} `yaml:"schemas"`
		} `yaml:"components"`
	}
	require.NoError(t, yaml.Unmarshal(data, &document))
	require.Contains(t, document.Paths, "/api/plays")
	require.Equal(t, map[string]any{"type": "array", "items": map[string]any{"type": "string"}}, document.Components.Schemas["Library"].Properties["paths"])
	play := document.Components.Schemas["Play"]
	require.Contains(t, play.Required, "measured")
	require.Equal(t, map[string]any{"type": "boolean", "nullable": true}, play.Properties["measured"])
	require.Equal(t, true, play.Properties["title"]["nullable"])
	require.Equal(t, true, play.Properties["mediaType"]["nullable"])
	for _, path := range []string{"/api/streams", "/api/viewers"} {
		require.Contains(t, document.Paths, path)
	}
	for name, value := range map[string]any{
		"Stream": watch.Stream{}, "StreamServer": watch.StreamServer{}, "StreamList": watch.StreamList{},
		"Play": store.Play{}, "PlayDay": store.PlayDay{}, "WatchViewer": store.WatchViewer{},
	} {
		var fields []string
		kind := reflect.TypeOf(value)
		for i := range kind.NumField() {
			if tag, _, _ := strings.Cut(kind.Field(i).Tag.Get("json"), ","); tag != "" && tag != "-" {
				fields = append(fields, tag)
			}
		}
		if name == "Stream" {
			fields = append(fields, "artistId", "posterUrl") // added by the API from Lidarr and the stored arr titles
		}
		require.ElementsMatch(t, fields, document.Components.Schemas[name].Required, name)
	}
}
