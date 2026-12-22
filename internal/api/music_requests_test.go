// SPDX-License-Identifier: GPL-2.0-or-later

package api_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
)

const musicArtistID = "11111111-1111-4111-8111-111111111111"
const musicReleaseID = "22222222-2222-4222-8222-222222222222"
const musicOtherReleaseID = "33333333-3333-4333-8333-333333333333"

type musicRemote struct {
	t                                                    *testing.T
	artist                                               map[string]any
	storedAddOptions                                     map[string]any
	scanPending, otherAlbumMonitored                     bool
	scanBeforeResponse                                   bool
	releaseType                                          string
	noLookup, excluded, rejected                         bool
	albumMissing, albumMonitored                         bool
	failMonitorOnce, failSearchOnce, loseAddOnce         bool
	interruptAfterMonitorOnce, interruptBeforeSearchOnce bool
	monitored, searched                                  []int
	artistSearches                                       int
	artistAdds, albumAdds, artistUpdates                 []map[string]any
	mbStarts                                             []time.Time
	mbFailure                                            string
	mbCreditless                                         bool
	releaseStatus                                        string
}

func (f *musicRemote) response(status int, body any) (*http.Response, error) {
	data, err := json.Marshal(body)
	require.NoError(f.t, err)
	return radarrResponse(status, string(data)), nil
}
func (f *musicRemote) album() map[string]any {
	artist := f.artist
	if artist == nil {
		artist = map[string]any{"foreignArtistId": musicArtistID, "artistName": "Example"}
	}
	status := f.releaseStatus
	if status == "" {
		status = "Official"
	}
	return map[string]any{"id": 42, "artistId": 7, "foreignAlbumId": musicReleaseID, "title": "Target", "albumType": f.releaseType, "monitored": f.albumMonitored, "secondaryTypes": []string{}, "releases": []any{map[string]any{"status": status}}, "artist": artist}
}
func (f *musicRemote) otherAlbum() map[string]any {
	album := f.album()
	album["id"], album["foreignAlbumId"], album["title"] = 43, musicOtherReleaseID, "Other"
	album["monitored"] = f.otherAlbumMonitored
	return album
}
func (f *musicRemote) RoundTrip(r *http.Request) (*http.Response, error) {
	f.t.Helper()
	if r.URL.Host == "musicbrainz.org" {
		require.Empty(f.t, r.Header.Get("X-Api-Key"))
		require.Contains(f.t, r.Header.Get("User-Agent"), "curatebrr/")
		require.Contains(f.t, r.Header.Get("User-Agent"), "https://github.com/curatebrr/curatebrr")
		f.mbStarts = append(f.mbStarts, musicBrainzClock.Now())
		switch f.mbFailure {
		case "error":
			return nil, errors.New("MusicBrainz disconnected")
		case "503":
			return f.response(503, map[string]string{"error": "unavailable"})
		}
		group := map[string]any{"id": musicReleaseID, "title": "Target", "primary-type": f.releaseType, "secondary-types": []string{}, "first-release-date": "2026-11-14", "artist-credit": []any{map[string]any{"artist": map[string]any{"id": musicArtistID, "name": "Example"}}}}
		if strings.Contains(r.URL.Path, "/release/") {
			credits := group["artist-credit"]
			delete(group, "artist-credit")
			return f.response(200, map[string]any{"id": "44444444-4444-4444-8444-444444444444", "release-group": group, "artist-credit": credits})
		}
		if strings.Contains(r.URL.Path, "/release-group/") {
			return f.response(200, group)
		}
		groups := []any{group}
		if f.mbCreditless {
			groups = append([]any{map[string]any{"id": "33333333-3333-4333-8333-333333333333", "title": "No credits", "primary-type": "Album", "artist-credit": []any{}}}, groups...)
		}
		return f.response(200, map[string]any{"release-groups": groups})
	}
	require.Equal(f.t, "lidarr.invalid", r.URL.Host)
	require.Equal(f.t, "music-secret", r.Header.Get("X-Api-Key"))
	endpoint := strings.TrimPrefix(r.URL.Path, "/base")
	switch {
	case r.Method == "GET" && endpoint == "/api/v1/artist/lookup":
		if strings.HasPrefix(r.URL.Query().Get("term"), "lidarr:") && r.URL.Query().Get("term") != "lidarr:"+musicArtistID {
			return f.response(200, []any{})
		}
		return f.response(200, []any{map[string]any{"foreignArtistId": musicArtistID, "artistName": "Example"}})
	case r.Method == "GET" && endpoint == "/api/v1/album/lookup":
		if r.URL.Query().Get("term") == "lidarr:"+musicArtistID {
			return f.response(200, []any{})
		}
		if f.noLookup {
			return f.response(200, []any{})
		}
		term := r.URL.Query().Get("term")
		if term == "lidarr:"+musicOtherReleaseID {
			return f.response(200, []any{f.otherAlbum()})
		}
		if term != "Target" {
			require.Equal(f.t, "lidarr:"+musicReleaseID, term)
		}
		return f.response(200, []any{f.album()})
	case r.Method == "GET" && endpoint == "/api/v1/artist":
		// Lidarr accepts mbId, and returns all artists for an unknown filter.
		if r.URL.Query().Get("mbId") != musicArtistID {
			return f.response(200, []any{map[string]any{"id": 88, "foreignArtistId": "88888888-8888-4888-8888-888888888888", "artistName": "Unrelated"}})
		}
		if f.artist == nil {
			return f.response(200, []any{})
		}
		return f.response(200, []any{f.artist})
	case r.Method == "GET" && endpoint == fmt.Sprint("/api/v1/artist/", f.artist["id"]):
		return f.response(200, f.artist)
	case r.Method == "GET" && endpoint == "/api/v1/album":
		if f.albumMissing {
			return f.response(200, []any{})
		}
		if r.URL.Query().Get("artistId") != "" {
			return f.response(200, []any{f.album(), f.otherAlbum()})
		}
		if r.URL.Query().Get("foreignAlbumId") == musicOtherReleaseID {
			return f.response(200, []any{f.otherAlbum()})
		}
		return f.response(200, []any{f.album()})
	case r.Method == "GET" && endpoint == "/api/v1/rootfolder":
		return f.response(200, []any{map[string]any{"id": 3, "path": "/old", "defaultQualityProfileId": 9, "defaultMetadataProfileId": 3, "defaultMonitorOption": "future", "defaultNewItemMonitorOption": "all"}, map[string]any{"id": 1, "path": "/music", "defaultQualityProfileId": 4, "defaultMetadataProfileId": 3, "defaultMonitorOption": "future", "defaultNewItemMonitorOption": "new"}, map[string]any{"id": 2, "path": "/other", "defaultQualityProfileId": 4, "defaultMetadataProfileId": 3, "defaultMonitorOption": "future", "defaultNewItemMonitorOption": "new"}})
	case r.Method == "GET" && endpoint == "/api/v1/qualityprofile":
		return f.response(200, []any{map[string]any{"id": 4, "name": "Lossless"}})
	case r.Method == "GET" && endpoint == "/api/v1/metadataprofile":
		return f.response(200, []any{map[string]any{"id": 3, "name": "Studio only", "primaryAlbumTypes": []any{map[string]any{"albumType": map[string]any{"id": 1, "name": f.releaseType}, "allowed": !f.excluded}}, "secondaryAlbumTypes": []any{map[string]any{"albumType": map[string]any{"id": 0, "name": "Studio"}, "allowed": true}}, "releaseStatuses": []any{map[string]any{"releaseStatus": map[string]any{"id": 1, "name": "Official"}, "allowed": true}}}})
	case r.Method == "POST" && endpoint == "/api/v1/artist":
		body := map[string]any{}
		require.NoError(f.t, json.NewDecoder(r.Body).Decode(&body))
		f.artistAdds = append(f.artistAdds, body)
		if f.rejected {
			return f.response(400, []any{map[string]any{"errorMessage": "Root folder unavailable"}})
		}
		body["id"] = 7
		body["path"] = "/music/Example"
		f.artist = maps.Clone(body)
		f.storedAddOptions, _ = body["addOptions"].(map[string]any)
		f.scanPending = true
		f.albumMonitored = body["monitorNewItems"] == "all"
		f.otherAlbumMonitored = f.albumMonitored
		return f.response(201, body)
	case r.Method == "PUT" && endpoint == fmt.Sprint("/api/v1/artist/", f.artist["id"]):
		body := map[string]any{}
		require.NoError(f.t, json.NewDecoder(r.Body).Decode(&body))
		f.artistUpdates = append(f.artistUpdates, body)
		// ArtistService.UpdateArtist retains the stored add options.
		if f.storedAddOptions != nil {
			body["addOptions"] = f.storedAddOptions
		}
		f.artist = body
		if f.interruptAfterMonitorOnce {
			f.interruptAfterMonitorOnce = false
			panic("simulated process interruption after monitoring")
		}
		return f.response(202, body)
	case r.Method == "POST" && endpoint == "/api/v1/album":
		body := map[string]any{}
		require.NoError(f.t, json.NewDecoder(r.Body).Decode(&body))
		f.albumAdds = append(f.albumAdds, body)
		if f.rejected {
			return f.response(400, []any{map[string]any{"errorMessage": "Root folder unavailable"}})
		}
		if f.artist == nil {
			f.artist = maps.Clone(body["artist"].(map[string]any))
			f.artist["id"] = 7
			f.artist["path"] = "/music/Example"
			f.artist["unchangedExtension"] = "keep"
			f.storedAddOptions, _ = f.artist["addOptions"].(map[string]any)
			f.scanPending = true
			f.otherAlbumMonitored = f.artist["monitorNewItems"] == "all"
			// Lidarr AddArtistService.SetPropertiesAndValidate coerces this
			// artist flag even when the native album-add payload sends true.
			if options, ok := f.artist["addOptions"].(map[string]any); ok && options["monitor"] == "none" {
				f.artist["monitored"] = false
			}
		}
		f.albumMissing = false
		f.albumMonitored, _ = body["monitored"].(bool)
		if f.scanBeforeResponse {
			f.completeArtistScan()
		}
		if f.loseAddOnce {
			f.loseAddOnce = false
			return nil, errors.New("lost album add response")
		}
		return f.response(201, f.album())
	case r.Method == "PUT" && endpoint == "/api/v1/album/monitor":
		if f.failMonitorOnce {
			f.failMonitorOnce = false
			return f.response(503, map[string]string{"message": "temporarily unavailable"})
		}
		var body struct {
			AlbumIDs  []int `json:"albumIds"`
			Monitored bool  `json:"monitored"`
		}
		require.NoError(f.t, json.NewDecoder(r.Body).Decode(&body))
		require.True(f.t, body.Monitored)
		f.monitored = append(f.monitored, body.AlbumIDs...)
		for _, id := range body.AlbumIDs {
			switch id {
			case 42:
				f.albumMonitored = true
			case 43:
				f.otherAlbumMonitored = true
			default:
				f.t.Fatalf("unexpected album monitor ID %d", id)
			}
		}
		if f.interruptAfterMonitorOnce {
			f.interruptAfterMonitorOnce = false
			panic("simulated process interruption after monitoring")
		}
		return f.response(202, []any{f.album()})
	case r.Method == "POST" && endpoint == "/api/v1/command":
		if f.interruptBeforeSearchOnce {
			f.interruptBeforeSearchOnce = false
			panic("simulated process interruption before searching")
		}
		if f.failSearchOnce {
			f.failSearchOnce = false
			return f.response(503, map[string]string{"message": "temporarily unavailable"})
		}
		var body struct {
			Name     string `json:"name"`
			AlbumIDs []int  `json:"albumIds"`
			ArtistID int    `json:"artistId"`
		}
		require.NoError(f.t, json.NewDecoder(r.Body).Decode(&body))
		require.Contains(f.t, []string{"AlbumSearch", "MissingAlbumSearch"}, body.Name)
		if body.Name == "AlbumSearch" {
			f.searched = append(f.searched, body.AlbumIDs...)
		} else {
			require.Equal(f.t, fmt.Sprint(f.artist["id"]), strconv.Itoa(body.ArtistID))
			f.artistSearches++
		}
		return f.response(201, map[string]any{"id": 99})
	default:
		f.t.Fatalf("unexpected outbound request %s %s", r.Method, r.URL)
		return nil, nil
	}
}

// Lidarr applies add options once after its first scan, then clears them.
func (f *musicRemote) completeArtistScan() {
	if !f.scanPending {
		return
	}
	f.scanPending = false
	albums, _ := f.storedAddOptions["albumsToMonitor"].([]any)
	switch {
	case len(albums) > 0:
		f.albumMonitored = slices.Contains(albums, any(musicReleaseID))
		f.otherAlbumMonitored = slices.Contains(albums, any(musicOtherReleaseID))
	case f.storedAddOptions["monitor"] == "none", f.storedAddOptions["monitor"] == "existing": // The fake's albums have no files.
		f.albumMonitored, f.otherAlbumMonitored = false, false
	case f.storedAddOptions["monitor"] == "all":
		f.albumMonitored, f.otherAlbumMonitored = true, true
	}
	delete(f.artist, "addOptions")
	f.storedAddOptions = nil
}

func TestRequestMusicOverlappingScopesSurviveReplay(t *testing.T) {
	for _, requestArtist := range []bool{false, true} {
		t.Run(fmt.Sprint("artist=", requestArtist), func(t *testing.T) {
			remote := &musicRemote{t: t, releaseType: "Album", albumMissing: true}
			f, c := newMusicAPI(t, remote)
			first := submitWaitingMusic(t, f, c, "releaseGroupId", musicReleaseID)
			f.restart()
			second := submitWaitingMusic(t, f, c, "releaseGroupId", musicOtherReleaseID)
			ids := []string{first, second}
			if requestArtist {
				ids = append(ids, submitWaitingMusic(t, f, c, "artistMbid", musicArtistID))
			}
			require.Empty(t, remote.monitored)
			require.Empty(t, remote.searched)
			require.Empty(t, remote.artistUpdates)
			remote.completeArtistScan()
			runMusicTick(t, f)
			require.True(t, remote.albumMonitored)
			require.True(t, remote.otherAlbumMonitored)
			wantNew := "none"
			if requestArtist {
				wantNew = "all"
			}
			require.Equal(t, wantNew, remote.artist["monitorNewItems"])
			for _, id := range ids {
				assertMusicState(t, f, id, "accepted", "")
			}
			monitored, searched := slices.Clone(remote.monitored), slices.Clone(remote.searched)
			runMusicTick(t, f)
			require.Equal(t, monitored, remote.monitored)
			require.Equal(t, searched, remote.searched)
		})
	}
}

func TestRequestMusicArtist(t *testing.T) {
	for _, row := range []struct {
		name                                            string
		existing, monitored, rejected, repeat, override bool
		noDefaults                                      bool
		repeatAction                                    string
		repeatReject                                    bool
	}{
		{name: "absent artist monitors all current and future releases"},
		{name: "existing unmonitored artist", existing: true},
		{name: "existing unmonitored artist without saved defaults", existing: true, noDefaults: true},
		{name: "already monitored artist", existing: true, monitored: true},
		{name: "repeated action after restart", repeat: true},
		{name: "upstream rejection", rejected: true},
		{name: "request overrides retain defaults", override: true},
		{name: "request restores unmonitored artist", repeat: true, repeatAction: "unmonitor"},
		{name: "request restores removed artist", repeat: true, repeatAction: "delete"},
		{name: "rejected artist re-add has no stale link", repeat: true, repeatAction: "delete", repeatReject: true},
		{name: "interrupted artist re-monitor resumes search", repeat: true, repeatAction: "interrupted"},
	} {
		t.Run(row.name, func(t *testing.T) {
			remote := &musicRemote{t: t, releaseType: "Album", rejected: row.rejected}
			if row.existing {
				remote.artist = musicArtist(row.monitored)
			}
			f, c := newMusicAPI(t, remote)
			if row.noDefaults {
				require.NoError(t, f.db.SaveMusicDefaults(t.Context(), c.ID, store.RequestDefaults{}))
			}
			input := map[string]any{"connectionId": c.ID, "artistMbid": musicArtistID}
			wantQuality, wantRoot := 4, "/music"
			if row.override {
				input["qualityProfileId"], input["rootFolderPath"] = 8, "/other"
				wantQuality, wantRoot = 8, "/other"
			}
			w := f.call("POST", "/api/requests", input, true)
			if row.rejected {
				require.Equal(t, 422, w.Code, w.Body.String())
				return
			}
			require.Contains(t, []int{200, 201}, w.Code, w.Body.String())
			if !row.existing {
				remote.completeArtistScan()
				runMusicTick(t, f)
			}
			switch {
			case !row.existing:
				require.Len(t, remote.artistAdds, 1)
				added := remote.artistAdds[0]
				require.EqualValues(t, wantQuality, added["qualityProfileId"])
				require.EqualValues(t, 3, added["metadataProfileId"])
				require.Equal(t, wantRoot, added["rootFolderPath"])
				require.Equal(t, "all", added["monitorNewItems"])
				options := added["addOptions"].(map[string]any)
				require.Equal(t, "all", options["monitor"])
				require.Equal(t, false, options["searchForMissingAlbums"])
			case row.existing:
				require.Len(t, remote.artistUpdates, 1)
				updated := remote.artistUpdates[0]
				require.Equal(t, true, updated["monitored"])
				require.Equal(t, "all", updated["monitorNewItems"])
				require.Equal(t, "/old/Example", updated["path"])
				require.EqualValues(t, 9, updated["qualityProfileId"])
				require.EqualValues(t, 3, updated["metadataProfileId"])
				require.Equal(t, "keep", updated["unchangedExtension"])
			}
			require.Equal(t, []int{42, 43}, remote.monitored, "artist action monitors every profile-allowed album Lidarr lists")
			require.Equal(t, 1, remote.artistSearches)
			if row.repeat {
				f.restart()
				if row.repeatAction == "interrupted" {
					remote.artist["monitored"] = false
					remote.interruptAfterMonitorOnce = true
					interrupted := f.call("POST", "/api/requests", input, true)
					require.Equal(t, 500, interrupted.Code)
					f.restart()
				}
				if row.repeatAction == "unmonitor" {
					remote.artist["monitored"] = false
				}
				if row.repeatAction == "delete" {
					remote.artist = nil
				}
				remote.rejected = row.repeatReject
				again := f.call("POST", "/api/requests", input, true)
				if row.repeatReject {
					require.Equal(t, 422, again.Code, again.Body.String())
					var current struct {
						Artist struct {
							ID  int
							URL string `json:"arrUrl"`
						}
					}
					require.NoError(t, json.Unmarshal(again.Body.Bytes(), &current))
					require.Zero(t, current.Artist.ID)
					require.Empty(t, current.Artist.URL)
					return
				}
				if row.repeatAction == "delete" {
					require.Equal(t, 201, again.Code, again.Body.String())
					require.Len(t, remote.artistAdds, 2)
				} else {
					require.Equal(t, 200, again.Code, again.Body.String())
					require.Len(t, remote.artistAdds, 1)
				}
				require.Equal(t, true, remote.artist["monitored"])
				if row.repeatAction == "interrupted" {
					require.Equal(t, 2, remote.artistSearches)
				}
			}
			if row.override {
				assertMusicDefaults(t, f, c.ID)
			}
		})
	}
}

func musicArtist(monitored bool) map[string]any {
	return map[string]any{"id": 7, "foreignArtistId": musicArtistID, "artistName": "Example", "metadataProfileId": 3, "qualityProfileId": 9, "path": "/old/Example", "rootFolderPath": "/old", "monitored": monitored, "monitorNewItems": "none", "unchangedExtension": "keep"}
}
func newMusicAPI(t *testing.T, remote *musicRemote) (*movieAPI, store.Connection) {
	t.Helper()
	f := newMovieAPI(t, remote)
	c, err := f.db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Requests: true}, Kind: "lidarr", Name: "Music", URL: "http://lidarr.invalid/base"}, "music-secret")
	require.NoError(t, err)
	w := f.call("PUT", "/api/requests/defaults?connectionId="+c.ID, map[string]any{"qualityProfileId": 4, "rootFolderPath": "/music"}, true)
	require.Equal(t, 200, w.Code, w.Body.String())
	return f, c
}

func TestSearchMusic(t *testing.T) {
	for _, row := range []struct {
		name, failure, input string
		lidarrFailure        string
		creditless           bool
	}{
		{name: "fallback succeeds"},
		{name: "main artist lookup failure returns 502", lidarrFailure: "/base/api/v1/artist/lookup"},
		{name: "main album lookup failure returns 502", lidarrFailure: "/base/api/v1/album/lookup"},
		{name: "fallback skips group without artist credits", creditless: true},
		{name: "pasted bare artist MBID", input: musicArtistID},
		{name: "pasted bare release group MBID", input: musicReleaseID},
		{name: "fallback connection error preserves Lidarr artists", failure: "error"},
		{name: "fallback server error preserves Lidarr artists", failure: "503"},
	} {
		t.Run(row.name, func(t *testing.T) {
			remote := &musicRemote{t: t, releaseType: "Album", noLookup: true, mbFailure: row.failure, mbCreditless: row.creditless}
			f, c := newMusicAPI(t, remote)
			if row.lidarrFailure != "" {
				f.transport = requestTransport(func(r *http.Request) (*http.Response, error) {
					if r.URL.Path == row.lidarrFailure {
						return radarrResponse(503, `{"message":"Lidarr unavailable music-secret"}`), nil
					}
					return remote.RoundTrip(r)
				})
				f.restart()
			}
			term := "Target"
			if row.input != "" {
				term = row.input
				remote.noLookup = false
			}
			w := f.call("GET", "/api/requests/search?connectionId="+c.ID+"&term="+url.QueryEscape(term), nil, true)
			if row.lidarrFailure != "" {
				require.Equal(t, 502, w.Code, w.Body.String())
				require.NotContains(t, w.Body.String(), "music-secret")
				require.Empty(t, remote.mbStarts)
				return
			}
			require.Equal(t, 200, w.Code, w.Body.String())
			var result struct {
				Artists []struct {
					ID string `json:"foreignArtistId"`
				}
				Albums []struct {
					ID string `json:"foreignAlbumId"`
				}
				MusicBrainz *struct {
					Available bool
					Problem   string
				}
			}
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &result))
			if row.input != "" {
				require.Nil(t, result.MusicBrainz)
				if row.input == musicArtistID {
					require.Len(t, result.Artists, 1)
					require.Equal(t, musicArtistID, result.Artists[0].ID)
					require.Empty(t, result.Albums)
				} else {
					require.Empty(t, result.Artists)
					require.Len(t, result.Albums, 1)
					require.Equal(t, musicReleaseID, result.Albums[0].ID)
				}
				return
			}
			require.Len(t, result.Artists, 1)
			require.Equal(t, musicArtistID, result.Artists[0].ID)
			require.NotNil(t, result.MusicBrainz)
			require.Equal(t, row.failure == "", result.MusicBrainz.Available)
			if row.failure == "" {
				require.Len(t, result.Albums, 1)
				require.Equal(t, musicReleaseID, result.Albums[0].ID)
			} else {
				require.Empty(t, result.Albums)
				require.NotEmpty(t, result.MusicBrainz.Problem)
			}
		})
	}
}

func TestRequestMusicRelease(t *testing.T) {
	for _, row := range []struct {
		name, kind, input                                                                       string
		existing, noLookup, excluded, rejected, repeat, override, missingAlbum, artistMonitored bool
		repeatAction, retry                                                                     string
		repeatReject                                                                            bool
		repeatExcluded                                                                          bool
		earlyScan                                                                               bool
		releaseStatus                                                                           string
		lookupFailure                                                                           bool
	}{
		{name: "new artist requested release remains monitored after add options replay", kind: "Album"},
		{name: "new artist replay before album response", kind: "Album", earlyScan: true},
		{name: "release by MBID", kind: "Album", existing: true},
		{name: "Bootleg status does not refuse allowed release type", kind: "Album", releaseStatus: "Bootleg"},
		{name: "MusicBrainz fallback", kind: "Single", input: "Target", noLookup: true},
		{name: "pasted release group URL", kind: "EP", input: "https://musicbrainz.org/release-group/" + musicReleaseID},
		{name: "MusicBrainz ID fallback", kind: "EP", noLookup: true},
		{name: "excluded release type", kind: "Single", excluded: true},
		{name: "existing profile excludes EP", kind: "EP", existing: true, excluded: true},
		{name: "upstream rejection", kind: "Album", rejected: true},
		{name: "release lookup failure retains required artistMbid", kind: "Album", lookupFailure: true},
		{name: "repeat after restart", kind: "Album", existing: true, repeat: true},
		{name: "existing monitored artist retains unrelated monitoring", kind: "Album", existing: true, missingAlbum: true, artistMonitored: true},
		{name: "pasted release URL resolves group", kind: "Album", input: "https://musicbrainz.org/release/44444444-4444-4444-8444-444444444444"},
		{name: "per request overrides retain defaults", kind: "Album", override: true},
		{name: "repeat restores unmonitored release", kind: "Album", existing: true, repeat: true, repeatAction: "unmonitor"},
		{name: "repeat restores removed release", kind: "Album", existing: true, repeat: true, repeatAction: "delete"},
		{name: "monitor failure retry", kind: "Album", retry: "monitor", existing: true},
		{name: "search failure retry", kind: "Album", retry: "search", existing: true},
		{name: "lost add response reconciles", kind: "Album", retry: "lostAdd"},
		{name: "lost album add never enables a pre-existing unmonitored artist", kind: "Album", existing: true, missingAlbum: true, retry: "lostAdd"},
		{name: "rejected release re-add has no stale link", kind: "Album", existing: true, repeat: true, repeatAction: "delete", repeatReject: true},
		{name: "profile refusal after removal has no stale link", kind: "Album", existing: true, repeat: true, repeatAction: "delete", repeatExcluded: true},
		{name: "interrupted release re-monitor resumes search", kind: "Album", existing: true, repeat: true, repeatAction: "interrupted monitor"},
		{name: "interrupted release re-search resumes", kind: "Album", existing: true, repeat: true, repeatAction: "interrupted search"},
	} {
		t.Run(row.name, func(t *testing.T) {
			remote := &musicRemote{t: t, releaseType: row.kind, releaseStatus: row.releaseStatus, noLookup: row.noLookup, excluded: row.excluded, rejected: row.rejected, albumMissing: !row.existing || row.missingAlbum, failMonitorOnce: row.retry == "monitor", failSearchOnce: row.retry == "search", loseAddOnce: row.retry == "lostAdd", scanBeforeResponse: row.earlyScan}
			if row.existing {
				remote.artist = musicArtist(row.artistMonitored)
				remote.otherAlbumMonitored = row.artistMonitored
			}
			f, c := newMusicAPI(t, remote)
			if row.lookupFailure {
				f.transport = requestTransport(func(r *http.Request) (*http.Response, error) {
					if r.URL.Path == "/base/api/v1/album/lookup" {
						return radarrResponse(503, `{"message":"Lidarr unavailable"}`), nil
					}
					return remote.RoundTrip(r)
				})
				f.restart()
			}
			releaseID := musicReleaseID
			if row.input != "" {
				search := f.call("GET", "/api/requests/search?connectionId="+c.ID+"&term="+url.QueryEscape(row.input), nil, true)
				require.Equal(t, 200, search.Code, search.Body.String())
				var hits struct {
					Albums []struct {
						ID     string `json:"foreignAlbumId"`
						Source string `json:"source"`
						Type   string `json:"albumType"`
					}
				}
				require.NoError(t, json.Unmarshal(search.Body.Bytes(), &hits))
				require.Len(t, hits.Albums, 1)
				releaseID = hits.Albums[0].ID
				require.Equal(t, musicReleaseID, releaseID)
				require.Equal(t, row.kind, hits.Albums[0].Type)
				if row.noLookup {
					require.Equal(t, "musicbrainz", hits.Albums[0].Source)
				}
			}
			input := map[string]any{"connectionId": c.ID, "releaseGroupId": releaseID}
			wantQuality, wantRoot := 4, "/music"
			if row.override {
				input["qualityProfileId"], input["rootFolderPath"] = 8, "/other"
				wantQuality, wantRoot = 8, "/other"
			}
			w := f.call("POST", "/api/requests", input, true)
			var receipt map[string]json.RawMessage
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &receipt))
			require.Contains(t, receipt, "artistMbid")
			var artistMbid string
			require.NoError(t, json.Unmarshal(receipt["artistMbid"], &artistMbid))
			if row.lookupFailure {
				require.Equal(t, 502, w.Code, w.Body.String())
				require.Empty(t, artistMbid)
				var failed struct{ ID, State string }
				require.NoError(t, json.Unmarshal(w.Body.Bytes(), &failed))
				require.Equal(t, "failed", failed.State)
				f.restart()
				read := f.call("GET", "/api/requests/"+failed.ID, nil, true)
				require.Equal(t, 200, read.Code, read.Body.String())
				require.NoError(t, json.Unmarshal(read.Body.Bytes(), &receipt))
				require.Contains(t, receipt, "artistMbid")
				require.NoError(t, json.Unmarshal(receipt["artistMbid"], &artistMbid))
				require.Empty(t, artistMbid)
				require.NoError(t, json.Unmarshal(read.Body.Bytes(), &failed))
				require.Equal(t, "failed", failed.State)
				require.Empty(t, remote.albumAdds)
				return
			}
			require.Equal(t, musicArtistID, artistMbid)
			if row.retry != "" {
				require.Equal(t, 502, w.Code, w.Body.String())
				if row.retry == "monitor" {
					var partial struct {
						Album  struct{ ID int }
						Artist struct{ ID int }
					}
					require.NoError(t, json.Unmarshal(w.Body.Bytes(), &partial))
					require.Equal(t, 42, partial.Album.ID)
					require.Equal(t, 7, partial.Artist.ID)
				}
				f.restart()
				w = f.call("POST", "/api/requests", input, true)
			}
			if row.excluded || row.rejected {
				require.Equal(t, 422, w.Code, w.Body.String())
				if row.excluded {
					require.Empty(t, remote.albumAdds)
					require.Empty(t, remote.artistUpdates)
					if row.existing {
						var current struct {
							Album struct {
								URL string `json:"arrUrl"`
							}
						}
						require.NoError(t, json.Unmarshal(w.Body.Bytes(), &current))
						require.NotEmpty(t, current.Album.URL, "a profile refusal retains the link when current existence was read")
					}
				}
				require.Empty(t, remote.monitored)
				require.Empty(t, remote.searched)
				return
			}
			require.Contains(t, []int{200, 201, 202}, w.Code, w.Body.String())
			remote.completeArtistScan()
			runMusicTick(t, f)
			var settled struct{ ID string }
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &settled))
			w.Body = f.call("GET", "/api/requests/"+settled.ID, nil, true).Body
			require.True(t, remote.albumMonitored, "requested release must remain monitored after Lidarr's asynchronous add-options replay")
			if !row.existing {
				require.Equal(t, true, remote.artist["monitored"])
				require.Equal(t, "none", remote.artist["monitorNewItems"])
				require.False(t, remote.otherAlbumMonitored, "only the requested release may be monitored")
			}
			require.Equal(t, []int{42}, remote.monitored)
			require.Equal(t, []int{42}, remote.searched)
			require.Empty(t, remote.artistUpdates, "release requests need no artist enablement PUT")
			require.Zero(t, remote.artistSearches, "a release request must never search an artist's other albums")
			if !row.existing {
				require.Equal(t, true, remote.artist["monitored"])
				require.Len(t, remote.albumAdds, 1)
				nested := remote.albumAdds[0]["artist"].(map[string]any)
				require.Equal(t, true, nested["monitored"], "artist must stay eligible for Lidarr RSS grabs of the requested album")
				require.EqualValues(t, wantQuality, nested["qualityProfileId"])
				require.EqualValues(t, 3, nested["metadataProfileId"])
				require.Equal(t, wantRoot, nested["rootFolderPath"])
				require.Equal(t, "none", nested["monitorNewItems"])
				require.Equal(t, "existing", nested["addOptions"].(map[string]any)["monitor"])
				require.NotContains(t, nested["addOptions"], "albumsToMonitor")
			} else if !row.missingAlbum {
				require.Empty(t, remote.albumAdds)
			}
			if row.existing {
				require.Equal(t, row.artistMonitored, remote.otherAlbumMonitored, "existing unrelated album flags are preserved")
				require.Equal(t, row.artistMonitored, remote.artist["monitored"])
			}
			var record struct{ ID, State string }
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &record))
			require.Equal(t, "accepted", record.State)
			require.NotEmpty(t, record.ID)
			f.restart()
			read := f.call("GET", "/api/requests/"+record.ID, nil, true)
			require.Equal(t, 200, read.Code, read.Body.String())
			if row.repeat {
				if strings.HasPrefix(row.repeatAction, "interrupted") {
					remote.albumMonitored = false
					remote.interruptAfterMonitorOnce = row.repeatAction == "interrupted monitor"
					remote.interruptBeforeSearchOnce = row.repeatAction == "interrupted search"
					interrupted := f.call("POST", "/api/requests", input, true)
					require.Equal(t, 500, interrupted.Code)
					pending := f.call("GET", "/api/requests/"+record.ID, nil, true)
					var state struct{ State string }
					require.NoError(t, json.Unmarshal(pending.Body.Bytes(), &state))
					require.Equal(t, "requested", state.State)
					f.restart()
				}
				if row.repeatAction == "unmonitor" {
					remote.albumMonitored = false
				}
				if row.repeatAction == "delete" {
					remote.albumMissing = true
					removed := f.call("GET", "/api/requests/"+record.ID, nil, true)
					require.Equal(t, 200, removed.Code, removed.Body.String())
					var current struct {
						Album struct {
							URL string `json:"arrUrl"`
						}
					}
					require.NoError(t, json.Unmarshal(removed.Body.Bytes(), &current))
					require.Empty(t, current.Album.URL, "a deleted release has no current Lidarr link")
				}
				remote.rejected = row.repeatReject
				remote.excluded = row.repeatExcluded
				again := f.call("POST", "/api/requests", map[string]any{"connectionId": c.ID, "releaseGroupId": releaseID}, true)
				if row.repeatReject || row.repeatExcluded {
					require.Equal(t, 422, again.Code, again.Body.String())
					var current struct {
						Album struct {
							ID  int
							URL string `json:"arrUrl"`
						}
					}
					require.NoError(t, json.Unmarshal(again.Body.Bytes(), &current))
					require.Zero(t, current.Album.ID)
					require.Empty(t, current.Album.URL)
					return
				}
				if row.repeatAction == "delete" {
					require.Equal(t, 201, again.Code, again.Body.String())
				} else {
					require.Equal(t, 200, again.Code, again.Body.String())
				}
				if row.repeatAction == "" {
					require.Equal(t, []int{42}, remote.searched)
				} else {
					require.Equal(t, []int{42, 42}, remote.searched)
					require.True(t, remote.albumMonitored)
				}
			}
			if row.override {
				assertMusicDefaults(t, f, c.ID)
			}
			for i := 1; i < len(remote.mbStarts); i++ {
				require.GreaterOrEqual(t, remote.mbStarts[i].Sub(remote.mbStarts[i-1]), time.Second)
			}
		})
	}
}

func assertMusicDefaults(t *testing.T, f *movieAPI, id string) {
	t.Helper()
	w := f.call("GET", "/api/requests/options?connectionId="+id, nil, true)
	require.Equal(t, 200, w.Code, w.Body.String())
	var options struct {
		Defaults struct {
			Quality int    `json:"qualityProfileId"`
			Root    string `json:"rootFolderPath"`
		}
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &options))
	require.Equal(t, 4, options.Defaults.Quality)
	require.Equal(t, "/music", options.Defaults.Root)
}

// Library status is a read after durable acceptance. A slow Plex response must
// not serialize unrelated acquisition work behind the music submission lock.
func TestMusicSubmissionReleasesLockBeforeLibraryStatus(t *testing.T) {
	remote := &musicRemote{t: t, releaseType: "Album", artist: musicArtist(true)}
	f, c := newMusicAPI(t, remote)
	started, release := make(chan struct{}), make(chan struct{})
	var block sync.Mutex
	blocked := false
	var unblock sync.Once
	defer unblock.Do(func() { close(release) })
	f.transport = requestTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host != "plex.invalid" {
			return remote.RoundTrip(r)
		}
		if r.URL.Path == "/identity" {
			block.Lock()
			firstRead := !blocked
			blocked = true
			block.Unlock()
			if firstRead {
				close(started)
				<-release
			}
			return radarrResponse(200, `{"MediaContainer":{"machineIdentifier":"music"}}`), nil
		}
		return radarrResponse(200, `{"MediaContainer":{"size":0,"Metadata":[]}}`), nil
	})
	f.restart()
	_, err := f.db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Requests: true}, Kind: "plex", Name: "Music", URL: "http://plex.invalid", Libraries: []store.Library{{ID: "1", Type: "artist"}}, SelectedLibraries: []string{"1"}}, "plex-secret")
	require.NoError(t, err)
	input := map[string]any{"connectionId": c.ID, "artistMbid": musicArtistID}
	first, second := make(chan *httptest.ResponseRecorder, 1), make(chan *httptest.ResponseRecorder, 1)
	go func() { first <- f.call("POST", "/api/requests", input, true) }()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("first submission did not reach Plex")
	}
	go func() { second <- f.call("POST", "/api/requests", input, true) }()
	// The transport blocks only the first status read. The second
	// submission must finish while that read remains in flight.
	select {
	case response := <-second:
		require.Equal(t, 200, response.Code, response.Body.String())
	case <-time.After(5 * time.Second):
		unblock.Do(func() { close(release) })
		<-first
		<-second
		t.Fatal("Plex status held the acquisition lock")
	}
	unblock.Do(func() { close(release) })
	response := <-first
	require.Equal(t, 200, response.Code, response.Body.String())
	require.Empty(t, remote.artistAdds)
}
