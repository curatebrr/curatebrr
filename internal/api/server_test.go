// SPDX-License-Identifier: GPL-2.0-or-later

package api

import (
	"compress/gzip"
	"encoding/json"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/auth"
	"github.com/curatebrr/curatebrr/internal/buildinfo"
	"github.com/curatebrr/curatebrr/internal/store"
	"github.com/curatebrr/curatebrr/internal/store/storetest"
	"github.com/curatebrr/curatebrr/web"
)

func openTestStore(t *testing.T) *store.Store {
	t.Helper()
	db, err := storetest.Open(t.Context(), filepath.Join(t.TempDir(), "test.db"))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	return db
}

func newTestRouter(t *testing.T) chi.Router {
	t.Helper()
	router, err := NewRouter(auth.New(openTestStore(t), false), nil)
	require.NoError(t, err)
	return router
}

func TestHealth(t *testing.T) {
	router := newTestRouter(t)
	response := httptest.NewRecorder()
	router.ServeHTTP(response, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/health", nil))
	require.Equal(t, http.StatusOK, response.Code)
	require.Equal(t, "application/json", response.Header().Get("Content-Type"))
	var body struct {
		Status  string `json:"status"`
		Version string `json:"version"`
	}
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &body))
	require.Equal(t, "ok", body.Status)
	require.Equal(t, buildinfo.Version, body.Version)
}

func TestFrontendAndUnknownAPIRoutes(t *testing.T) {
	router := newTestRouter(t)
	for _, tc := range []struct {
		path    string
		status  int
		content string
	}{
		{path: "/", status: http.StatusOK, content: "<html"},
		{path: "/api", status: http.StatusUnauthorized, content: ""},
		{path: "/api/missing", status: http.StatusUnauthorized, content: ""},
		{path: "/assets/missing.js", status: http.StatusNotFound, content: "404"},
	} {
		t.Run(tc.path, func(t *testing.T) {
			response := httptest.NewRecorder()
			router.ServeHTTP(response, httptest.NewRequestWithContext(t.Context(), http.MethodGet, tc.path, nil))
			require.Equal(t, tc.status, response.Code)
			require.Contains(t, response.Body.String(), tc.content)
		})
	}
}

func TestMountedUI(t *testing.T) {
	router, err := NewRouter(auth.New(openTestStore(t), false), nil, WithBaseURL("/apps/media/"))
	require.NoError(t, err)
	for _, tc := range []struct {
		path   string
		status int
	}{
		{"/apps/media?from=link", http.StatusPermanentRedirect},
		{"/apps/media/", http.StatusOK},
		{"/apps/media/movie/123", http.StatusOK},
		{"/apps/media/api/missing", http.StatusUnauthorized},
		{"/apps/media-other/", http.StatusNotFound},
		{"/apps/media%2Fhealth", http.StatusNotFound},
		{"/", http.StatusNotFound},
	} {
		response := httptest.NewRecorder()
		router.ServeHTTP(response, httptest.NewRequestWithContext(t.Context(), http.MethodGet, tc.path, nil))
		require.Equal(t, tc.status, response.Code, tc.path)
		switch tc.status {
		case http.StatusPermanentRedirect:
			require.Equal(t, "/apps/media/?from=link", response.Header().Get("Location"))
		case http.StatusOK:
			require.Contains(t, response.Body.String(), `<base href="/apps/media/"`)
		}
	}
}

func TestCompressedFrontendAssets(t *testing.T) {
	router := newTestRouter(t)
	assets, err := web.Assets()
	require.NoError(t, err)
	for _, pattern := range []string{"assets/*.js", "assets/*.css"} {
		names, err := fs.Glob(assets, pattern)
		require.NoError(t, err)
		require.NotEmpty(t, names)
		for _, name := range names {
			t.Run(name, func(t *testing.T) {
				read := func(encoding string) *httptest.ResponseRecorder {
					response := httptest.NewRecorder()
					request := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/"+name, nil)
					request.Header.Set("Accept-Encoding", encoding)
					router.ServeHTTP(response, request)
					require.Equal(t, http.StatusOK, response.Code)
					require.Contains(t, response.Header().Values("Vary"), "Accept-Encoding")
					return response
				}
				plain := read("gzip;q=0")
				require.Empty(t, plain.Header().Get("Content-Encoding"))
				brotli := read("gzip, deflate, br")
				require.Equal(t, "br", brotli.Header().Get("Content-Encoding"))
				expected, err := fs.ReadFile(assets, name+".br")
				require.NoError(t, err)
				require.Equal(t, expected, brotli.Body.Bytes())
				compressed := read("br;q=0, gzip, deflate")
				require.Equal(t, "gzip", compressed.Header().Get("Content-Encoding"))
				require.Equal(t, plain.Header().Get("Content-Type"), compressed.Header().Get("Content-Type"))
				reader, err := gzip.NewReader(compressed.Body)
				require.NoError(t, err)
				got, err := io.ReadAll(reader)
				require.NoError(t, err)
				require.NoError(t, reader.Close())
				require.Equal(t, plain.Body.Bytes(), got)
			})
		}
	}
}

func TestOwnerListCompression(t *testing.T) {
	payload := []byte(`{"items":[{"id":"first"},{"id":"second"}]}`)
	for _, tc := range []struct{ path, accept, want string }{
		{"/api/ui/activity?state=Held", "gzip, deflate, br", "gzip"},
		{"/api/requests", "gzip;q=0", ""},
		{"/api/mismatches", "identity", ""},
		{"/api/plays", "GZIP", "gzip"},
		{"/api/events", "gzip", ""},
		{"/api/auth/me", "gzip", ""},
		{"/api/connections", "gzip", ""},
	} {
		t.Run(tc.path, func(t *testing.T) {
			var writeErr error
			handler := compressLists(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.Header().Set("Cache-Control", "no-store")
				_, writeErr = w.Write(payload)
			}))
			req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, tc.path, nil)
			req.Header.Set("Accept-Encoding", tc.accept)
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, req)
			require.NoError(t, writeErr)
			require.Equal(t, tc.want, w.Header().Get("Content-Encoding"))
			require.Equal(t, "no-store", w.Header().Get("Cache-Control"))
			if tc.want == "" {
				require.Equal(t, payload, w.Body.Bytes())
				return
			}
			require.Contains(t, w.Header().Values("Vary"), "Accept-Encoding")
			reader, err := gzip.NewReader(w.Body)
			require.NoError(t, err)
			got, err := io.ReadAll(reader)
			require.NoError(t, err)
			require.NoError(t, reader.Close())
			require.Equal(t, payload, got)
		})
	}
}
