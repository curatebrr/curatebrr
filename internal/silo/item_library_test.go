// SPDX-License-Identifier: GPL-2.0-or-later

package silo_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/silo"
)

func TestItemLibrary(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"folder in unselected nested library", `{"folder_paths":["/server/library/Movies/Nested/One"]}`, "nested"},
		{"nested root itself", `{"folder_paths":["/server/library/Movies/Nested"],"versions":[{"file_path":"/server/library/Movies/Nested/One.mkv"}]}`, "nested"},
		{"file without size", `{"versions":[{"file_path":"/server/library/Movies/One.mkv"}]}`, "movies"},
		{"directory prefix", `{"folder_paths":["/server/library/Movies2/One"]}`, ""},
		{"ambiguous versions", `{"versions":[{"file_path":"/server/library/Movies/One.mkv"},{"file_path":"/server/library/Movies/Nested/One.mkv"}]}`, ""},
		{"hidden paths", `{"versions":[]}`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client, err := silo.New(connection(), "secret", time.Second, zerolog.Nop(), transportFunc(func(r *http.Request) (*http.Response, error) {
				require.Equal(t, http.MethodGet, r.Method)
				require.Equal(t, "/api/v2/catalog/items/movie-tmdb-12", r.URL.RequestURI())
				return response(200, tc.body), nil
			}))
			require.NoError(t, err)
			lib, err := client.ItemLibrary(t.Context(), "movie-tmdb-12")
			require.NoError(t, err)
			require.Equal(t, tc.want, lib.ID)
		})
	}
}
