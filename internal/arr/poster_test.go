// SPDX-License-Identifier: GPL-2.0-or-later

package arr

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestRemotePoster(t *testing.T) {
	for _, tc := range []struct {
		name   string
		images []arrImage
		want   string
	}{
		{name: "no images", want: ""},
		{name: "a full-size TMDB poster is asked for at w342",
			images: []arrImage{{CoverType: "poster", RemoteURL: "https://image.tmdb.org/t/p/original/arrival.jpg"}},
			want:   "https://image.tmdb.org/t/p/w342/arrival.jpg"},
		{name: "a TVDB poster is kept as is",
			images: []arrImage{{CoverType: "poster", RemoteURL: "https://artworks.thetvdb.com/banners/posters/371980-1.jpg"}},
			want:   "https://artworks.thetvdb.com/banners/posters/371980-1.jpg"},
		{name: "fanart is not a poster",
			images: []arrImage{{CoverType: "fanart", RemoteURL: "https://image.tmdb.org/t/p/original/fan.jpg"}}},
		{name: "the arr's own MediaCover path is never kept",
			images: []arrImage{{CoverType: "poster", RemoteURL: "/MediaCover/1/poster.jpg?lastWrite=1"}}},
		{name: "an arr host carrying an API key is never kept",
			images: []arrImage{{CoverType: "poster", RemoteURL: "https://radarr.example/MediaCover/1/poster.jpg?apikey=secret"}}},
		{name: "plain http is not kept",
			images: []arrImage{{CoverType: "poster", RemoteURL: "http://image.tmdb.org/t/p/original/a.jpg"}}},
		{name: "a URL carrying credentials is not kept",
			images: []arrImage{{CoverType: "poster", RemoteURL: "https://someone@image.tmdb.org/t/p/w500/a.jpg"}}},
		{name: "the first usable poster wins",
			images: []arrImage{
				{CoverType: "poster", RemoteURL: "/MediaCover/1/poster.jpg"},
				{CoverType: "poster", RemoteURL: "https://image.tmdb.org/t/p/w500/b.jpg?lang=en"},
			},
			want: "https://image.tmdb.org/t/p/w500/b.jpg"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, remotePoster(tc.images))
		})
	}
}
