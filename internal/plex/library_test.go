// SPDX-License-Identifier: GPL-2.0-or-later

package plex_test

import (
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/plex"
	"github.com/curatebrr/curatebrr/internal/store"
)

func TestLibraryFilesDiscoversLegacyTypesAndPagesOnlySelectedVideo(t *testing.T) {
	c := store.Connection{URL: "http://plex", Kind: "plex", SelectedLibraries: []string{"1", "3"}, Libraries: []store.Library{{ID: "1", Paths: []string{"/media/Movies"}}, {ID: "3", Paths: []string{"/media/Music"}}}}
	calls := 0
	client, err := plex.New(c, "secret", time.Second, zerolog.Nop(), roundTripFunc(func(r *http.Request) (*http.Response, error) {
		calls++
		require.Equal(t, http.MethodGet, r.Method)
		body := ""
		if r.URL.Path == "/library/sections" {
			body = `{"MediaContainer":{"Directory":[{"key":"1","type":"movie","Location":[{"path":"/media/Movies"}]},{"key":"2","type":"movie","Location":[{"path":"/media/Movies/Private"}]},{"key":"3","type":"artist","Location":[{"path":"/media/Music"}]}]}}`
		} else {
			require.Equal(t, "/library/sections/1/all", r.URL.Path)
			require.Equal(t, "1", r.URL.Query().Get("type"))
			if r.URL.Query().Get("X-Plex-Container-Start") == "" {
				body = `{"MediaContainer":{"size":1,"offset":0,"totalSize":2,"Metadata":[{"Media":[{"Part":[{"file":"/media/Movies/One/one.mkv","size":10},{"file":"/media/Movies/Private/secret.mkv","size":20}]}]}]}}`
			} else {
				require.Equal(t, "1", r.URL.Query().Get("X-Plex-Container-Start"))
				require.Equal(t, "1", r.URL.Query().Get("X-Plex-Container-Size"))
				body = `{"MediaContainer":{"size":1,"offset":1,"totalSize":2,"Metadata":[{"Media":[{"Part":[{"file":"/media/Movies/Unknown/unknown.mkv","size":30}]}]}]}}`
			}
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
	}))
	require.NoError(t, err)
	files, _, err := client.LibraryFiles(t.Context())
	require.NoError(t, err)
	require.Equal(t, []plex.LibraryFile{{LibraryID: "1", Path: "/media/Movies/One/one.mkv", Size: 10}, {LibraryID: "1", Path: "/media/Movies/Unknown/unknown.mkv", Size: 30}}, files)
	require.Equal(t, 3, calls)
}

func TestLibraryFilesRejectsUnreadablePlexPage(t *testing.T) {
	for _, body := range []string{`{}`, `{"MediaContainer":{"size":0,"offset":0,"totalSize":2}}`, `{"MediaContainer":{"size":1,"Metadata":[{"Media":[{"Part":[{"file":"/media/Movies/one.mkv"}]}]}]}}`} {
		t.Run(body, func(t *testing.T) {
			c := store.Connection{URL: "http://plex", SelectedLibraries: []string{"1"}, Libraries: []store.Library{{ID: "1", Type: "movie", Paths: []string{"/media/Movies"}}}}
			client, err := plex.New(c, "secret", time.Second, zerolog.Nop(), roundTripFunc(func(*http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
			}))
			require.NoError(t, err)
			files, _, err := client.LibraryFiles(t.Context())
			require.ErrorIs(t, err, plex.ErrResponse)
			require.Nil(t, files)
		})
	}
}

func TestLibraryFilesSharedEpisodeFileIsOneObservation(t *testing.T) {
	for _, tc := range []struct {
		name       string
		secondSize string
		conflict   bool
	}{{name: "same file", secondSize: "10"}, {name: "inconsistent catalog", secondSize: "11", conflict: true}} {
		t.Run(tc.name, func(t *testing.T) {
			c := store.Connection{URL: "http://plex", SelectedLibraries: []string{"tv"}, Libraries: []store.Library{{ID: "tv", Type: "show", Paths: []string{"/media/TV"}}}}
			client, err := plex.New(c, "secret", time.Second, zerolog.Nop(), roundTripFunc(func(r *http.Request) (*http.Response, error) {
				require.Equal(t, http.MethodGet, r.Method)
				require.Equal(t, "/library/sections/tv/all", r.URL.Path)
				require.Equal(t, "4", r.URL.Query().Get("type"))
				body := `{"MediaContainer":{"size":1,"offset":0,"totalSize":2,"Metadata":[{"ratingKey":"first-key","Media":[{"Part":[{"file":"/media/TV/Show/S01E01E02.mkv","size":10}]}]}]}}`
				if r.URL.Query().Get("X-Plex-Container-Start") != "" {
					require.Equal(t, "1", r.URL.Query().Get("X-Plex-Container-Start"))
					body = `{"MediaContainer":{"size":1,"offset":1,"totalSize":2,"Metadata":[{"ratingKey":"second-key","Media":[{"Part":[{"file":"/media/TV/Show/S01E01E02.mkv","size":` + tc.secondSize + `},{"file":"/media/TV/Show/alternate.mkv","size":20}]}]}]}}`
				}
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
			}))
			require.NoError(t, err)
			files, _, err := client.LibraryFiles(t.Context())
			if tc.conflict {
				require.ErrorIs(t, err, plex.ErrResponse)
				require.Nil(t, files)
			} else {
				require.NoError(t, err)
				require.Equal(t, []plex.LibraryFile{{LibraryID: "tv", Series: true, Path: "/media/TV/Show/S01E01E02.mkv", Size: 10}, {LibraryID: "tv", Series: true, Path: "/media/TV/Show/alternate.mkv", Size: 20}}, files, "ratingKeys never become stored identity; a duplicate part cannot hide later alternate parts")
			}
		})
	}
}
