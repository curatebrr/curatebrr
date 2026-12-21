// SPDX-License-Identifier: GPL-2.0-or-later

// Fixtures reconstructed from the published native contract.
// Paths, sizes and discovery documents are synthetic, not raw live captures.
package silo_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/silo"
	"github.com/curatebrr/curatebrr/internal/store"
)

type transportFunc func(*http.Request) (*http.Response, error)

func (f transportFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func response(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}
}

func connection() store.Connection {
	return store.Connection{Kind: "silo", URL: "http://silo:8080", ProfileID: "admin-profile",
		Libraries:         []store.Library{{ID: "movies", Paths: []string{"/server/library/Movies"}}, {ID: "nested", Paths: []string{"/server/library/Movies/Nested"}}},
		SelectedLibraries: []string{"movies"}}
}

func TestRefreshNativeSubtree(t *testing.T) {
	calls := 0
	client, err := silo.New(connection(), "test-secret", time.Second, zerolog.Nop(), transportFunc(func(r *http.Request) (*http.Response, error) {
		calls++
		require.Equal(t, "http://silo:8080/api/v2/scan", r.URL.String())
		require.Equal(t, http.MethodPost, r.Method)
		require.Equal(t, "Bearer test-secret", r.Header.Get("Authorization"))
		require.Equal(t, "admin-profile", r.Header.Get("X-Profile-Id"))
		require.Equal(t, "application/json", r.Header.Get("Content-Type"))
		body, err := io.ReadAll(r.Body)
		require.NoError(t, err)
		require.JSONEq(t, `{"path":"/server/library/Movies/1917"}`, string(body))
		return response(202, `{"status":"accepted","mode":"subtree","library_id":"movies"}`), nil
	}))
	require.NoError(t, err)
	require.NoError(t, client.Refresh(t.Context(), "/server/library/Movies/1917"))
	require.Equal(t, 1, calls, "acceptance is fire and forget")
}

func TestRefreshRefusesLibraryRootsBeforeAnyRequest(t *testing.T) {
	for folder, want := range map[string]error{
		"/server/library/Movies":        silo.ErrLibraryRoot,
		"/server/library/Movies/":       silo.ErrLibraryRoot,
		"/server/library/Movies/Nested": silo.ErrLibraryRoot,
		"/server/library":               silo.ErrOutsideLibrary,
		"/server/library/Movies2/title": silo.ErrOutsideLibrary,
		"relative":                      silo.ErrOutsideLibrary,
	} {
		t.Run(folder, func(t *testing.T) {
			calls := 0
			client, err := silo.New(connection(), "test-secret", time.Second, zerolog.Nop(), transportFunc(func(*http.Request) (*http.Response, error) {
				calls++
				return response(202, `{}`), nil
			}))
			require.NoError(t, err)
			err = client.Refresh(t.Context(), folder)
			require.ErrorIs(t, err, want)
			require.Zero(t, calls)
		})
	}
}

func TestRefreshPathNotFound(t *testing.T) {
	// The HTTP 400 envelope follows the published native Problem schema.
	client, err := silo.New(connection(), "test-secret", time.Second, zerolog.Nop(), transportFunc(func(*http.Request) (*http.Response, error) {
		return response(400, `{"type":"https://siloserver.org/docs/api/v2/problems/malformed_request","title":"Bad Request","status":400,"detail":"Path does not exist"}`), nil
	}))
	require.NoError(t, err)
	err = client.Refresh(t.Context(), "/server/library/Movies/Gone")
	require.ErrorIs(t, err, silo.ErrPathNotFound)
	var typed *silo.Error
	require.ErrorAs(t, err, &typed)
	require.Equal(t, 400, typed.StatusCode)
}

func TestFilesNativePathAndSize(t *testing.T) {
	client, err := silo.New(connection(), "test-secret", time.Second, zerolog.Nop(), transportFunc(func(r *http.Request) (*http.Response, error) {
		require.Equal(t, http.MethodGet, r.Method)
		require.Equal(t, "/api/v2/catalog/items/movie-tmdb-530915", r.URL.Path)
		require.Equal(t, "Bearer test-secret", r.Header.Get("Authorization"))
		require.Equal(t, "admin-profile", r.Header.Get("X-Profile-Id"))
		// Synthetic paths/sizes using the published catalog contract.
		return response(200, `{"content_id":"movie-tmdb-530915","folder_paths":["/server/library/Movies/1917"],"versions":[{"file_path":"/server/library/Movies/1917/movie.mkv","file_size":6500000000},{"file_path":"/server/library/Movies/1917/second.mkv","file_size":7200000000}]}`), nil
	}))
	require.NoError(t, err)
	files, err := client.Files(t.Context(), "movie-tmdb-530915")
	require.NoError(t, err)
	require.Equal(t, []silo.File{{Path: "/server/library/Movies/1917/movie.mkv", Size: 6500000000}, {Path: "/server/library/Movies/1917/second.mkv", Size: 7200000000}}, files)
}

func TestProbeRecordsBuildWithoutScanning(t *testing.T) {
	var requests []string
	client, err := silo.New(connection(), "test-secret", time.Second, zerolog.Nop(), transportFunc(func(r *http.Request) (*http.Response, error) {
		require.Equal(t, http.MethodGet, r.Method)
		requests = append(requests, r.URL.Path)
		switch r.URL.Path {
		case "/api/v2/system/info":
			return response(200, `{"server_version":"build-1353","api_major":2}`), nil
		case "/api/v2/catalog/items/movie-tmdb-530915":
			return response(200, `{"versions":[{"file_path":"/server/library/Movies/1917/movie.mkv","file_size":123}]}`), nil
		default:
			t.Fatalf("unexpected probe %s", r.URL.Path)
			return nil, nil
		}
	}))
	require.NoError(t, err)
	probe, err := client.Probe(t.Context(), "movie-tmdb-530915")
	require.NoError(t, err)
	require.Equal(t, "build-1353", probe.Build)
	require.True(t, probe.ItemFiles)
	require.Equal(t, []string{"/api/v2/system/info", "/api/v2/catalog/items/movie-tmdb-530915"}, requests)
}

func TestTypedErrorsDoNotExposeCredentials(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
		want   error
	}{
		{"not found", 404, `{"detail":"test-secret"}`, silo.ErrNotFound},
		{"permission", 403, `{"detail":"test-secret"}`, silo.ErrUnauthorized},
		{"unavailable", 503, `{"detail":"test-secret"}`, silo.ErrUnreachable},
		{"other bad request", 400, `{"detail":"test-secret"}`, silo.ErrResponse},
		{"invalid json", 200, `test-secret`, silo.ErrResponse},
		{"redirect", 302, `test-secret`, silo.ErrResponse},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client, err := silo.New(connection(), "test-secret", time.Second, zerolog.Nop(), transportFunc(func(*http.Request) (*http.Response, error) {
				return response(tc.status, tc.body), nil
			}))
			require.NoError(t, err)
			_, err = client.Files(t.Context(), "movie-tmdb-530915")
			require.ErrorIs(t, err, tc.want)
			require.NotContains(t, err.Error(), "test-secret")
			encoded, marshalErr := json.Marshal(err)
			require.NoError(t, marshalErr)
			require.NotContains(t, string(encoded), "test-secret")
		})
	}
	client, err := silo.New(connection(), "test-secret", time.Second, zerolog.Nop(), transportFunc(func(*http.Request) (*http.Response, error) {
		return nil, errors.New("http://test-secret@host")
	}))
	require.NoError(t, err)
	_, err = client.Files(t.Context(), "known")
	require.ErrorIs(t, err, silo.ErrUnreachable)
	require.NotContains(t, err.Error(), "test-secret")
}

func TestProbeFailedItemReadKeepsBuild(t *testing.T) {
	for status, want := range map[int]error{404: silo.ErrNotFound, 403: silo.ErrUnauthorized, 503: silo.ErrUnreachable} {
		client, err := silo.New(connection(), "test-secret", time.Second, zerolog.Nop(), transportFunc(func(r *http.Request) (*http.Response, error) {
			if r.URL.Path == "/api/v2/system/info" {
				return response(200, `{"server_version":"a-different-build"}`), nil
			}
			require.Equal(t, "/api/v2/catalog/items/movie-tmdb-530915", r.URL.Path)
			return response(status, `{}`), nil
		}))
		require.NoError(t, err)
		probe, err := client.Probe(t.Context(), "movie-tmdb-530915")
		require.ErrorIs(t, err, want)
		require.Equal(t, "a-different-build", probe.Build)
		require.False(t, probe.ItemFiles)
	}
}

func TestFilesSeriesReadsEachEpisodeThroughNativeCatalog(t *testing.T) {
	responses := map[string]string{
		"/api/v2/catalog/items/series-tvdb-123":                     `{"type":"series","versions":[]}`,
		"/api/v2/catalog/series/series-tvdb-123/seasons":            `{"items":[{"season_number":1}]}`,
		"/api/v2/catalog/series/series-tvdb-123/seasons/1/episodes": `{"items":[{"content_id":"episode-tvdb-123-1-1"},{"content_id":"episode-tvdb-123-1-2"}]}`,
		"/api/v2/catalog/items/episode-tvdb-123-1-1":                `{"versions":[{"file_path":"/server/library/TV/Show/Season 1/one.mkv","file_size":123}]}`,
		"/api/v2/catalog/items/episode-tvdb-123-1-2":                `{"versions":[{"file_path":"/server/library/TV/Show/Season 1/two.mkv","file_size":456}]}`,
	}
	client, err := silo.New(connection(), "test-secret", time.Second, zerolog.Nop(), transportFunc(func(r *http.Request) (*http.Response, error) {
		body, ok := responses[r.URL.Path]
		require.True(t, ok, r.URL.Path)
		return response(200, body), nil
	}))
	require.NoError(t, err)
	files, err := client.Files(t.Context(), "series-tvdb-123")
	require.NoError(t, err)
	require.Equal(t, []silo.File{{Path: "/server/library/TV/Show/Season 1/one.mkv", Size: 123}, {Path: "/server/library/TV/Show/Season 1/two.mkv", Size: 456}}, files)
}

func TestFilesRejectsIncompleteCatalogResponses(t *testing.T) {
	for _, body := range []string{`null`, `{}`, `{"versions":null}`, `{"versions":[{}]}`, `{"versions":[{"file_path":"/movie.mkv"}]}`, `{"versions":[{"file_path":"","file_size":123}]}`} {
		t.Run(body, func(t *testing.T) {
			client, err := silo.New(connection(), "test-secret", time.Second, zerolog.Nop(), transportFunc(func(*http.Request) (*http.Response, error) {
				return response(200, body), nil
			}))
			require.NoError(t, err)
			files, err := client.Files(t.Context(), "movie-tmdb-530915")
			require.ErrorIs(t, err, silo.ErrResponse, "an incomplete response must not confirm a removal or a size")
			require.Nil(t, files)
		})
	}
}

func TestFilesPreservesExplicitEmptyVersions(t *testing.T) {
	client, err := silo.New(connection(), "test-secret", time.Second, zerolog.Nop(), transportFunc(func(*http.Request) (*http.Response, error) {
		return response(200, `{"versions":[]}`), nil
	}))
	require.NoError(t, err)
	files, err := client.Files(t.Context(), "known")
	require.NoError(t, err)
	require.Empty(t, files)
}

func TestFilesRejectsIncompleteSeriesCollections(t *testing.T) {
	for _, stage := range []string{"seasons", "episodes"} {
		for _, body := range []string{`null`, `{}`, `{"items":null}`} {
			t.Run(stage+body, func(t *testing.T) {
				client, err := silo.New(connection(), "test-secret", time.Second, zerolog.Nop(), transportFunc(func(r *http.Request) (*http.Response, error) {
					switch r.URL.Path {
					case "/api/v2/catalog/items/series-tvdb-123":
						return response(200, `{"type":"series","versions":[]}`), nil
					case "/api/v2/catalog/series/series-tvdb-123/seasons":
						if stage == "seasons" {
							return response(200, body), nil
						}
						return response(200, `{"items":[{"season_number":1}]}`), nil
					default:
						return response(200, body), nil
					}
				}))
				require.NoError(t, err)
				files, err := client.Files(t.Context(), "series-tvdb-123")
				require.ErrorIs(t, err, silo.ErrResponse)
				require.Nil(t, files)
			})
		}
	}
}

func TestProbeRejectsMissingBuild(t *testing.T) {
	for _, body := range []string{`null`, `{}`, `{"server_version":""}`} {
		client, err := silo.New(connection(), "test-secret", time.Second, zerolog.Nop(), transportFunc(func(r *http.Request) (*http.Response, error) {
			if r.URL.Path == "/api/v2/system/info" {
				return response(200, body), nil
			}
			return response(200, `{"state":"available","allowed":true}`), nil
		}))
		require.NoError(t, err)
		_, err = client.Probe(t.Context(), "movie-tmdb-530915")
		require.ErrorIs(t, err, silo.ErrResponse)
	}
}

func TestExplicitRequestTimeoutCoversHeadersAndBody(t *testing.T) {
	for _, flush := range []bool{false, true} {
		t.Run(strconv.FormatBool(flush), func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if flush {
					w.WriteHeader(200)
					w.(http.Flusher).Flush()
				}
				<-r.Context().Done()
			}))
			defer server.Close()
			c := connection()
			c.URL = server.URL
			client, err := silo.New(c, "test-secret", 20*time.Millisecond, zerolog.Nop(), nil)
			require.NoError(t, err)
			_, err = client.Files(t.Context(), "known")
			require.ErrorIs(t, err, silo.ErrUnreachable)
		})
	}
}

func TestCallerDeadlineIsPreserved(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	deadline, _ := ctx.Deadline()
	client, err := silo.New(connection(), "test-secret", time.Minute, zerolog.Nop(), transportFunc(func(r *http.Request) (*http.Response, error) {
		actual, ok := r.Context().Deadline()
		require.True(t, ok)
		require.Equal(t, deadline, actual)
		return response(200, `{"versions":[]}`), nil
	}))
	require.NoError(t, err)
	_, err = client.Files(ctx, "known")
	require.NoError(t, err)
}

func TestEmptyProbeTitleDoesNotProvePathSizeCapability(t *testing.T) {
	client, err := silo.New(connection(), "test-secret", time.Second, zerolog.Nop(), transportFunc(func(r *http.Request) (*http.Response, error) {
		switch r.URL.Path {
		case "/api/v2/system/info":
			return response(200, `{"server_version":"build-1353"}`), nil
		default:
			return response(200, `{"versions":[]}`), nil
		}
	}))
	require.NoError(t, err)
	probe, err := client.Probe(t.Context(), "known")
	require.NoError(t, err)
	require.Equal(t, "build-1353", probe.Build)
	require.False(t, probe.ItemFiles, "no observed file means path/size visibility remains unproven")
}

func TestFilesRejectsMissingSeriesIdentifiers(t *testing.T) {
	for _, stage := range []string{"seasons", "episodes"} {
		t.Run(stage, func(t *testing.T) {
			client, err := silo.New(connection(), "test-secret", time.Second, zerolog.Nop(), transportFunc(func(r *http.Request) (*http.Response, error) {
				switch r.URL.Path {
				case "/api/v2/catalog/items/series-tvdb-123":
					return response(200, `{"type":"series","versions":[]}`), nil
				case "/api/v2/catalog/series/series-tvdb-123/seasons":
					if stage == "seasons" {
						return response(200, `{"items":[{}]}`), nil
					}
					return response(200, `{"items":[{"season_number":1}]}`), nil
				case "/api/v2/catalog/series/series-tvdb-123/seasons/1/episodes":
					return response(200, `{"items":[{}]}`), nil
				default:
					return response(200, `{"items":[]}`), nil
				}
			}))
			require.NoError(t, err)
			files, err := client.Files(t.Context(), "series-tvdb-123")
			require.ErrorIs(t, err, silo.ErrResponse)
			require.Nil(t, files)
		})
	}
}

func TestRefreshMissingScanCapability(t *testing.T) {
	client, err := silo.New(connection(), "test-secret", time.Second, zerolog.Nop(), transportFunc(func(r *http.Request) (*http.Response, error) {
		require.Equal(t, http.MethodPost, r.Method)
		require.Equal(t, "/api/v2/scan", r.URL.Path)
		return response(404, `{}`), nil
	}))
	require.NoError(t, err)
	err = client.Refresh(t.Context(), "/server/library/Movies/1917")
	require.ErrorIs(t, err, silo.ErrMissingCapability)
	var typed *silo.Error
	require.ErrorAs(t, err, &typed)
	require.Equal(t, 404, typed.StatusCode)
}

func TestRefreshAcceptsSuccessfulStatus(t *testing.T) {
	for _, status := range []int{200, 204} {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			client, err := silo.New(connection(), "test-secret", time.Second, zerolog.Nop(), transportFunc(func(*http.Request) (*http.Response, error) {
				return response(status, ""), nil
			}))
			require.NoError(t, err)
			require.NoError(t, client.Refresh(t.Context(), "/server/library/Movies/1917"))
		})
	}
}

func TestFilesSeriesSkipsOnlyMissingEpisode(t *testing.T) {
	for _, tc := range []struct {
		status int
		want   error
	}{
		{404, nil},
		{403, silo.ErrUnauthorized},
		{503, silo.ErrUnreachable},
		{500, silo.ErrResponse},
	} {
		t.Run(strconv.Itoa(tc.status), func(t *testing.T) {
			client, err := silo.New(connection(), "test-secret", time.Second, zerolog.Nop(), transportFunc(func(r *http.Request) (*http.Response, error) {
				switch r.URL.Path {
				case "/api/v2/catalog/items/series-tvdb-123":
					return response(200, `{"type":"series","versions":[]}`), nil
				case "/api/v2/catalog/series/series-tvdb-123/seasons":
					return response(200, `{"items":[{"season_number":1}]}`), nil
				case "/api/v2/catalog/series/series-tvdb-123/seasons/1/episodes":
					return response(200, `{"items":[{"content_id":"episode-tvdb-123-1-1"},{"content_id":"episode-tvdb-123-1-2"}]}`), nil
				case "/api/v2/catalog/items/episode-tvdb-123-1-1":
					return response(tc.status, `{}`), nil
				case "/api/v2/catalog/items/episode-tvdb-123-1-2":
					return response(200, `{"versions":[{"file_path":"/server/library/TV/Show/Season 1/two.mkv","file_size":456}]}`), nil
				default:
					t.Fatalf("unexpected request: %s", r.URL.Path)
					return nil, nil
				}
			}))
			require.NoError(t, err)
			files, err := client.Files(t.Context(), "series-tvdb-123")
			if tc.want != nil {
				require.ErrorIs(t, err, tc.want)
				require.Nil(t, files)
				return
			}
			require.NoError(t, err)
			require.Equal(t, []silo.File{{Path: "/server/library/TV/Show/Season 1/two.mkv", Size: 456}}, files)
		})
	}
}

func TestFilesMissingSeriesReturnsNotFound(t *testing.T) {
	client, err := silo.New(connection(), "test-secret", time.Second, zerolog.Nop(), transportFunc(func(r *http.Request) (*http.Response, error) {
		require.Equal(t, "/api/v2/catalog/items/series-tvdb-123", r.URL.Path)
		return response(404, `{}`), nil
	}))
	require.NoError(t, err)
	files, err := client.Files(t.Context(), "series-tvdb-123")
	require.ErrorIs(t, err, silo.ErrNotFound)
	require.Nil(t, files)
}

func TestNewRejectsNonPositiveTimeout(t *testing.T) {
	for _, timeout := range []time.Duration{0, -time.Second} {
		t.Run(timeout.String(), func(t *testing.T) {
			client, err := silo.New(connection(), "test-secret", timeout, zerolog.Nop(), nil)
			require.Error(t, err)
			require.Nil(t, client)
		})
	}
}
