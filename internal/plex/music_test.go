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

func TestMusicAlbumPages(t *testing.T) {
	const first = `{"MediaContainer":{"offset":0,"size":1,"totalSize":2,"Metadata":[{"type":"album","ratingKey":"7","guid":"mbid://Edition"}]}}`
	const last = `{"MediaContainer":{"offset":1,"size":1,"totalSize":2,"Metadata":[{"type":"album","ratingKey":"8"}]}}`
	for _, tc := range []struct {
		name     string
		budget   *plex.AlbumBudget
		wantKeys []string
	}{
		{"catalog follows pages", nil, []string{"7", "8"}},
		{"exact edition leaves a track read", plex.NewAlbumBudget(2, "group", []string{"edition"}), []string{"7"}},
		{"incomplete page cannot prove absence", plex.NewAlbumBudget(2, "other", nil), nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var paths []string
			client, err := plex.New(store.Connection{ID: "home", URL: "http://plex/base"}, "key", time.Second, zerolog.Nop(), roundTripFunc(func(r *http.Request) (*http.Response, error) {
				paths = append(paths, r.URL.Path)
				require.Equal(t, "key", r.Header.Get("X-Plex-Token"))
				require.Equal(t, "home", r.Header.Get("X-Plex-Client-Identifier"))
				require.Equal(t, http.MethodGet, r.Method)
				body := first
				if r.URL.Path == "/base/library/metadata/7/children" {
					body = `{"MediaContainer":{"size":1,"Metadata":[{"type":"track","ratingKey":"9","index":1}]}}`
				} else {
					require.Equal(t, "/base/library/sections/4/all", r.URL.Path)
					require.Contains(t, r.URL.RawQuery, "artist.title==A+%26+B%3D1")
					require.Empty(t, r.URL.Query().Get("title"))
					if len(paths) == 2 {
						require.Equal(t, "1", r.URL.Query().Get("X-Plex-Container-Start"))
						body = last
					}
				}
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
			}))
			require.NoError(t, err)
			items, err := client.MusicAlbums(t.Context(), "4", "Album", "A & B=1", tc.budget)
			if tc.wantKeys == nil {
				require.ErrorIs(t, err, plex.ErrResponse)
				require.Len(t, paths, 1)
				return
			}
			require.NoError(t, err)
			var keys []string
			for _, item := range items {
				keys = append(keys, item.RatingKey)
			}
			require.Equal(t, tc.wantKeys, keys)
			if tc.budget != nil {
				tracks, err := client.MusicChildren(t.Context(), "7", "track", tc.budget)
				require.NoError(t, err)
				require.Len(t, tracks, 1)
				_, err = client.MusicChildren(t.Context(), "7", "track", tc.budget)
				require.ErrorIs(t, err, plex.ErrResponse)
			}
			require.Len(t, paths, 2)
		})
	}
}
