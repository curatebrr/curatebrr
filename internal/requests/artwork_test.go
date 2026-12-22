// SPDX-License-Identifier: GPL-2.0-or-later

package requests_test

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/requests"
	"github.com/curatebrr/curatebrr/internal/store"
	"github.com/curatebrr/curatebrr/internal/store/storetest"
)

func TestPlayingAlbumArtwork(t *testing.T) {
	const group = "6e335887-60ba-38f0-95af-fae7774336bf"
	const edition = "6b9203b6-4bd3-46ba-833e-e12745c0667d"
	const track = `{"ratingKey":"101","guid":"plex://track/101","type":"track","librarySectionID":2,"parentRatingKey":"50","parentGuid":"plex://album/50","parentThumb":"/library/metadata/50/thumb/123","grandparentThumb":"/library/metadata/1/thumb/999","title":"Reckoner","grandparentTitle":"Radiohead"}`
	var lidarrReads atomic.Int32
	for _, tc := range []struct {
		name, from, to string
		want           bool
	}{
		{"library album", "", "", true},
		{"different installation", "expected", "moved", false},
		{"key reused", "plex://track/101", "plex://track/202", false},
		{"library unselected", "ID\":2", "ID\":3", false},
		{"video library", "ID\":2", "ID\":4", false},
		{"foreign image", "/library/metadata/50/thumb/123", "https://elsewhere.invalid/cover", false},
		{"different parent", "/50/thumb", "/51/thumb", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lidarrReads.Store(0)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body string
				switch r.URL.Path {
				case "/plex/identity":
					body = `{"MediaContainer":{"machineIdentifier":"expected"}}`
				case "/plex/library/metadata/101":
					body = `{"MediaContainer":{"Metadata":[` + track + `]}}`
				case "/plex/library/metadata/50":
					body = `{"MediaContainer":{"size":1,"Metadata":[{"ratingKey":"50","type":"album","librarySectionID":"2","guid":"plex://album/50","Guid":[{"id":"mbid://` + group + `"},{"id":"mbid://` + edition + `"}]}]}}`
				default:
					lidarrReads.Add(1)
					http.NotFound(w, r)
					return
				}
				assert.Equal(t, "plex-key", r.Header.Get("X-Plex-Token"))
				_, _ = w.Write([]byte(strings.Replace(body, tc.from, tc.to, 1)))
			}))
			t.Cleanup(server.Close)
			service, connections := musicArtworkService(t, server.URL)
			src := service.ArtworkSources(t.Context(), requests.ArtworkQuery{Kind: "track", ServerID: "expected", RatingKey: "101", GUID: "plex://track/101", Track: "Reckoner", ArtistID: "artist", Artist: "Radiohead"}, connections)
			if tc.want {
				require.Equal(t, server.URL+"/plex/library/metadata/50/thumb/123", src.PlexURL)
				require.Equal(t, "plex-key", src.PlexToken)
				require.Zero(t, lidarrReads.Load())
				require.NotNil(t, src.Fallback)
				fallback := src.Fallback(t.Context())
				require.ElementsMatch(t, []string{edition, group}, fallback.PlexAlbumIDs)
				require.Empty(t, fallback.ArtistID)
			} else {
				require.Empty(t, src.PlexURL)
				require.Empty(t, src.PlexToken)
			}
			require.Empty(t, src.ArtistID)
		})
	}
}

func TestMusicArtworkSources(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body string
		switch r.URL.Path {
		case "/plex/library/sections/2/all":
			assert.NotEmpty(t, r.URL.Query().Get("title"))
			assert.Equal(t, "plex-key", r.Header.Get("X-Plex-Token"))
			switch r.URL.Query().Get("type") {
			case "8":
				body = `{"MediaContainer":{"size":3,"Metadata":[{"ratingKey":"7","type":"artist","title":"Band","guid":"mbid://artist","thumb":"/library/metadata/7/thumb/1"},{"ratingKey":"10","type":"artist","title":"Shared"},{"ratingKey":"11","type":"artist","title":"Shared"}]}}`
			case "9":
				body = `{"MediaContainer":{"size":1,"Metadata":[{"ratingKey":"8","type":"album","title":"Record","parentTitle":"Band","guid":"mbid://edition","thumb":"/library/metadata/8/thumb/2"}]}}`
			}
		case "/lidarr/api/v1/artist":
			body = `[{"id":3,"foreignArtistId":"artist","artistName":"Band","images":[{"coverType":"poster","remoteUrl":"https://assets.fanart.tv/artist.jpg?secret=1"}]}]`
		case "/lidarr/api/v1/album":
			body = `[{"id":1,"foreignAlbumId":"album","title":"Record","releases":[{"foreignReleaseId":"edition"}],"images":[{"coverType":"cover","remoteUrl":"https://images.lidarr.audio/album.jpg?secret=1"}]},{"id":2,"foreignAlbumId":"other","title":"Record"}]`
		case "/lidarr/api/v1/track":
			body = `[{"albumId":1,"title":"Song","foreignTrackId":"first"},{"albumId":2,"title":"Song","foreignTrackId":"second"}]`
		default:
			t.Errorf("unexpected artwork read %s", r.URL.Path)
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(server.Close)
	service, connections := musicArtworkService(t, server.URL)
	for _, tc := range []struct {
		name                           string
		query                          requests.ArtworkQuery
		thumb, artist, album, fallback string
	}{
		{"artist", requests.ArtworkQuery{Kind: "artist", ArtistID: "artist", Artist: "Band"}, "/7/thumb/1", "artist", "", "https://assets.fanart.tv/artist.jpg"},
		{"artist by name", requests.ArtworkQuery{Kind: "artist", Artist: "Band"}, "/7/thumb/1", "artist", "", "https://assets.fanart.tv/artist.jpg"},
		{"shared name", requests.ArtworkQuery{Kind: "artist", Artist: "Shared"}, "", "", "", ""},
		{"conflicting id", requests.ArtworkQuery{Kind: "artist", ArtistID: "other", Artist: "Band"}, "", "other", "", ""},
		{"album edition", requests.ArtworkQuery{Kind: "album", ReleaseGroupID: "album", Artist: "Band", Album: "Record"}, "/8/thumb/2", "", "album", "https://images.lidarr.audio/album.jpg"},
		{"unavailable album", requests.ArtworkQuery{Kind: "album", ReleaseGroupID: "absent", Artist: "Band", Album: "Record"}, "", "", "absent", ""},
		{"track by ID", requests.ArtworkQuery{Kind: "track", ArtistID: "artist", Artist: "Band", Track: "Song", TrackID: "first"}, "/8/thumb/2", "", "album", "https://images.lidarr.audio/album.jpg"},
		{"ambiguous recording", requests.ArtworkQuery{Kind: "track", ArtistID: "artist", Artist: "Band", Track: "Song"}, "", "", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src := service.ArtworkSources(t.Context(), tc.query, connections)
			want := ""
			if tc.thumb != "" {
				want = server.URL + "/plex/library/metadata" + tc.thumb
			}
			require.Equal(t, want, src.PlexURL)
			require.Equal(t, tc.name == "shared name", src.Ambiguous)
			require.Equal(t, tc.artist, src.ArtistID)
			require.Equal(t, tc.album, src.ReleaseGroupID)
			if src.LidarrURL == "" && src.Lidarr != nil {
				src.LidarrURL = src.Lidarr(t.Context())
			}
			require.Equal(t, tc.fallback, src.LidarrURL)
		})
	}
	tracks, err := service.ArtistTracks(t.Context(), "artist")
	require.NoError(t, err)
	require.Equal(t, new("Record"), tracks.Album(nil, new("Song")), "both releases have the same title even though the cover is ambiguous")
}

func musicArtworkService(t *testing.T, base string) (*requests.MusicLookup, []store.Connection) {
	t.Helper()
	db, err := storetest.Open(t.Context(), filepath.Join(t.TempDir(), "artwork.db"))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	_, err = db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Requests: true, Refreshes: true, Playback: true}, Kind: "plex", Name: "Music", URL: base + "/plex", Libraries: []store.Library{{ID: "2", Type: "artist"}, {ID: "3", Type: "artist"}, {ID: "4", Type: "movie"}}, SelectedLibraries: []string{"2", "4"}}, "plex-key")
	require.NoError(t, err)
	_, err = db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Requests: true, Refreshes: true}, Kind: "lidarr", Name: "Lidarr", URL: base + "/lidarr"}, "lidarr-key")
	require.NoError(t, err)
	connections, err := db.Connections(t.Context())
	require.NoError(t, err)
	return requests.NewMusicLookup(db, zerolog.Nop(), nil, time.Now), connections
}
