// SPDX-License-Identifier: GPL-2.0-or-later

package api_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestRequestMusicArtistRespectsMetadataProfile(t *testing.T) {
	for _, rule := range []string{"primary type", "secondary type", "release status", "one allowed secondary", "one allowed status", "excluded already monitored"} {
		t.Run(rule, func(t *testing.T) {
			remote := &musicRemote{t: t, releaseType: "Album", artist: musicArtist(false), otherAlbumMonitored: rule == "excluded already monitored"}
			f, c := newMusicAPI(t, remote)
			f.transport = requestTransport(func(r *http.Request) (*http.Response, error) {
				if r.Method == "GET" && strings.HasSuffix(r.URL.Path, "/api/v1/album") && r.URL.Query().Get("artistId") != "" {
					other := remote.otherAlbum()
					switch rule {
					case "primary type", "excluded already monitored":
						other["albumType"] = "EP"
					case "secondary type":
						other["secondaryTypes"] = []string{"Live"}
					case "release status":
						other["releases"] = []any{map[string]any{"status": "Bootleg"}}
					case "one allowed secondary":
						other["secondaryTypes"] = []string{"Live", "Studio"}
					case "one allowed status":
						other["releases"] = []any{map[string]any{"status": "Bootleg"}, map[string]any{"status": "Official"}}
					}
					return remote.response(200, []any{remote.album(), other})
				}
				return remote.RoundTrip(r)
			})
			f.restart()
			w := f.call("POST", "/api/requests", map[string]any{"connectionId": c.ID, "artistMbid": musicArtistID}, true)
			require.Equal(t, 200, w.Code, w.Body.String())
			require.True(t, remote.albumMonitored)
			allowed := strings.HasPrefix(rule, "one allowed")
			require.Equal(t, allowed || rule == "excluded already monitored", remote.otherAlbumMonitored)
			if allowed {
				require.Equal(t, []int{42, 43}, remote.monitored)
			} else {
				require.Equal(t, []int{42}, remote.monitored, "excluded albums must be left as they are")
			}
		})
	}
}

func TestRequestMusicWaitingDoesNotApplyToReplacementArtist(t *testing.T) {
	remote := &musicRemote{t: t, releaseType: "Album"}
	f, c := newMusicAPI(t, remote)
	id := submitWaitingMusic(t, f, c, "artistMbid", musicArtistID)
	remote.completeArtistScan()
	reads := 0
	f.transport = requestTransport(func(r *http.Request) (*http.Response, error) {
		if r.Method == "GET" && strings.HasSuffix(r.URL.Path, "/api/v1/artist") {
			reads++
			if reads == 2 {
				remote.artist = musicArtist(false)
				remote.artist["id"] = 8
			}
		}
		return remote.RoundTrip(r)
	})
	f.restart()
	runMusicTick(t, f)
	t.Logf("artist reads=%d, current artist ID=%v; updates=%v searches=%d", reads, remote.artist["id"], remote.artistUpdates, remote.artistSearches)
	assertMusicState(t, f, id, "failed", "lidarr artist changed")
	require.Empty(t, remote.artistUpdates, "request waited against artist ID 7 and must not change replacement ID 8")
}

func TestRequestMusicBackgroundCompletionNotifiesUI(t *testing.T) {
	remote := &musicRemote{t: t, releaseType: "Album", albumMissing: true}
	f, c := newMusicAPI(t, remote)
	id := submitWaitingMusic(t, f, c, "releaseGroupId", musicReleaseID)
	changes := f.db.UIChanges()
	remote.completeArtistScan()
	runMusicTick(t, f)
	assertMusicState(t, f, id, "accepted", "")
	notified := false
	select {
	case <-changes:
		notified = true
	default:
	}
	t.Logf("saved state=accepted, UIChanges notified=%v", notified)
	require.True(t, notified, "open Requests/artist panels need an SSE invalidation after background completion")
}

func TestRequestMusicWaitingAdoptsArtistIDAfterIncompleteAddResponse(t *testing.T) {
	for _, replaced := range []bool{false, true} {
		t.Run(fmt.Sprint("replaced=", replaced), func(t *testing.T) {
			remote := &musicRemote{t: t, releaseType: "Album", albumMissing: true}
			f, c := newMusicAPI(t, remote)
			failRead := false
			f.transport = requestTransport(func(r *http.Request) (*http.Response, error) {
				if r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/api/v1/album") {
					response, err := remote.RoundTrip(r)
					if err != nil {
						return response, err
					}
					require.NoError(t, response.Body.Close())
					album := remote.album()
					delete(album, "artist")
					failRead = true
					return remote.response(201, album)
				}
				if failRead && r.Method == "GET" && strings.HasSuffix(r.URL.Path, "/api/v1/artist") {
					failRead = false
					return remote.response(503, map[string]string{"message": "temporarily unavailable"})
				}
				return remote.RoundTrip(r)
			})
			f.restart()
			w := f.call("POST", "/api/requests", map[string]any{"connectionId": c.ID, "releaseGroupId": musicReleaseID}, true)
			require.Equal(t, 502, w.Code, w.Body.String())
			var receipt struct{ ID, State string }
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &receipt))
			require.Equal(t, "waiting", receipt.State)
			f.transport = remote
			f.restart()
			runMusicTick(t, f)
			remote.completeArtistScan()
			if replaced {
				remote.artist["id"] = 8
			}
			runMusicTick(t, f)
			if replaced {
				read := f.call("GET", "/api/requests/"+receipt.ID, nil, true)
				require.Equal(t, 200, read.Code, read.Body.String())
				require.NoError(t, json.Unmarshal(read.Body.Bytes(), &receipt))
				require.Equal(t, "failed", receipt.State, "the artist adopted while Lidarr's add was pending is the durable fence")
				require.Empty(t, remote.monitored)
				require.Empty(t, remote.searched)
				return
			}
			assertMusicState(t, f, receipt.ID, "accepted", "")
			require.Equal(t, []int{42}, remote.searched)
			runMusicTick(t, f)
			require.Equal(t, []int{42}, remote.searched)
		})
	}
}

func TestRequestMusicWaitingRetryKeepsArtistFence(t *testing.T) {
	for _, field := range []string{"artistMbid", "releaseGroupId"} {
		for _, readFails := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/readFails=%t", field, readFails), func(t *testing.T) {
				remote := &musicRemote{t: t, releaseType: "Album", albumMissing: true}
				f, c := newMusicAPI(t, remote)
				target := musicArtistID
				if field == "releaseGroupId" {
					target = musicReleaseID
				}
				id := submitWaitingMusic(t, f, c, field, target)
				remote.completeArtistScan()
				if readFails {
					f.transport = requestTransport(func(r *http.Request) (*http.Response, error) {
						if r.Method == "GET" && strings.HasSuffix(r.URL.Path, "/api/v1/artist") {
							return remote.response(503, map[string]string{"message": "temporarily unavailable"})
						}
						return remote.RoundTrip(r)
					})
					f.restart()
				} else {
					remote.artist["id"] = 8
				}
				w := f.call("POST", "/api/requests", map[string]any{"connectionId": c.ID, field: target}, true)
				require.Equal(t, 502, w.Code, w.Body.String())
				var receipt struct {
					State  string
					Artist struct{ ID int64 }
				}
				require.NoError(t, json.Unmarshal(w.Body.Bytes(), &receipt))
				if readFails {
					require.Equal(t, "waiting", receipt.State)
					require.Equal(t, int64(7), receipt.Artist.ID, "a failed retry must retain the artist it was waiting on")
				} else {
					require.Equal(t, "failed", receipt.State, "a replacement artist must terminate the waiting request")
				}
				remote.artist["id"] = 8
				f.transport = remote
				f.restart()
				runMusicTick(t, f)
				assertMusicState(t, f, id, "failed", "lidarr artist changed")
				require.Empty(t, remote.artistUpdates)
				require.Empty(t, remote.monitored)
				require.Empty(t, remote.searched)
				require.Zero(t, remote.artistSearches)
			})
		}
	}
}
