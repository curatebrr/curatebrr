// SPDX-License-Identifier: GPL-2.0-or-later

package api_test

import (
	"encoding/json/v2"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
)

func TestMusicEditionCoverage(t *testing.T) {
	var fixture struct {
		ArtistID       string `json:"artistId"`
		Artist         string `json:"artist"`
		ReleaseGroupID string `json:"releaseGroupId"`
		Title          string `json:"title"`
		Releases       []struct {
			ID     string `json:"id"`
			Tracks []struct {
				Disc        int    `json:"disc"`
				Position    int    `json:"position"`
				Title       string `json:"title"`
				RecordingID string `json:"recordingId"`
			} `json:"tracks"`
		} `json:"releases"`
	}
	data, err := os.ReadFile("testdata/musicbrainz/revolver-editions.json")
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(data, &fixture))
	uk, us := fixture.Releases[0], fixture.Releases[1]
	for _, sameEdition := range []bool{false, true} {
		layout, wantStatus := "incompatible editions stay partial", "Partially in library"
		if sameEdition {
			layout, wantStatus = "same edition combines across libraries", "In library"
		}
		t.Run(layout, func(t *testing.T) {
			artist := map[string]any{"id": 7, "foreignArtistId": fixture.ArtistID, "artistName": fixture.Artist}
			album := map[string]any{
				"id": 42, "artistId": 7, "foreignAlbumId": fixture.ReleaseGroupID, "title": fixture.Title, "artist": artist,
				"releases":   []map[string]any{{"foreignReleaseId": uk.ID, "trackCount": 14, "monitored": true}, {"foreignReleaseId": us.ID, "trackCount": 11}},
				"statistics": map[string]int{"totalTrackCount": 14},
			}
			remote := requestTransport(func(r *http.Request) (*http.Response, error) {
				require.Equal(t, "GET", r.Method, "coverage only reads upstream APIs")
				var response any
				if r.URL.Host == "lidarr.invalid" {
					require.Equal(t, "/api/v1/album/lookup", r.URL.Path)
					response = []any{album}
				} else {
					require.Equal(t, "plex.invalid", r.URL.Host)
					container := map[string]any{}
					switch r.URL.Path {
					case "/identity":
						container["machineIdentifier"] = "edition-fixture"
					case "/library/sections/1/all", "/library/sections/2/all":
						key := "11"
						if r.URL.Path == "/library/sections/2/all" {
							key = "12"
						}
						container["Metadata"] = []any{map[string]any{"ratingKey": key, "title": fixture.Artist, "type": "artist", "guid": "mbid://" + fixture.ArtistID}}
					case "/library/metadata/11/children", "/library/metadata/12/children":
						key, edition := "21", uk
						if r.URL.Path == "/library/metadata/12/children" {
							key = "22"
							if !sameEdition {
								edition = us
							}
						}
						container["Metadata"] = []any{map[string]any{"ratingKey": key, "title": fixture.Title, "type": "album", "guid": "mbid://" + edition.ID}}
					case "/library/metadata/21/children", "/library/metadata/22/children":
						edition := uk
						secondary := r.URL.Path == "/library/metadata/22/children"
						if secondary && !sameEdition {
							edition = us
						}
						tracks := []any{}
						for _, track := range edition.Tracks {
							if (track.Position == 3) != secondary {
								continue
							}
							tracks = append(tracks, map[string]any{
								"ratingKey": "track-" + strconv.Itoa(track.Position), "type": "track", "title": track.Title,
								"parentIndex": track.Disc, "index": track.Position, "guid": "mbid://" + track.RecordingID,
							})
						}
						container["Metadata"] = tracks
					default:
						t.Fatalf("unexpected Plex request %s", r.URL)
					}
					if items, ok := container["Metadata"].([]any); ok {
						container["size"], container["offset"], container["totalSize"] = len(items), 0, len(items)
					}
					response = map[string]any{"MediaContainer": container}
				}
				body, err := json.Marshal(response)
				require.NoError(t, err)
				return radarrResponse(200, string(body)), nil
			})
			f := newMovieAPI(t, remote)
			lidarr, err := f.db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Requests: true}, Kind: "lidarr", Name: "Lidarr", URL: "http://lidarr.invalid"}, "lidarr-secret")
			require.NoError(t, err)
			_, err = f.db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Requests: true},
				Kind: "plex", Name: "Plex", URL: "http://plex.invalid",
				Libraries: []store.Library{{ID: "1", Name: "UK copy", Type: "artist"}, {ID: "2", Name: "Other copy", Type: "artist"}}, SelectedLibraries: []string{"1", "2"},
			}, "plex-secret")
			require.NoError(t, err)
			term := "https://musicbrainz.org/release-group/" + fixture.ReleaseGroupID
			w := f.call("GET", "/api/requests/search?connectionId="+lidarr.ID+"&term="+url.QueryEscape(term), nil, true)
			require.Equal(t, 200, w.Code, w.Body.String())
			type hit struct {
				LibraryStatus struct {
					Status         string `json:"status"`
					CoverageScope  string `json:"coverageScope"`
					ObservedAlbums int    `json:"observedAlbums"`
					ObservedTracks int    `json:"observedTracks"`
					Servers        []struct {
						Status    string `json:"status"`
						Libraries []struct {
							Status string `json:"status"`
						} `json:"libraries"`
					} `json:"servers"`
				} `json:"libraryStatus"`
			}
			var result struct {
				Albums []hit `json:"albums"`
			}
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &result))
			require.Len(t, result.Albums, 1)
			status := result.Albums[0].LibraryStatus
			require.Equal(t, 1, status.ObservedAlbums)
			require.Equal(t, 14, status.ObservedTracks)
			require.Len(t, status.Servers, 1)
			require.Len(t, status.Servers[0].Libraries, 2)
			for _, library := range status.Servers[0].Libraries {
				require.Equal(t, "Partially in library", library.Status)
			}
			require.Equal(t, wantStatus, status.Status, "US track 3 repeats UK track 4 and cannot supply the missing UK track 3")
			require.Equal(t, wantStatus, status.Servers[0].Status)
		})
	}
}
