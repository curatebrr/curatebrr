// SPDX-License-Identifier: GPL-2.0-or-later

package api_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/v2"
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/api"
	"github.com/curatebrr/curatebrr/internal/auth"
	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/musicart"
	"github.com/curatebrr/curatebrr/internal/requests"
	"github.com/curatebrr/curatebrr/internal/store"
	"github.com/curatebrr/curatebrr/internal/store/storetest"
	"github.com/curatebrr/curatebrr/internal/watch"
)

func TestPlaybackCoverFollowsSelectedLibrary(t *testing.T) {
	var art bytes.Buffer
	require.NoError(t, png.Encode(&art, image.NewRGBA(image.Rect(0, 0, 2, 2))))
	var reads atomic.Int32
	plex := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reads.Add(1)
		if r.Header.Get("X-Plex-Token") != "private-plex-key" {
			http.Error(w, "missing key", http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/plex/identity":
			_, _ = w.Write([]byte(`{"MediaContainer":{"machineIdentifier":"installation"}}`))
		case "/plex/library/metadata/7":
			_, _ = w.Write([]byte(`{"MediaContainer":{"Metadata":[{"librarySectionID":4,"ratingKey":"7","type":"track","guid":"plex://track/song","parentRatingKey":"5","parentThumb":"/library/metadata/5/thumb/17"}]}}`))
		case "/plex/library/metadata/5/thumb/17":
			_, _ = w.Write(art.Bytes())
		default:
			http.NotFound(w, r)
		}
	}))
	defer plex.Close()
	db, err := storetest.Open(t.Context(), filepath.Join(t.TempDir(), "art.db"))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	_, err = db.CreateOwner(t.Context(), "owner", "owner", "unused")
	require.NoError(t, err)
	key := sha256.Sum256([]byte("owner-key"))
	require.NoError(t, db.RotateAPIKey(t.Context(), "owner", hex.EncodeToString(key[:])))
	c, err := db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Playback: true},
		Kind: "plex", Name: "Plex", URL: plex.URL + "/plex", SelectedLibraries: []string{"4"},
		Libraries: []store.Library{{ID: "4", Type: "artist", Name: "Music"}},
	}, "private-plex-key")
	require.NoError(t, err)
	require.NoError(t, db.BeginWatchSync(t.Context(), c, "installation"))
	p := store.Play{ServerKind: "plex", ServerID: "installation", NativeID: "play", Source: "recorder", MediaType: new("track"),
		Title: new("Song & dance"), SeriesTitle: new("Band"), PlexGUID: new("plex://track/song"), NativeItemID: new("7"),
		StartedAt: "2026-12-05T10:00:00.000000000Z", EndedAt: "2026-12-05T10:03:00.000000000Z"}
	require.NoError(t, db.SaveWatchPage(t.Context(), c, p.ServerID, []store.ViewerPlay{{Viewer: store.Viewer{NativeID: "1", Name: "Alex"}, Play: p}}, nil, true))
	stream := watch.Stream{Title: p.Title, SeriesTitle: p.SeriesTitle, MediaType: p.MediaType, ArtworkTrack: &p}
	router, err := api.NewRouter(auth.New(db, false), nil, api.WithPlays(db, nil),
		api.WithStreams(fakeStreams{watch.StreamList{Items: []watch.Stream{stream}}}, nil, db),
		api.WithMusicArt(db, requests.NewMusicLookup(db, zerolog.Nop(), nil, time.Now), musicart.New(t.TempDir(), "", zerolog.Nop())), api.WithBaseURL("/music/"))
	require.NoError(t, err)
	get := func(path string, owner bool) *httptest.ResponseRecorder {
		r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil)
		if owner {
			r.Header.Set("X-API-Key", "owner-key")
		}
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		return w
	}
	var cover string
	for _, path := range []string{"/music/api/streams", "/music/api/plays"} {
		w := get(path, true)
		require.Equal(t, 200, w.Code)
		require.NotContains(t, w.Body.String(), "private-plex-key")
		var result struct {
			Items []struct {
				Poster string `json:"posterUrl"`
			} `json:"items"`
		}
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &result))
		require.Len(t, result.Items, 1)
		if cover == "" {
			cover = result.Items[0].Poster
		}
		require.Equal(t, cover, result.Items[0].Poster)
		require.Contains(t, cover, "/music/api/music-art/track/")
	}
	require.Zero(t, reads.Load())
	require.Equal(t, 401, get(cover, false).Code)
	for range 2 {
		w := get(cover, true)
		require.Equal(t, 200, w.Code)
		require.Equal(t, "image/png", w.Header().Get("Content-Type"))
		require.Equal(t, art.Bytes(), w.Body.Bytes())
	}
	require.Equal(t, int32(3), reads.Load())
	c.SelectedLibraries = nil
	_, err = db.UpdateConnection(t.Context(), c, nil)
	require.NoError(t, err)
	require.Equal(t, 404, get(cover, true).Code)
}
