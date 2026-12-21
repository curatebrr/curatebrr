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

func TestMusicFilesSkipsSelectedNonMusicLibraries(t *testing.T) {
	for _, legacy := range []bool{false, true} {
		name := "stored types"
		if legacy {
			name = "legacy connection discovers types"
		}
		t.Run(name, func(t *testing.T) {
			connection := musicConnection()
			connection.SelectedLibraries = []string{"1", "3", "4"}
			if legacy {
				for i := range connection.Libraries {
					connection.Libraries[i].Type = ""
				}
			}
			var reads []string
			client, err := plex.New(connection, "owner-secret", time.Second, zerolog.Nop(), roundTripFunc(func(r *http.Request) (*http.Response, error) {
				reads = append(reads, r.URL.Path)
				status := http.StatusOK
				body := `{"MediaContainer":{"size":1,"Metadata":[{"Media":[{"Part":[{"file":"/media/Music/Artist/Album/01.flac","size":101}]}]}]}}`
				switch r.URL.Path {
				case "/library/sections":
					body = `{"MediaContainer":{"Directory":[{"key":"1","type":"movie","Location":[{"path":"/media/Movies"}]},{"key":"3","type":"artist","Location":[{"path":"/media/Music"}]},{"key":"4","type":"show","Location":[{"path":"/media/TV"}]}]}}`
				case "/library/sections/3/all":
					require.Equal(t, "10", r.URL.Query().Get("type"))
				default:
					status, body = http.StatusBadRequest, `{"error":"tracks are not supported in video libraries"}`
				}
				return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}, nil
			}))
			require.NoError(t, err)
			files, err := client.Files(t.Context(), plex.Title{Path: "/media/Music/Artist/Album"})
			require.NoError(t, err, "selected video libraries must not break music reads")
			require.Equal(t, []plex.File{{Path: "/media/Music/Artist/Album/01.flac", Size: 101}}, files)
			want := []string{"/library/sections/3/all"}
			if legacy {
				want = []string{"/library/sections", "/library/sections/3/all"}
			}
			require.Equal(t, want, reads)
		})
	}
}

func TestFilesRefusesRootsBeforeHTTP(t *testing.T) {
	for _, name := range []string{"/", "/media/Music", "/media/Music/Artist/..", "/media/Movies", "/media/Music/Concerts"} {
		t.Run(name, func(t *testing.T) {
			calls := 0
			client, err := plex.New(musicConnection(), "owner-secret", time.Second, zerolog.Nop(), roundTripFunc(func(*http.Request) (*http.Response, error) {
				calls++
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"MediaContainer":{"size":1,"Metadata":[{"Media":[{"Part":[{"file":"/media/Music/Artist/Album/01.flac","size":101}]}]}]}}`))}, nil
			}))
			require.NoError(t, err)
			files, err := client.Files(t.Context(), plex.Title{Path: name, ExternalID: "mbid://album-id"})
			require.ErrorIs(t, err, plex.ErrLibraryRoot)
			require.Nil(t, files)
			require.Zero(t, calls, "root rejection must precede metadata reads and external-ID fallback")
		})
	}
}

func TestRootLibraryLocationAllowsTargetedDescendantsOnly(t *testing.T) {
	connection := store.Connection{URL: "http://plex.invalid", Libraries: []store.Library{{ID: "music", Type: "artist", Paths: []string{"/"}}}, SelectedLibraries: []string{"music"}}
	var reads []string
	client, err := plex.New(connection, "owner-secret", time.Second, zerolog.Nop(), roundTripFunc(func(r *http.Request) (*http.Response, error) {
		reads = append(reads, r.URL.Path)
		body := ""
		if strings.HasSuffix(r.URL.Path, "/refresh") {
			require.Equal(t, "/Artist/Album", r.URL.Query().Get("path"))
		} else {
			require.Equal(t, "/library/sections/music/all", r.URL.Path)
			body = `{"MediaContainer":{"size":1,"Metadata":[{"Media":[{"Part":[{"file":"/Artist/Album/01.flac","size":101},{"file":"/Other/02.flac","size":202}]}]}]}}`
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
	}))
	require.NoError(t, err)
	files, err := client.Files(t.Context(), plex.Title{Path: "/Artist/Album"})
	require.NoError(t, err)
	require.Equal(t, []plex.File{{Path: "/Artist/Album/01.flac", Size: 101}}, files)
	require.NoError(t, client.Refresh(t.Context(), "/Artist/Album"))
	require.Equal(t, []string{"/library/sections/music/all", "/library/sections/music/refresh"}, reads)
	_, err = client.Files(t.Context(), plex.Title{Path: "/"})
	require.ErrorIs(t, err, plex.ErrLibraryRoot)
	require.ErrorIs(t, client.Refresh(t.Context(), "/"), plex.ErrLibraryRoot)
	require.Len(t, reads, 2)
}
