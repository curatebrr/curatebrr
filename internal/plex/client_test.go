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

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func musicConnection() store.Connection {
	return store.Connection{URL: "http://plex.invalid:32400", Libraries: []store.Library{
		{ID: "1", Name: "Movies", Type: "movie", Paths: []string{"/media/Movies"}},
		{ID: "3", Name: "Music", Type: "artist", Paths: []string{"/media/Music", "/other/Music"}},
		{ID: "4", Name: "Concerts", Type: "show", Paths: []string{"/media/Music/Concerts"}},
	}, SelectedLibraries: []string{"3"}}
}

func TestRefreshTargetsSelectedLibraryFolder(t *testing.T) {
	for _, tc := range []struct {
		folder string
		want   error
	}{
		{folder: "/media/Music/Artist/Album & More"},
		{folder: "/other/Music/Artist/Album"},
		{folder: "/media/Music", want: plex.ErrLibraryRoot},
		{folder: "/media/Music/Artist/..", want: plex.ErrLibraryRoot},
		{folder: "/media/Music/Concerts", want: plex.ErrLibraryRoot},
		{folder: "/media/Movies/Title", want: plex.ErrOutsideLibrary},
		{folder: "/media/Music2/Album", want: plex.ErrOutsideLibrary},
		{folder: "/", want: plex.ErrOutsideLibrary},
		{folder: "", want: plex.ErrOutsideLibrary},
		{folder: "relative/Album", want: plex.ErrOutsideLibrary},
	} {
		t.Run(tc.folder, func(t *testing.T) {
			var requests []*http.Request
			client, err := plex.New(musicConnection(), "owner-secret", time.Second, zerolog.Nop(), roundTripFunc(func(r *http.Request) (*http.Response, error) {
				requests = append(requests, r)
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(""))}, nil
			}))
			require.NoError(t, err)
			err = client.Refresh(t.Context(), tc.folder)
			if tc.want != nil {
				require.ErrorIs(t, err, tc.want)
				require.Empty(t, requests)
				return
			}
			require.NoError(t, err)
			require.Len(t, requests, 1, "refresh returns after the request, without polling")
			r := requests[0]
			require.Equal(t, http.MethodGet, r.Method)
			require.Equal(t, "/library/sections/3/refresh", r.URL.Path)
			require.Equal(t, tc.folder, r.URL.Query().Get("path"))
			require.Equal(t, "owner-secret", r.Header.Get("X-Plex-Token"))
			require.NotContains(t, r.URL.String(), "owner-secret")
		})
	}
}
