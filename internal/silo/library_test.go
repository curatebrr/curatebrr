// SPDX-License-Identifier: GPL-2.0-or-later

package silo_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/silo"
	"github.com/curatebrr/curatebrr/internal/store"
)

// Synthetic fixtures follow the published Silo native v2 catalog contract:
// https://github.com/Silo-Server/silo-server/blob/main/contracts/api/v2/fixtures/list_catalog_items_ok.json
// Cards expose IDs and opaque page cursors; file paths require item detail.
func TestLibraryFilesPagesSelectedVideoCatalog(t *testing.T) {
	c := connection()
	c.Libraries[0].Type = "movies"
	calls := 0
	client, err := silo.New(c, "secret", time.Second, zerolog.Nop(), transportFunc(func(r *http.Request) (*http.Response, error) {
		calls++
		require.Equal(t, http.MethodGet, r.Method, "compare must never scan")
		require.Equal(t, "movies", r.URL.Query().Get("library_id"))
		switch r.URL.Path {
		case "/api/v2/catalog":
			require.Equal(t, "movie", r.URL.Query().Get("type"))
			require.Empty(t, r.URL.Query().Get("limit"), "use Silo's default page size")
			if r.URL.Query().Get("cursor") == "" {
				return response(200, `{"items":[{"content_id":"movie-one"}],"page":{"has_more":true,"next_cursor":"opaque+next/token="}}`), nil
			}
			require.Equal(t, "opaque+next/token=", r.URL.Query().Get("cursor"))
			return response(200, `{"items":[{"content_id":"local-unknown"}],"page":{"has_more":false}}`), nil
		case "/api/v2/catalog/items/movie-one":
			return response(200, `{"versions":[{"file_path":"/server/library/Movies/One/one.mkv","file_size":10},{"file_path":"/server/library/Movies/Nested/secret.mkv","file_size":20},{"file_path":"/elsewhere/out.mkv","file_size":30}]}`), nil
		case "/api/v2/catalog/items/local-unknown":
			return response(200, `{"versions":[{"file_path":"/server/library/Movies/Unknown/unknown.mkv","file_size":40}]}`), nil
		default:
			t.Fatalf("unexpected catalog read %s", r.URL.String())
			return nil, nil
		}
	}))
	require.NoError(t, err)
	files, err := client.LibraryFiles(t.Context())
	require.NoError(t, err)
	require.Equal(t, []silo.LibraryFile{{LibraryID: "movies", TitleID: "movie-one", Path: "/server/library/Movies/One/one.mkv", Size: 10}, {LibraryID: "movies", TitleID: "local-unknown", Path: "/server/library/Movies/Unknown/unknown.mkv", Size: 40}}, files)
	require.Equal(t, 4, calls)
}

func TestLibraryFilesRejectsIncompleteCatalog(t *testing.T) {
	for _, body := range []string{
		`{}`, `{"items":[],"page":{}}`, `{"items":[],"page":{"has_more":true,"next_cursor":"next"}}`,
		`{"items":[{"content_id":"one"}],"page":{"has_more":true}}`,
		`{"items":[{}],"page":{"has_more":false}}`,
	} {
		t.Run(body, func(t *testing.T) {
			client, err := silo.New(connection(), "secret", time.Second, zerolog.Nop(), transportFunc(func(*http.Request) (*http.Response, error) {
				return response(200, body), nil
			}))
			require.NoError(t, err)
			files, err := client.LibraryFiles(t.Context())
			require.ErrorIs(t, err, silo.ErrResponse)
			require.Nil(t, files, "an incomplete read cannot establish absence")
		})
	}
}

func TestLibraryFilesRejectsRepeatedCursorAndUnreadableDetail(t *testing.T) {
	for _, detail := range []string{`{"versions":[]}`, `{}`} {
		t.Run(detail, func(t *testing.T) {
			page := 0
			client, err := silo.New(connection(), "secret", time.Second, zerolog.Nop(), transportFunc(func(r *http.Request) (*http.Response, error) {
				if r.URL.Path == "/api/v2/catalog" {
					page++
					id := "one"
					if page > 1 {
						id = "two"
					}
					return response(200, `{"items":[{"content_id":"`+id+`"}],"page":{"has_more":true,"next_cursor":"same"}}`), nil
				}
				return response(200, detail), nil
			}))
			require.NoError(t, err)
			files, err := client.LibraryFiles(t.Context())
			require.ErrorIs(t, err, silo.ErrResponse)
			require.Nil(t, files)
		})
	}
}

func TestLibraryFilesEpisodeScopeSkipsNonVideoLibraries(t *testing.T) {
	c := connection()
	c.Libraries = []store.Library{{ID: "tv", Type: "series", Paths: []string{"/server/library/TV"}}, {ID: "music", Type: "music", Paths: []string{"/server/library/Music"}}}
	c.SelectedLibraries = []string{"tv", "music"}
	calls := 0
	client, err := silo.New(c, "secret", time.Second, zerolog.Nop(), transportFunc(func(r *http.Request) (*http.Response, error) {
		calls++
		require.Equal(t, "/api/v2/catalog", r.URL.Path)
		require.Equal(t, "tv", r.URL.Query().Get("library_id"))
		require.Equal(t, "episode", r.URL.Query().Get("type"))
		return response(200, `{"items":[],"page":{"has_more":false}}`), nil
	}))
	require.NoError(t, err)
	files, err := client.LibraryFiles(t.Context())
	require.NoError(t, err)
	require.Empty(t, files)
	require.Equal(t, 1, calls)
}

func TestLibraryFilesSharedEpisodeFileIsOneObservation(t *testing.T) {
	for _, tc := range []struct {
		name       string
		secondSize string
		conflict   bool
	}{{name: "same file", secondSize: "10"}, {name: "inconsistent catalog", secondSize: "11", conflict: true}} {
		t.Run(tc.name, func(t *testing.T) {
			c := connection()
			c.Libraries = []store.Library{{ID: "tv", Type: "series", Paths: []string{"/server/library/TV"}}}
			c.SelectedLibraries = []string{"tv"}
			client, err := silo.New(c, "secret", time.Second, zerolog.Nop(), transportFunc(func(r *http.Request) (*http.Response, error) {
				require.Equal(t, http.MethodGet, r.Method)
				require.Equal(t, "tv", r.URL.Query().Get("library_id"))
				switch r.URL.Path {
				case "/api/v2/catalog":
					require.Equal(t, "episode", r.URL.Query().Get("type"))
					if r.URL.Query().Get("cursor") == "" {
						return response(200, `{"items":[{"content_id":"episode-one"}],"page":{"has_more":true,"next_cursor":"next"}}`), nil
					}
					require.Equal(t, "next", r.URL.Query().Get("cursor"))
					return response(200, `{"items":[{"content_id":"episode-two"}],"page":{"has_more":false}}`), nil
				case "/api/v2/catalog/items/episode-one":
					return response(200, `{"versions":[{"file_path":"/server/library/TV/Show/S01E01E02.mkv","file_size":10}]}`), nil
				case "/api/v2/catalog/items/episode-two":
					return response(200, `{"versions":[{"file_path":"/server/library/TV/Show/S01E01E02.mkv","file_size":`+tc.secondSize+`}]}`), nil
				default:
					t.Fatalf("unexpected request %s", r.URL)
					return nil, nil
				}
			}))
			require.NoError(t, err)
			files, err := client.LibraryFiles(t.Context())
			if tc.conflict {
				require.ErrorIs(t, err, silo.ErrResponse)
				require.Nil(t, files)
			} else {
				require.NoError(t, err)
				require.Equal(t, []silo.LibraryFile{{LibraryID: "tv", TitleID: "episode-one", Series: true, Path: "/server/library/TV/Show/S01E01E02.mkv", Size: 10}}, files)
			}
		})
	}
}
