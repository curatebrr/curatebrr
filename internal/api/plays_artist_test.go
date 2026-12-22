// SPDX-License-Identifier: GPL-2.0-or-later

package api_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/v2"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/api"
	"github.com/curatebrr/curatebrr/internal/auth"
	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/requests"
	"github.com/curatebrr/curatebrr/internal/store"
	"github.com/curatebrr/curatebrr/internal/store/storetest"
	"github.com/curatebrr/curatebrr/internal/watch"
)

type fakeArtists struct {
	ids       map[string]string
	idsErr    error
	names     map[string]string
	nameErr   error
	nameCalls int
}

func (f *fakeArtists) ArtistIDs(context.Context) (map[string]string, error) { return f.ids, f.idsErr }
func (f *fakeArtists) ArtistTracks(_ context.Context, mbid string) (requests.ArtistTracks, error) {
	f.nameCalls++
	if f.nameErr != nil {
		return requests.ArtistTracks{}, f.nameErr
	}
	if name, ok := f.names[mbid]; ok {
		return requests.ArtistTracks{Name: name}, nil
	}
	return requests.ArtistTracks{}, requests.ErrArtistNotFound
}

type fakeStreams struct{ list watch.StreamList }

func (f fakeStreams) Streams(context.Context) (watch.StreamList, error) { return f.list, nil }

func TestPlaysArtistFilterAndLinks(t *testing.T) {
	db, err := storetest.Open(t.Context(), filepath.Join(t.TempDir(), "artist.db"))
	require.NoError(t, err)
	defer func() { require.NoError(t, db.Close()) }()
	_, err = db.CreateOwner(t.Context(), "owner", "owner", "unused")
	require.NoError(t, err)
	hash := sha256.Sum256([]byte("artist-key"))
	require.NoError(t, db.RotateAPIKey(t.Context(), "owner", hex.EncodeToString(hash[:])))
	c, err := db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Playback: true}, Kind: "silo", Name: "Silo", URL: "http://example.test"}, "fake")
	require.NoError(t, err)
	require.NoError(t, db.BeginWatchSync(t.Context(), c, "server"))
	play := func(i int, mediaType, title, artist string) store.ViewerPlay {
		p := store.Play{ServerKind: "silo", ServerID: "server", NativeID: strconv.Itoa(i), Source: "silo", MediaType: new(mediaType), Title: new(title), StartedAt: "2026-12-05T01:00:00.000000000Z", EndedAt: "2026-12-05T0" + strconv.Itoa(i) + ":00:00.000000000Z"}
		if artist != "" {
			p.SeriesTitle = new(artist)
		}
		return store.ViewerPlay{Viewer: store.Viewer{NativeID: "u/p", Name: "Mara"}, Play: p}
	}
	require.NoError(t, db.SaveWatchPage(t.Context(), c, "server", []store.ViewerPlay{
		play(1, "track", "Reckoner", "Radiohead"),
		play(2, "track", "Nude", "RADIOHEAD"),
		play(3, "track", "Mama", "Genesis"),
		play(4, "episode", "Radiohead documentary", "Radiohead"),
		play(5, "track", "Untitled", ""),
	}, nil, true))
	const mbid = "a74b1b7f-71a5-4011-9441-d0b5e4122711"
	type page struct {
		Items []struct {
			Title    *string `json:"title"`
			ArtistID *string `json:"artistId"`
		} `json:"items"`
		Total *int `json:"total"`
	}
	for _, tc := range []struct {
		name      string
		artists   *fakeArtists
		query     string
		status    int
		titles    []string
		links     map[string]string
		nameCalls int
	}{
		{
			name:    "artist from the shared Lidarr names, case-insensitive, tracks only",
			artists: &fakeArtists{ids: map[string]string{"radiohead": mbid}},
			query:   "?title=artist:" + mbid, status: 200, titles: []string{"Nude", "Reckoner"},
			links: map[string]string{"Nude": mbid, "Reckoner": mbid},
		},
		{
			name:    "artist Lidarr knows but the shared names leave out",
			artists: &fakeArtists{ids: map[string]string{}, names: map[string]string{"genesis-band": "Genesis"}},
			query:   "?title=artist:genesis-band", status: 200, titles: []string{"Mama"}, links: map[string]string{}, nameCalls: 1,
		},
		{name: "unknown artist", artists: &fakeArtists{ids: map[string]string{}}, query: "?title=artist:nobody", status: 404, nameCalls: 1},
		{name: "Lidarr fails", artists: &fakeArtists{idsErr: errors.New("down"), nameErr: errors.New("down")}, query: "?title=artist:" + mbid, status: 502, nameCalls: 1},
		{name: "no Lidarr at all", query: "?title=artist:" + mbid, status: 404},
		{
			name:    "tracks link only to a known artist; videos never link",
			artists: &fakeArtists{ids: map[string]string{"radiohead": mbid}},
			query:   "", status: 200, titles: []string{"Untitled", "Radiohead documentary", "Mama", "Nude", "Reckoner"},
			links: map[string]string{"Nude": mbid, "Reckoner": mbid},
		},
		{
			name:    "Lidarr unavailable leaves every track unlinked",
			artists: &fakeArtists{idsErr: errors.New("down")},
			query:   "", status: 200, titles: []string{"Untitled", "Radiohead documentary", "Mama", "Nude", "Reckoner"}, links: map[string]string{},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var artists api.Artists
			if tc.artists != nil {
				artists = tc.artists
			}
			router, err := api.NewRouter(auth.New(db, false), nil, api.WithPlays(db, artists))
			require.NoError(t, err)
			req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/plays"+tc.query, nil)
			req.Header.Set("X-API-Key", "artist-key")
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)
			require.Equal(t, tc.status, w.Code, w.Body.String())
			if tc.artists != nil {
				require.Equal(t, tc.nameCalls, tc.artists.nameCalls)
			}
			if tc.status != 200 {
				return
			}
			var got page
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &got))
			titles, links := []string{}, map[string]string{}
			for _, item := range got.Items {
				titles = append(titles, *item.Title)
				if item.ArtistID != nil {
					links[*item.Title] = *item.ArtistID
				}
			}
			require.Equal(t, tc.titles, titles)
			require.Equal(t, tc.links, links)
			require.Equal(t, len(tc.titles), *got.Total)
		})
	}

	router, err := api.NewRouter(auth.New(db, false), nil, api.WithStreams(fakeStreams{watch.StreamList{
		Items: []watch.Stream{
			{ID: "silo:1:a", MediaType: new("track"), Title: new("Reckoner"), SeriesTitle: new("radiohead")},
			{ID: "silo:1:b", MediaType: new("episode"), Title: new("Pilot"), SeriesTitle: new("Radiohead")},
		},
		Servers: []watch.StreamServer{},
		Count:   new(2),
	}}, &fakeArtists{ids: map[string]string{"radiohead": mbid}}, db))
	require.NoError(t, err)
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/streams", nil)
	req.Header.Set("X-API-Key", "artist-key")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	require.Equal(t, 200, w.Code)
	var streams struct {
		Items []struct {
			ID       string  `json:"id"`
			ArtistID *string `json:"artistId"`
		} `json:"items"`
		Count *int `json:"count"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &streams))
	require.Equal(t, 2, *streams.Count)
	require.Equal(t, mbid, *streams.Items[0].ArtistID)
	require.Nil(t, streams.Items[1].ArtistID)
}
