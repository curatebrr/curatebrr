// SPDX-License-Identifier: GPL-2.0-or-later

package api_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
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

func TestPeopleJoinCountOnceAndSeparate(t *testing.T) {
	db, err := storetest.Open(t.Context(), filepath.Join(t.TempDir(), "people.db"))
	require.NoError(t, err)
	defer func() { require.NoError(t, db.Close()) }()
	_, err = db.CreateOwner(t.Context(), "owner", "owner", "unused")
	require.NoError(t, err)
	hash := sha256.Sum256([]byte("people-key"))
	require.NoError(t, db.RotateAPIKey(t.Context(), "owner", hex.EncodeToString(hash[:])))
	for _, kind := range []string{"plex", "silo"} {
		c, err := db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Playback: true}, Kind: kind, Name: kind, URL: "http://" + kind + ".test"}, "fake")
		require.NoError(t, err)
		require.NoError(t, db.BeginWatchSync(t.Context(), c, kind+"-server"))
		mediaType := map[string]string{"plex": "track", "silo": "movie"}[kind]
		require.NoError(t, db.SaveWatchPage(t.Context(), c, kind+"-server", []store.ViewerPlay{{
			Viewer: store.Viewer{NativeID: "soren", Name: map[string]string{"plex": "Soren", "silo": "soren "}[kind]},
			Play: store.Play{ServerKind: kind, ServerID: kind + "-server", NativeID: "1", Source: map[string]string{"plex": "recorder", "silo": "silo"}[kind],
				MediaType: new(mediaType), Title: new("Title"), StartedAt: "2026-12-05T01:00:00.000000000Z", EndedAt: "2026-12-05T02:00:00.000000000Z", WatchedSeconds: new(3600.0)},
		}}, nil, true))
	}
	router, err := api.NewRouter(auth.New(db, false), nil, api.WithPeople(db, zerolog.Nop()), api.WithWatchStats(db, nil, zerolog.Nop()), api.WithPlays(db, nil), api.WithViewers(db))
	require.NoError(t, err)
	call := func(method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequestWithContext(t.Context(), method, path, strings.NewReader(body))
		req.Header.Set("X-API-Key", "people-key")
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		return w
	}
	statsViewers := func(query string) (int, []string) {
		w := call(http.MethodGet, "/api/stats/watch?period=all"+query, "")
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		var stats struct {
			Viewers    int `json:"viewers"`
			TopViewers []struct {
				Key  string `json:"key"`
				Name string `json:"name"`
			} `json:"topViewers"`
		}
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &stats))
		names := make([]string, 0, len(stats.TopViewers))
		for _, v := range stats.TopViewers {
			names = append(names, v.Name)
		}
		return stats.Viewers, names
	}

	unauthenticated := httptest.NewRecorder()
	router.ServeHTTP(unauthenticated, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/people", nil))
	require.Equal(t, http.StatusUnauthorized, unauthenticated.Code)

	w := call(http.MethodGet, "/api/people/suggestions", "")
	require.Equal(t, http.StatusOK, w.Code)
	var suggestions struct {
		Items []store.PersonSuggestion `json:"items"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &suggestions))
	require.Len(t, suggestions.Items, 1, "Soren on Plex and soren on Silo match")
	require.Len(t, suggestions.Items[0].Viewers, 2)
	w = call(http.MethodGet, "/api/people", "")
	require.JSONEq(t, `{"items":[]}`, w.Body.String(), "a suggestion joins nothing")
	count, _ := statsViewers("")
	require.Equal(t, 2, count)

	ids := []int64{suggestions.Items[0].Viewers[0].ID, suggestions.Items[0].Viewers[1].ID}
	viewers := `{"viewers":[` + strconv.FormatInt(ids[0], 10) + `,` + strconv.FormatInt(ids[1], 10) + `]}`
	require.Equal(t, http.StatusUnsupportedMediaType, call(http.MethodPost, "/api/people", "").Code)
	require.Equal(t, http.StatusBadRequest, call(http.MethodPost, "/api/people", `{"viewers":[1],"extra":1}`).Code)
	require.Equal(t, http.StatusBadRequest, call(http.MethodPost, "/api/people", `{"viewers":[1]}`).Code)
	require.Equal(t, http.StatusNotFound, call(http.MethodPost, "/api/people", `{"viewers":[1,99]}`).Code)
	w = call(http.MethodPost, "/api/people", viewers)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	var person store.Person
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &person))
	require.Equal(t, "Soren", person.Name)
	require.Equal(t, http.StatusConflict, call(http.MethodPost, "/api/people", viewers).Code)

	count, names := statsViewers("")
	require.Equal(t, 1, count, "a joined person counts once")
	require.Equal(t, []string{"Soren"}, names)
	w = call(http.MethodGet, "/api/plays?short=show&person="+strconv.FormatInt(person.ID, 10), "")
	require.Equal(t, http.StatusOK, w.Code)
	require.Contains(t, w.Body.String(), `"total":2`, "History reads both viewers' plays")
	require.Equal(t, http.StatusBadRequest, call(http.MethodGet, "/api/plays?viewer=1&person=1", "").Code)
	w = call(http.MethodGet, "/api/viewers", "")
	require.Equal(t, 2, strings.Count(w.Body.String(), `"personId":`+strconv.FormatInt(person.ID, 10)))

	path := "/api/people/" + strconv.FormatInt(person.ID, 10)
	require.Equal(t, http.StatusBadRequest, call(http.MethodDelete, "/api/people/x", "").Code)
	require.Equal(t, http.StatusNotFound, call(http.MethodDelete, "/api/people/99", "").Code)
	require.Equal(t, http.StatusNoContent, call(http.MethodDelete, path, "").Code)
	count, _ = statsViewers("")
	require.Equal(t, 2, count, "separating restores both viewers")
	require.Equal(t, http.StatusNotFound, call(http.MethodDelete, path, "").Code)

	w = call(http.MethodPost, "/api/people", `{"name":"Me","viewers":[`+strconv.FormatInt(ids[0], 10)+`,`+strconv.FormatInt(ids[1], 10)+`]}`)
	require.Equal(t, http.StatusCreated, w.Code)
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &person))
	path = "/api/people/" + strconv.FormatInt(person.ID, 10)
	require.Equal(t, http.StatusNotFound, call(http.MethodPost, path+"/viewers", `{"viewer":99}`).Code)
	require.Equal(t, http.StatusOK, call(http.MethodPost, path+"/viewers", `{"viewer":`+strconv.FormatInt(ids[0], 10)+`}`).Code)
	require.Equal(t, http.StatusNoContent, call(http.MethodDelete, path+"/viewers/"+strconv.FormatInt(ids[0], 10), "").Code)
	require.JSONEq(t, `{"items":[]}`, call(http.MethodGet, "/api/people", "").Body.String(), "removing the second last viewer separates")
}

func TestPeopleOpenAPIContract(t *testing.T) {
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
	for _, path := range []string{"/api/people", "/api/people/suggestions", "/api/people/linked", "/api/people/{id}", "/api/people/{id}/viewers", "/api/people/{id}/viewers/{viewer}"} {
		require.Contains(t, document.Paths, path)
	}
	for name, value := range map[string]any{"Person": store.Person{}, "PersonSuggestion": store.PersonSuggestion{}, "LinkedPerson": store.LinkedPerson{}, "LinkedAccount": store.LinkedAccount{}, "LinkedViewer": store.LinkedViewer{}} {
		var fields []string
		kind := reflect.TypeOf(value)
		for i := range kind.NumField() {
			if tag, _, _ := strings.Cut(kind.Field(i).Tag.Get("json"), ","); tag != "" && tag != "-" {
				fields = append(fields, tag)
			}
		}
		require.ElementsMatch(t, fields, document.Components.Schemas[name].Required, name)
	}

	var keys struct {
		Components struct {
			Schemas struct {
				WatchStats struct {
					Properties struct {
						Chart struct {
							Properties struct {
								Series struct {
									Items struct {
										Properties struct {
											Key struct {
												Description string `yaml:"description"`
											} `yaml:"key"`
										} `yaml:"properties"`
									} `yaml:"items"`
								} `yaml:"series"`
							} `yaml:"properties"`
						} `yaml:"chart"`
					} `yaml:"properties"`
				} `yaml:"WatchStats"`
			} `yaml:"schemas"`
		} `yaml:"components"`
	}
	require.NoError(t, yaml.Unmarshal(data, &keys))
	series := keys.Components.Schemas.WatchStats.Properties.Chart.Properties.Series.Items.Properties.Key.Description
	require.Contains(t, series, "viewer:<id>", "a viewer series is keyed like topViewers")
	require.Contains(t, series, "person:<id>")
}

func TestLinkedPeopleListAndRefuseOwnerChanges(t *testing.T) {
	db, err := storetest.Open(t.Context(), filepath.Join(t.TempDir(), "linked.db"))
	require.NoError(t, err)
	defer func() { require.NoError(t, db.Close()) }()
	owner, err := db.CreateOwner(t.Context(), "owner", "soren", "unused")
	require.NoError(t, err)
	hash := sha256.Sum256([]byte("people-key"))
	require.NoError(t, db.RotateAPIKey(t.Context(), "owner", hex.EncodeToString(hash[:])))
	const privateAccountID = "private-plex-account-id"
	require.NoError(t, db.LinkAccount(t.Context(), owner, store.LinkedAccount{Kind: "plex", AccountID: privateAccountID, Name: "Soren",
		Viewers: []store.LinkedViewer{{ServerID: "plex-home", ServerName: "Home", NativeID: "1", Name: "Soren"}}}))
	router, err := api.NewRouter(auth.New(db, false), nil, api.WithPeople(db, zerolog.Nop()))
	require.NoError(t, err)
	call := func(method, path string) *httptest.ResponseRecorder {
		req := httptest.NewRequestWithContext(t.Context(), method, path, nil)
		req.Header.Set("X-API-Key", "people-key")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		return w
	}
	w := call(http.MethodGet, "/api/people/linked")
	require.Equal(t, http.StatusOK, w.Code)
	var linked struct {
		Items []map[string]any `json:"items"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &linked))
	require.Len(t, linked.Items, 1)
	require.Equal(t, "soren", linked.Items[0]["name"])
	require.NotContains(t, w.Body.String(), privateAccountID, "the account id stays on the server")
	require.Contains(t, w.Body.String(), `"viewerId":null`, "no play recorded yet")
	id := strconv.FormatInt(int64(linked.Items[0]["id"].(float64)), 10)
	require.Equal(t, http.StatusConflict, call(http.MethodDelete, "/api/people/"+id).Code)
}
