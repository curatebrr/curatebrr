// SPDX-License-Identifier: GPL-2.0-or-later

package api_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/api"
	"github.com/curatebrr/curatebrr/internal/auth"
	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/requests"
	"github.com/curatebrr/curatebrr/internal/store"
	"github.com/curatebrr/curatebrr/internal/store/storetest"
)

func TestTitleWatchRoutesEachKind(t *testing.T) {
	db, err := storetest.Open(t.Context(), filepath.Join(t.TempDir(), "watch.db"))
	require.NoError(t, err)
	defer func() { require.NoError(t, db.Close()) }()
	_, err = db.CreateOwner(t.Context(), "owner", "owner", "unused")
	require.NoError(t, err)
	hash := sha256.Sum256([]byte("watch-test-key"))
	require.NoError(t, db.RotateAPIKey(t.Context(), "owner", hex.EncodeToString(hash[:])))
	c, err := db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Playback: true}, Kind: "plex", Name: "Plex", URL: "http://example.test"}, "fake")
	require.NoError(t, err)
	require.NoError(t, db.BeginWatchSync(t.Context(), c, "machine"))
	require.NoError(t, db.SaveWatchPage(t.Context(), c, "machine", []store.ViewerPlay{
		{Viewer: store.Viewer{NativeID: "1", Name: "Theo"}, Play: store.Play{ServerKind: "plex", ServerID: "machine", NativeID: "a", Source: "recorder", MediaType: new("movie"), TMDBID: new(int64(693134)), StartedAt: "2026-12-05T01:00:00.000000000Z", EndedAt: "2026-12-05T02:00:00.000000000Z"}},
		{Viewer: store.Viewer{NativeID: "1", Name: "Theo"}, Play: store.Play{ServerKind: "plex", ServerID: "machine", NativeID: "b", Source: "recorder", MediaType: new("track"), SeriesTitle: new("Radiohead"), Title: new("Reckoner"), StartedAt: "2026-12-05T03:00:00.000000000Z", EndedAt: "2026-12-05T03:04:00.000000000Z"}},
	}, nil, true))
	artists := func(_ context.Context, mbid string) (requests.ArtistTracks, error) {
		switch mbid {
		case "a74b1b7f-71a5-4011-9441-d0b5e4122711":
			return requests.ArtistTracks{Name: "Radiohead", Tracks: []requests.ArtistTrack{{Title: "Reckoner", Album: "In Rainbows"}}}, nil
		case "unreachable":
			return requests.ArtistTracks{}, errors.New("lidarr down")
		}
		return requests.ArtistTracks{}, requests.ErrArtistNotFound
	}
	fallback := chi.NewRouter()
	fallback.Get("/titles/{kind}/{id}/refresh", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTeapot) })
	router, err := api.NewRouter(auth.New(db, false), nil, api.WithTitleWatch(db, artists, zerolog.Nop()), api.WithWebUI(fallback))
	require.NoError(t, err)
	call := func(path string) *httptest.ResponseRecorder {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil)
		req.Header.Set("X-API-Key", "watch-test-key")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		return w
	}
	for _, test := range []struct {
		path string
		code int
		body string
	}{
		{"/api/titles/movie/693134/watch", 200, `"plays":1`},
		{"/api/titles/movie/693134/watch", 200, `"completed":null`},
		{"/api/titles/series/1/watch", 200, `"lastPlayedAt":null`},
		{"/api/titles/artist/a74b1b7f-71a5-4011-9441-d0b5e4122711/watch", 200, `"units":1`},
		{"/api/titles/artist/a74b1b7f-71a5-4011-9441-d0b5e4122711/watch", 200, `"album":"In Rainbows"`},
		{"/api/titles/artist/unknown/watch", 404, ""},
		{"/api/titles/artist/unreachable/watch", 502, ""},
		{"/api/titles/movie/zero/watch", 400, ""},
		{"/api/titles/movie/693134/refresh", http.StatusTeapot, ""},
	} {
		w := call(test.path)
		require.Equal(t, test.code, w.Code, test.path)
		require.Contains(t, w.Body.String(), test.body, test.path)
		require.NotContains(t, w.Body.String(), "lidarr down", "a failed read keeps its cause out of the response")
	}
}

func TestArtistTracksPlaceEachPlayOnItsAlbum(t *testing.T) {
	artist := requests.ArtistTracks{Name: "Radiohead", Tracks: []requests.ArtistTrack{
		{TrackID: "track-reckoner", RecordingID: "rec-reckoner", Title: "Reckoner", Album: "In Rainbows"},
		{TrackID: "track-idioteque", RecordingID: "rec-idioteque", Title: "Idioteque", Album: "Kid A"},
		{TrackID: "track-creep-live", RecordingID: "rec-creep-live", Title: "Creep", Album: "Live"},
		{TrackID: "track-creep", RecordingID: "rec-creep", Title: "Creep", Album: "Pablo Honey"},
		{TrackID: "track-creep-best-of", RecordingID: "rec-creep", Title: "Creep", Album: "The Best Of"},
	}}
	for _, test := range []struct {
		name        string
		mbid, title *string
		album       *string
	}{
		{"track MusicBrainz id", new("TRACK-RECKONER"), new("Anything"), new("In Rainbows")},
		{"recording MusicBrainz id", new("rec-idioteque"), nil, new("Kid A")},
		{"track id of a recording on two albums", new("track-creep-best-of"), new("Creep"), new("The Best Of")},
		{"recording on two albums is unknown", new("rec-creep"), new("Creep"), nil},
		{"title one album holds", new("plex-only"), new(" reckoner "), new("In Rainbows")},
		{"title two albums hold is unknown", nil, new("Creep"), nil},
		{"track Lidarr does not manage is unknown", nil, new("Daydreaming"), nil},
		{"no identity is unknown", nil, nil, nil},
	} {
		t.Run(test.name, func(t *testing.T) {
			require.Equal(t, test.album, artist.Album(test.mbid, test.title))
		})
	}
}

func TestArtistTracksReadLidarrsLibraryNotItsMetadataService(t *testing.T) {
	const mbid = "a74b1b7f-71a5-4011-9441-d0b5e4122711"
	for _, test := range []struct {
		name, library, albums, requested, want string
		tracks                                 int
		failed, lookup                         bool
	}{
		{name: "managed artist and its tracks", library: `[{"id":7,"foreignArtistId":"` + mbid + `","artistName":"Radiohead"}]`, albums: `[{"id":3,"title":"In Rainbows"}]`, want: "Radiohead", tracks: 1},
		{name: "plays keep showing when the album read fails", library: `[{"id":7,"foreignArtistId":"` + mbid + `","artistName":"Radiohead"}]`, albums: "503", want: "Radiohead"},
		{name: "an unmanaged artist takes the request's stored name", library: `[]`, requested: "Requested Name", want: "Requested Name"},
		{name: "Lidarr down falls back to the request's stored name", library: "503", requested: "Requested Name", want: "Requested Name"},
		{name: "Lidarr down without a request fails", library: "503", failed: true},
		{name: "an artist neither managed nor requested takes the lookup's name", library: `[]`, lookup: true, want: "Looked Up"},
	} {
		t.Run(test.name, func(t *testing.T) {
			db, err := storetest.Open(t.Context(), filepath.Join(t.TempDir(), "artist.db"))
			require.NoError(t, err)
			t.Cleanup(func() { require.NoError(t, db.Close()) })
			lidarr, err := db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Requests: true}, Kind: "lidarr", Name: "Lidarr", URL: "http://lidarr.invalid"}, "key")
			require.NoError(t, err)
			if test.requested != "" {
				_, err = db.CreateOwner(t.Context(), "owner", "owner", "unused")
				require.NoError(t, err)
				saved, err := db.BeginMusicRequest(t.Context(), store.MusicRequest{OwnerID: "owner", ConnectionID: lidarr.ID, ArtistMbid: mbid})
				require.NoError(t, err)
				saved.Artist = json.RawMessage(`{"foreignArtistId":"` + mbid + `","artistName":"` + test.requested + `"}`)
				_, err = db.SaveMusicRequest(t.Context(), saved)
				require.NoError(t, err)
			}
			answer := func(body string) *http.Response {
				if body == "503" {
					return radarrResponse(503, `{"message":"down"}`)
				}
				return radarrResponse(200, body)
			}
			service := requests.NewMusicLookup(db, zerolog.Nop(), requestTransport(func(r *http.Request) (*http.Response, error) {
				switch r.URL.Path {
				case "/api/v1/artist":
					require.Equal(t, mbid, r.URL.Query().Get("mbId"))
					return answer(test.library), nil
				case "/api/v1/album":
					return answer(test.albums), nil
				case "/api/v1/artist/lookup":
					if test.lookup {
						return answer(`[{"foreignArtistId":"` + mbid + `","artistName":"Looked Up"}]`), nil
					}
				case "/api/v1/track":
					return answer(`[{"albumId":3,"foreignTrackId":"t","foreignRecordingId":"r","title":"Reckoner"}]`), nil
				}
				t.Errorf("unexpected Lidarr read %s", r.URL.Path)
				return radarrResponse(404, `{}`), nil
			}), time.Now)
			got, err := service.ArtistTracks(t.Context(), mbid)
			if test.failed {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			require.Equal(t, test.want, got.Name)
			require.Len(t, got.Tracks, test.tracks)
		})
	}
}
