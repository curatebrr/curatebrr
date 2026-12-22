// SPDX-License-Identifier: GPL-2.0-or-later

package api_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
)

func TestReadMusicLibraryStatus(t *testing.T) {
	artist := func(name, guid, key string) map[string]any {
		return map[string]any{"ratingKey": key, "title": name, "type": "artist", "Guid": []map[string]string{{"id": guid}}}
	}
	for _, row := range []struct {
		name, wantStatus, basis                                  string
		identityFailure                                          string
		lidarrFailure                                            string
		albumIdentity                                            string
		layout                                                   string
		artists                                                  []map[string]any
		libraries, albums, tracks                                int
		failed, paginated, oldLibraryType, known, duplicateTrack bool
		release, secondServer, saved                             bool
		unresolvedSaved, missingArtistName                       bool
		manyHits, unscopedOnly                                   bool
	}{
		{name: "per-artist coverage outage preserves other search hits", known: true, manyHits: true, lidarrFailure: "/api/v1/album", artists: []map[string]any{artist("Example", "mbid://"+musicArtistID, "11")}, libraries: 1, albums: 1, tracks: 2},
		{name: "saved artist read outage retains request with unknown status", saved: true, release: true, lidarrFailure: "/api/v1/artist"},
		{name: "saved release read outage retains request with unknown status", saved: true, release: true, lidarrFailure: "/api/v1/album"},
		{name: "saved artist coverage outage retains request with unknown status", saved: true, known: true, lidarrFailure: "/api/v1/album"},
		{name: "matching MusicBrainz ID beats display name", artists: []map[string]any{artist("Renamed", "mbid://"+musicArtistID, "11")}, wantStatus: "Unknown", basis: "musicbrainz", libraries: 1, albums: 1, tracks: 2},
		{name: "name fallback without exposed MusicBrainz ID", artists: []map[string]any{artist("Example", "plex://artist/local", "11")}, wantStatus: "Unknown", basis: "name", libraries: 1, albums: 1, tracks: 2},
		{name: "conflicting identity cannot fall back to name", artists: []map[string]any{artist("Example", "mbid://33333333-3333-4333-8333-333333333333", "11")}, wantStatus: "Unknown", basis: "unresolved", libraries: 1},
		{name: "ambiguous name remains unresolved", artists: []map[string]any{artist("Example", "plex://artist/one", "11"), artist("Example", "plex://artist/two", "12")}, wantStatus: "Unknown", basis: "unresolved", libraries: 1},
		{name: "successful empty read establishes absence", wantStatus: "Not in library", basis: "unresolved", libraries: 1},
		{name: "unselected library contributes no content", wantStatus: "Not in library", basis: "unresolved", libraries: 1},
		{name: "duplicate Plex GUIDs retain shared album identity", artists: []map[string]any{artist("Example", "mbid://"+musicArtistID, "11")}, wantStatus: "Unknown", basis: "musicbrainz", libraries: 2, albums: 1, tracks: 2, albumIdentity: "duplicate GUIDs"},
		{name: "several selected libraries retain evidence", artists: []map[string]any{artist("Example", "mbid://"+musicArtistID, "11")}, wantStatus: "Unknown", basis: "musicbrainz", libraries: 2, albums: 1, tracks: 2},
		{name: "failed catalog read is unknown", wantStatus: "Unknown", basis: "unresolved", libraries: 1, failed: true},
		{name: "artist without tracks has unknown completeness", artists: []map[string]any{artist("Example", "mbid://"+musicArtistID, "11")}, wantStatus: "Unknown", basis: "musicbrainz", libraries: 1, albums: 1},
		{name: "identity found on later page", artists: []map[string]any{artist("Other", "mbid://33333333-3333-4333-8333-333333333333", "12"), artist("Example", "mbid://"+musicArtistID, "11")}, wantStatus: "Unknown", basis: "musicbrainz", libraries: 1, albums: 1, tracks: 2, paginated: true},
		{name: "saved library without type uses current section metadata", artists: []map[string]any{artist("Example", "mbid://"+musicArtistID, "11")}, wantStatus: "Unknown", basis: "musicbrainz", libraries: 1, albums: 1, tracks: 2, oldLibraryType: true},
		{name: "unscoped search reads no album tracks", artists: []map[string]any{artist("Example", "mbid://"+musicArtistID, "11")}, wantStatus: "Unknown", basis: "musicbrainz", libraries: 2, albums: 1, tracks: 2, manyHits: true, unscopedOnly: true},
		{name: "full known Lidarr album scope", artists: []map[string]any{artist("Example", "mbid://"+musicArtistID, "11")}, wantStatus: "In library", basis: "musicbrainz", libraries: 1, albums: 1, tracks: 2, known: true},
		{name: "search hits share selected library artist catalogs", artists: []map[string]any{artist("Example", "mbid://"+musicArtistID, "11")}, wantStatus: "In library", basis: "musicbrainz", libraries: 2, albums: 1, tracks: 2, known: true, manyHits: true},
		{name: "failed artist catalog is read once across search hits", wantStatus: "Unknown", basis: "unresolved", libraries: 2, failed: true, manyHits: true},
		{name: "identity success is cached per connection", wantStatus: "Not in library", basis: "unresolved", libraries: 1, manyHits: true, secondServer: true},
		{name: "identity timeout is cached across search hits", wantStatus: "Not in library", basis: "unresolved", libraries: 1, manyHits: true, identityFailure: "timeout"},
		{name: "identity HTTP failure is visible and cached", wantStatus: "Not in library", basis: "unresolved", libraries: 1, manyHits: true, identityFailure: "503"},
		{name: "invalid identity response is visible and cached", wantStatus: "Not in library", basis: "unresolved", libraries: 1, manyHits: true, identityFailure: "invalid"},
		{name: "partial known Lidarr album scope", artists: []map[string]any{artist("Example", "mbid://"+musicArtistID, "11")}, wantStatus: "Partially in library", basis: "musicbrainz", libraries: 1, albums: 1, tracks: 1, known: true},
		{name: "equal counts with conflicting album identity remain unknown", artists: []map[string]any{artist("Example", "mbid://"+musicArtistID, "11")}, wantStatus: "Unknown", basis: "musicbrainz", libraries: 1, albums: 1, tracks: 2, known: true, albumIdentity: "conflicting"},
		{name: "known release can use unique album name fallback", artists: []map[string]any{artist("Example", "mbid://"+musicArtistID, "11")}, wantStatus: "In library", basis: "musicbrainz", libraries: 1, albums: 1, tracks: 2, known: true, albumIdentity: "name"},
		{name: "name matched copies retain independent observed counts", artists: []map[string]any{artist("Example", "mbid://"+musicArtistID, "11")}, wantStatus: "In library", basis: "musicbrainz", libraries: 2, albums: 2, tracks: 4, known: true, albumIdentity: "name"},
		{name: "duplicate track copies do not complete known release", artists: []map[string]any{artist("Example", "mbid://"+musicArtistID, "11")}, wantStatus: "Partially in library", basis: "musicbrainz", libraries: 1, albums: 1, tracks: 1, known: true, duplicateTrack: true},
		{name: "known albums split across selected libraries", artists: []map[string]any{artist("Example", "mbid://"+musicArtistID, "11")}, wantStatus: "In library", basis: "musicbrainz", libraries: 2, albums: 2, tracks: 4, known: true, layout: "split albums"},
		{name: "known tracks split across selected libraries", artists: []map[string]any{artist("Example", "mbid://"+musicArtistID, "11")}, wantStatus: "In library", basis: "musicbrainz", libraries: 2, albums: 1, tracks: 2, known: true, layout: "split tracks"},
		{name: "name-only same album split across libraries", artists: []map[string]any{artist("Example", "mbid://"+musicArtistID, "11")}, wantStatus: "In library", basis: "musicbrainz", libraries: 2, albums: 2, tracks: 2, known: true, layout: "split tracks", albumIdentity: "name"},
		{name: "group+edition GUIDs same edition split across libraries", artists: []map[string]any{artist("Example", "mbid://"+musicArtistID, "11")}, wantStatus: "In library", basis: "musicbrainz", libraries: 2, albums: 1, tracks: 2, known: true, layout: "split tracks", albumIdentity: "group and edition"},
		{name: "name-only same album split across servers", artists: []map[string]any{artist("Example", "mbid://"+musicArtistID, "11")}, wantStatus: "In library", basis: "musicbrainz", libraries: 1, albums: 2, tracks: 2, known: true, layout: "split tracks", albumIdentity: "name", secondServer: true},
		{name: "group and edition GUIDs different editions stay partial", artists: []map[string]any{artist("Example", "mbid://"+musicArtistID, "11")}, wantStatus: "Partially in library", basis: "musicbrainz", libraries: 2, albums: 1, tracks: 2, known: true, layout: "split tracks", albumIdentity: "group and different edition"},
		{name: "unidentified copy cannot complete identified edition", artists: []map[string]any{artist("Example", "mbid://"+musicArtistID, "11")}, wantStatus: "Partially in library", basis: "musicbrainz", libraries: 2, albums: 2, tracks: 2, known: true, layout: "split tracks", albumIdentity: "mixed identity"},
		{name: "unidentified server cannot complete identified edition", artists: []map[string]any{artist("Example", "mbid://"+musicArtistID, "11")}, wantStatus: "Partially in library", basis: "musicbrainz", libraries: 1, albums: 2, tracks: 2, known: true, layout: "split tracks", albumIdentity: "mixed identity", secondServer: true},
		{name: "duplicate partial library copies stay partial", artists: []map[string]any{artist("Example", "mbid://"+musicArtistID, "11")}, wantStatus: "Partially in library", basis: "musicbrainz", libraries: 2, albums: 1, tracks: 1, known: true, layout: "duplicate tracks"},
		{name: "known tracks split across Plex servers", artists: []map[string]any{artist("Example", "mbid://"+musicArtistID, "11")}, wantStatus: "In library", basis: "musicbrainz", libraries: 1, albums: 1, tracks: 2, known: true, layout: "split tracks", secondServer: true},
		{name: "failed copy leaves incomplete scope unknown", artists: []map[string]any{artist("Example", "mbid://"+musicArtistID, "11")}, wantStatus: "Unknown", basis: "musicbrainz", libraries: 2, albums: 1, tracks: 1, known: true, layout: "partial failed"},
		{name: "complete scope overrides failed copy", artists: []map[string]any{artist("Example", "mbid://"+musicArtistID, "11")}, wantStatus: "In library", basis: "musicbrainz", libraries: 2, albums: 1, tracks: 2, known: true, layout: "full failed"},
		{name: "Plex album release ID matches Lidarr release group", artists: []map[string]any{artist("Example", "mbid://"+musicArtistID, "11")}, wantStatus: "In library", basis: "musicbrainz", libraries: 1, albums: 1, tracks: 2, known: true, release: true, albumIdentity: "edition"},
		{name: "known artist scope matches Plex release ID", artists: []map[string]any{artist("Example", "mbid://"+musicArtistID, "11")}, wantStatus: "In library", basis: "musicbrainz", libraries: 1, albums: 1, tracks: 2, known: true, albumIdentity: "edition"},
		{name: "different Plex editions retain counts without completing coverage", artists: []map[string]any{artist("Example", "mbid://"+musicArtistID, "11")}, wantStatus: "Partially in library", basis: "musicbrainz", libraries: 2, albums: 1, tracks: 2, known: true, layout: "split tracks", albumIdentity: "edition"},
		{name: "two Plex editions in one library resolve requested release", artists: []map[string]any{artist("Example", "mbid://"+musicArtistID, "11")}, wantStatus: "In library", basis: "musicbrainz", libraries: 1, albums: 1, tracks: 2, known: true, release: true, albumIdentity: "two editions"},
		{name: "two Plex editions in one library resolve known artist scope", artists: []map[string]any{artist("Example", "mbid://"+musicArtistID, "11")}, wantStatus: "In library", basis: "musicbrainz", libraries: 1, albums: 1, tracks: 2, known: true, albumIdentity: "two editions"},
		{name: "later edition combines across selected libraries", artists: []map[string]any{artist("Example", "mbid://"+musicArtistID, "11")}, wantStatus: "In library", basis: "musicbrainz", libraries: 2, albums: 1, tracks: 2, known: true, layout: "split tracks", albumIdentity: "overlapping editions"},
		{name: "overlapping incompatible editions stay partial", artists: []map[string]any{artist("Example", "mbid://"+musicArtistID, "11")}, wantStatus: "Partially in library", basis: "musicbrainz", libraries: 2, albums: 1, tracks: 2, known: true, layout: "incompatible split tracks", albumIdentity: "overlapping editions"},
		{name: "requested release matches MusicBrainz ID", artists: []map[string]any{artist("Example", "mbid://"+musicArtistID, "11")}, wantStatus: "In library", basis: "musicbrainz", libraries: 1, albums: 1, tracks: 2, known: true, release: true, albumIdentity: "renamed"},
		{name: "requested release uses unique name fallback", artists: []map[string]any{artist("Example", "mbid://"+musicArtistID, "11")}, wantStatus: "In library", basis: "musicbrainz", libraries: 1, albums: 1, tracks: 2, known: true, release: true, albumIdentity: "name"},
		{name: "requested release conflicting identity remains unresolved", artists: []map[string]any{artist("Example", "mbid://"+musicArtistID, "11")}, wantStatus: "Unknown", basis: "musicbrainz", libraries: 1, known: true, release: true, albumIdentity: "conflicting"},
		{name: "requested release partial tracks", artists: []map[string]any{artist("Example", "mbid://"+musicArtistID, "11")}, wantStatus: "Partially in library", basis: "musicbrainz", libraries: 1, albums: 1, tracks: 1, known: true, release: true},
		{name: "requested release unknown expected tracks", artists: []map[string]any{artist("Example", "mbid://"+musicArtistID, "11")}, wantStatus: "Unknown", basis: "musicbrainz", libraries: 1, albums: 1, tracks: 2, release: true},
		{name: "saved release matches Plex release ID", artists: []map[string]any{artist("Example", "mbid://"+musicArtistID, "11")}, wantStatus: "In library", basis: "musicbrainz", libraries: 1, albums: 1, tracks: 2, known: true, release: true, saved: true, albumIdentity: "edition"},
		{name: "saved requested release reads current Plex coverage", artists: []map[string]any{artist("Example", "mbid://"+musicArtistID, "11")}, wantStatus: "In library", basis: "musicbrainz", libraries: 1, albums: 1, tracks: 2, known: true, release: true, saved: true},
		{name: "requested release absent under matched artist", artists: []map[string]any{artist("Example", "mbid://"+musicArtistID, "11")}, wantStatus: "Not in library", basis: "musicbrainz", libraries: 1, known: true, release: true, albumIdentity: "absent"},
		{name: "requested release ambiguous name remains unresolved", artists: []map[string]any{artist("Example", "mbid://"+musicArtistID, "11")}, wantStatus: "Unknown", basis: "musicbrainz", libraries: 1, known: true, release: true, albumIdentity: "ambiguous"},
		{name: "unpositioned track identity cannot complete known scope", artists: []map[string]any{artist("Example", "mbid://"+musicArtistID, "11")}, wantStatus: "Unknown", basis: "musicbrainz", libraries: 1, albums: 1, tracks: 2, known: true, layout: "unpositioned"},
		{name: "one name-only album cannot satisfy two known releases", artists: []map[string]any{artist("Example", "mbid://"+musicArtistID, "11")}, wantStatus: "Unknown", basis: "musicbrainz", libraries: 1, albums: 1, tracks: 2, known: true, albumIdentity: "name", layout: "ambiguous expected"},
		{name: "same-name albums without external IDs retain separate observed counts", artists: []map[string]any{artist("Example", "mbid://"+musicArtistID, "11")}, wantStatus: "Unknown", basis: "musicbrainz", libraries: 1, albums: 2, tracks: 4, albumIdentity: "same name no IDs"},
		{name: "saved failed release without artist identity stays unknown", artists: []map[string]any{artist("Example", "mbid://"+musicArtistID, "11")}, wantStatus: "Unknown", basis: "unresolved", libraries: 1, release: true, saved: true, unresolvedSaved: true},
		{name: "missing artist name cannot resolve no-ID candidate", artists: []map[string]any{artist("Example", "plex://artist/local", "11")}, wantStatus: "Unknown", basis: "unresolved", libraries: 1, known: true, release: true, saved: true, missingArtistName: true},
		{name: "missing artist name still permits empty catalog absence", wantStatus: "Not in library", basis: "unresolved", libraries: 1, known: true, release: true, saved: true, missingArtistName: true},
		{name: "missing artist name still excludes other exposed identities", artists: []map[string]any{artist("Other", "mbid://33333333-3333-4333-8333-333333333333", "11")}, wantStatus: "Not in library", basis: "unresolved", libraries: 1, known: true, release: true, saved: true, missingArtistName: true},
		{name: "unidentified track keys remain local to Plex server", artists: []map[string]any{artist("Example", "mbid://"+musicArtistID, "11")}, wantStatus: "Unknown", basis: "musicbrainz", libraries: 1, albums: 1, tracks: 2, secondServer: true, layout: "unpositioned local"},
	} {
		t.Run(row.name, func(t *testing.T) {
			catalogReads := map[string]int{}
			identityReads := map[string]int{}
			trackReads := 0
			seeding, seed := false, &musicRemote{t: t, releaseType: "Album", artist: musicArtist(true), albumMonitored: true}
			remote := requestTransport(func(r *http.Request) (*http.Response, error) {
				if seeding && r.URL.Host == "lidarr.invalid" {
					if row.unresolvedSaved && r.URL.Path == "/base/api/v1/album/lookup" {
						return radarrResponse(503, `{"message":"Lidarr unavailable"}`), nil
					}
					return seed.RoundTrip(r)
				}
				require.Equal(t, "GET", r.Method, "library status must only read APIs")
				if r.URL.Host == "musicbrainz.org" {
					return radarrResponse(200, `{"release-groups":[]}`), nil
				}
				endpoint := strings.TrimPrefix(r.URL.Path, "/base")
				if r.URL.Host == "lidarr.invalid" {
					if endpoint == row.lidarrFailure {
						return radarrResponse(503, `{"message":"Lidarr unavailable music-secret lidarr-password lidarr-url-secret"}`), nil
					}
					switch endpoint {
					case "/api/v1/artist/lookup":
						if row.manyHits {
							id := 0
							if row.known {
								id = 7
							}
							return radarrResponse(200, `[{"id":`+strconv.Itoa(id)+`,"foreignArtistId":"`+musicArtistID+`","artistName":"Example"},{"foreignArtistId":"33333333-3333-4333-8333-333333333333","artistName":"Other"}]`), nil
						}
						if row.known {
							return radarrResponse(200, `[{"id":7,"foreignArtistId":"`+musicArtistID+`","artistName":"Example","statistics":{"albumCount":1,"totalTrackCount":2}}]`), nil
						}
						return radarrResponse(200, `[{"foreignArtistId":"`+musicArtistID+`","artistName":"Example"}]`), nil
					case "/api/v1/album":
						if row.saved {
							require.Equal(t, musicReleaseID, r.URL.Query().Get("foreignAlbumId"))
							if row.unresolvedSaved {
								return radarrResponse(200, `[]`), nil
							}
							return radarrResponse(200, `[{"id":42,"foreignAlbumId":"`+musicReleaseID+`","title":"Target","releases":[{"foreignReleaseId":"44444444-4444-4444-8444-444444444444"},{"foreignReleaseId":"55555555-5555-4555-8555-555555555555"}],"statistics":{"totalTrackCount":2}}]`), nil
						}
						require.Equal(t, "7", r.URL.Query().Get("artistId"))
						if row.layout == "split albums" {
							return radarrResponse(200, `[{"foreignAlbumId":"`+musicReleaseID+`","title":"Target","releases":[{"foreignReleaseId":"44444444-4444-4444-8444-444444444444"},{"foreignReleaseId":"55555555-5555-4555-8555-555555555555"}],"statistics":{"totalTrackCount":2}},{"foreignAlbumId":"33333333-3333-4333-8333-333333333333","title":"Other","statistics":{"totalTrackCount":2}}]`), nil
						}
						if row.layout == "ambiguous expected" {
							return radarrResponse(200, `[{"foreignAlbumId":"`+musicReleaseID+`","title":"Target","releases":[{"foreignReleaseId":"44444444-4444-4444-8444-444444444444"},{"foreignReleaseId":"55555555-5555-4555-8555-555555555555"}],"statistics":{"totalTrackCount":2}},{"foreignAlbumId":"33333333-3333-4333-8333-333333333333","title":"Target","releases":[{"foreignReleaseId":"44444444-4444-4444-8444-444444444444"},{"foreignReleaseId":"55555555-5555-4555-8555-555555555555"}],"statistics":{"totalTrackCount":2}}]`), nil
						}
						return radarrResponse(200, `[{"foreignAlbumId":"`+musicReleaseID+`","title":"Target","releases":[{"foreignReleaseId":"44444444-4444-4444-8444-444444444444"},{"foreignReleaseId":"55555555-5555-4555-8555-555555555555"}],"statistics":{"totalTrackCount":2}}]`), nil
					case "/api/v1/album/lookup":
						if row.unscopedOnly {
							return radarrResponse(200, `[]`), nil
						}
						if row.release || row.manyHits {
							tracks := 0
							if row.known {
								tracks = 2
							}
							return radarrResponse(200, `[{"foreignAlbumId":"`+musicReleaseID+`","title":"Target","releases":[{"foreignReleaseId":"44444444-4444-4444-8444-444444444444"},{"foreignReleaseId":"55555555-5555-4555-8555-555555555555"}],"artist":{"foreignArtistId":"`+musicArtistID+`","artistName":"Example"},"statistics":{"totalTrackCount":`+strconv.Itoa(tracks)+`}}]`), nil
						}
						return radarrResponse(200, `[]`), nil
					case "/api/v1/artist":
						if row.unresolvedSaved {
							return radarrResponse(200, `[{"id":88,"foreignArtistId":"88888888-8888-4888-8888-888888888888","artistName":"Unrelated"}]`), nil
						}
						require.Equal(t, musicArtistID, r.URL.Query().Get("mbId"))
						if row.missingArtistName {
							return radarrResponse(200, `[{"id":7,"foreignArtistId":"`+musicArtistID+`"}]`), nil
						}
						return radarrResponse(200, `[{"id":7,"foreignArtistId":"`+musicArtistID+`","artistName":"Example"}]`), nil
					}
				}
				require.Contains(t, []string{"plex.invalid", "plex-two.invalid"}, r.URL.Host)
				secondary := r.URL.Host == "plex-two.invalid" || endpoint == "/library/sections/2/all" || strings.Contains(endpoint, "/12/") || strings.Contains(endpoint, "/22/")
				require.Equal(t, "plex-secret", r.Header.Get("X-Plex-Token"))
				container := map[string]any{}
				switch endpoint {
				case "/identity":
					identityReads[r.URL.Host]++
					switch row.identityFailure {
					case "timeout":
						return nil, context.DeadlineExceeded
					case "503":
						return radarrResponse(503, `{"error":"plex-secret url-secret password"}`), nil
					case "invalid":
						return radarrResponse(200, `{}`), nil
					}
					container["machineIdentifier"] = "current-machine"
				case "/library/sections":
					container["Directory"] = []map[string]any{{"key": "1", "title": "Music", "type": "artist"}, {"key": "2", "title": "More music", "type": "artist"}, {"key": "3", "title": "Unselected", "type": "artist"}}
				case "/library/sections/1/all", "/library/sections/2/all":
					catalogReads[r.URL.Host+endpoint]++
					require.Equal(t, "8", r.URL.Query().Get("type"))
					if row.failed || (secondary && strings.HasSuffix(row.layout, "failed")) {
						return radarrResponse(503, `{}`), nil
					}
					items := row.artists
					if items == nil {
						items = []map[string]any{}
					}
					if secondary && len(items) > 0 {
						items = []map[string]any{artist("Example", "mbid://"+musicArtistID, "12")}
					}
					start, _ := strconv.Atoi(r.URL.Query().Get("X-Plex-Container-Start"))
					if row.paginated {
						items = items[start : start+1]
					}
					container["Metadata"], container["size"], container["offset"], container["totalSize"] = items, len(items), start, len(row.artists)
				case "/library/metadata/11/children", "/library/metadata/12/children":
					guid := "mbid://" + musicReleaseID
					title, key := "Target", "21"
					if secondary {
						key = "22"
					}
					if row.layout == "split albums" && secondary {
						guid, title = "mbid://33333333-3333-4333-8333-333333333333", "Other"
					}
					if row.albumIdentity == "edition" || row.albumIdentity == "mixed identity" {
						guid, title = "mbid://44444444-4444-4444-8444-444444444444", "Renamed edition"
						if secondary {
							guid = "mbid://55555555-5555-4555-8555-555555555555"
						}
					}
					if row.albumIdentity == "renamed" {
						title = "Renamed album"
					}
					if row.albumIdentity == "conflicting" {
						guid = "mbid://33333333-3333-4333-8333-333333333333"
					}
					if row.albumIdentity == "name" || row.albumIdentity == "mixed identity" && secondary {
						guid, title = "plex://album/local", "Target"
					}
					container["Metadata"] = []map[string]any{{"ratingKey": key, "title": title, "type": "album", "leafCount": 2, "Guid": []map[string]string{{"id": guid}}}}
					if row.albumIdentity == "group and edition" || row.albumIdentity == "group and different edition" {
						edition := "mbid://44444444-4444-4444-8444-444444444444"
						if row.albumIdentity == "group and different edition" && secondary {
							edition = "mbid://55555555-5555-4555-8555-555555555555"
						}
						container["Metadata"] = []map[string]any{{"ratingKey": key, "title": title, "type": "album", "Guid": []map[string]string{{"id": "mbid://" + musicReleaseID}, {"id": edition}}}}
					}
					if row.albumIdentity == "duplicate GUIDs" {
						container["Metadata"] = []map[string]any{{"ratingKey": key, "title": title, "type": "album", "guid": "musicbrainzalbum://" + musicReleaseID, "Guid": []map[string]string{{"id": guid}, {"id": strings.ToUpper(guid)}}}}
					}
					if row.albumIdentity == "two editions" {
						container["Metadata"] = []map[string]any{
							{"ratingKey": "21", "title": "First edition", "type": "album", "guid": "mbid://44444444-4444-4444-8444-444444444444"},
							{"ratingKey": "22", "title": "Second edition", "type": "album", "guid": "mbid://55555555-5555-4555-8555-555555555555"},
						}
					}
					if row.albumIdentity == "overlapping editions" {
						items := []map[string]any{{"ratingKey": "22", "title": "Second edition", "type": "album", "guid": "mbid://55555555-5555-4555-8555-555555555555"}}
						if !secondary {
							items[0]["ratingKey"] = "23"
							items = append([]map[string]any{{"ratingKey": "21", "title": "First edition", "type": "album", "guid": "mbid://44444444-4444-4444-8444-444444444444"}}, items...)
						}
						container["Metadata"] = items
					}
					if row.albumIdentity == "absent" {
						container["Metadata"] = []map[string]any{}
					}
					if row.albumIdentity == "ambiguous" {
						container["Metadata"] = []map[string]any{{"ratingKey": "21", "title": "Target", "type": "album", "guid": "plex://album/one"}, {"ratingKey": "22", "title": "Target", "type": "album", "guid": "plex://album/two"}}
					}
					if row.albumIdentity == "same name no IDs" {
						container["Metadata"] = []map[string]any{{"ratingKey": "21", "title": "Target", "type": "album"}, {"ratingKey": "22", "title": "Target", "type": "album"}}
					}
				case "/library/metadata/21/children", "/library/metadata/22/children", "/library/metadata/23/children":
					trackReads++
					tracks := []map[string]any{}
					if row.tracks > 0 {
						tracks = []map[string]any{{"ratingKey": "31", "type": "track", "index": 1}}
					}
					if row.tracks > 1 {
						tracks = append(tracks, map[string]any{"ratingKey": "32", "type": "track", "index": 2})
					}
					if row.duplicateTrack {
						tracks = append(tracks, map[string]any{"ratingKey": "32", "type": "track", "index": 1})
					}
					if row.layout == "split tracks" || row.layout == "incompatible split tracks" {
						index := 1
						if secondary || row.layout == "incompatible split tracks" && endpoint == "/library/metadata/23/children" {
							index = 2
						}
						tracks = []map[string]any{{"ratingKey": "31", "type": "track", "index": index}}
					}
					if row.layout == "duplicate tracks" || row.layout == "partial failed" {
						tracks = []map[string]any{{"ratingKey": "31", "type": "track", "index": 1}}
					}
					if row.layout == "unpositioned" {
						tracks = []map[string]any{{"ratingKey": "31", "type": "track", "guid": "mbid://44444444-4444-4444-8444-444444444444"}, {"ratingKey": "32", "type": "track", "guid": "mbid://55555555-5555-4555-8555-555555555555"}}
					}
					if row.layout == "unpositioned local" {
						tracks = []map[string]any{{"ratingKey": "31", "type": "track"}}
					}
					container["Metadata"] = tracks
				default:
					t.Fatalf("unexpected outbound request %s", r.URL)
				}
				if items, ok := container["Metadata"].([]map[string]any); ok {
					if _, paged := container["size"]; !paged {
						container["size"], container["offset"], container["totalSize"] = len(items), 0, len(items)
					}
				}
				data, err := json.Marshal(map[string]any{"MediaContainer": container})
				require.NoError(t, err)
				return radarrResponse(200, string(data)), nil
			})
			f := newMovieAPI(t, remote)
			lidarrURL := url.URL{Scheme: "http", Host: "lidarr.invalid", User: url.UserPassword("owner", "lidarr-password"), Path: "/base", RawQuery: "token=lidarr-url-secret"}
			lidarr, err := f.db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Requests: true}, Kind: "lidarr", Name: "Music", URL: lidarrURL.String()}, "music-secret")
			require.NoError(t, err)
			kind := "artist"
			if row.oldLibraryType {
				kind = ""
			}
			selected := []string{"1"}
			if row.libraries == 2 {
				selected = append(selected, "2")
			}
			plexURL := url.URL{Scheme: "http", Host: "plex.invalid", User: url.UserPassword("owner", "password"), Path: "/base", RawQuery: "X-Plex-Token=url-secret"}
			plex, err := f.db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Requests: true}, Kind: "plex", Name: "Plex music", URL: plexURL.String(), Libraries: []store.Library{{ID: "1", Name: "Music", Type: kind}, {ID: "2", Name: "More music", Type: "artist"}, {ID: "3", Name: "Unselected", Type: "artist"}}, SelectedLibraries: selected}, "plex-secret")
			require.NoError(t, err)
			serverIDs := []string{plex.ID}
			if row.secondServer {
				another, err := f.db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Requests: true}, Kind: "plex", Name: "Other Plex", URL: "http://plex-two.invalid/base", Libraries: []store.Library{{ID: "1", Name: "Music", Type: "artist"}}, SelectedLibraries: []string{"1"}}, "plex-secret")
				require.NoError(t, err)
				serverIDs = append(serverIDs, another.ID)
			}
			term := "Example"
			if row.release {
				term = musicReleaseID
			}
			target := "/api/requests/search?connectionId=" + lidarr.ID + "&term=" + term
			if row.saved {
				input := map[string]any{"connectionId": lidarr.ID, "artistMbid": musicArtistID}
				if row.release {
					input = map[string]any{"connectionId": lidarr.ID, "releaseGroupId": musicReleaseID}
				}
				seeding = true
				submitted := f.call("POST", "/api/requests", input, true)
				seeding = false
				var receipt struct{ ID, State string }
				require.NoError(t, json.Unmarshal(submitted.Body.Bytes(), &receipt))
				wantState := "accepted"
				if row.unresolvedSaved {
					wantState = "failed"
				}
				require.Equal(t, wantState, receipt.State, submitted.Body.String())
				target = "/api/requests/" + receipt.ID
			}
			w := f.call("GET", target, nil, true)
			if row.lidarrFailure != "" {
				if row.saved {
					require.Equal(t, 200, w.Code, w.Body.String())
					var saved struct {
						ID, State, ArtistMbid, ReleaseGroupID string
						LibraryStatus                         struct {
							Status, Problem   string
							CompletenessKnown bool
						}
					}
					require.NoError(t, json.Unmarshal(w.Body.Bytes(), &saved))
					require.NotEmpty(t, saved.ID)
					require.Equal(t, "accepted", saved.State)
					require.Equal(t, musicArtistID, saved.ArtistMbid)
					if row.release {
						require.Equal(t, musicReleaseID, saved.ReleaseGroupID)
					}
					require.Equal(t, "Unknown", saved.LibraryStatus.Status)
					require.False(t, saved.LibraryStatus.CompletenessKnown)
					require.NotEmpty(t, saved.LibraryStatus.Problem)
				} else {
					require.Equal(t, 200, w.Code, w.Body.String())
					var result struct {
						Artists []struct {
							LibraryStatus struct{ Status, Problem string }
						}
						Albums []struct {
							LibraryStatus struct{ Status, Problem string }
						}
					}
					require.NoError(t, json.Unmarshal(w.Body.Bytes(), &result))
					require.Len(t, result.Artists, 2)
					require.Equal(t, "Unknown", result.Artists[0].LibraryStatus.Status)
					require.NotEmpty(t, result.Artists[0].LibraryStatus.Problem)
					require.Equal(t, "Not in library", result.Artists[1].LibraryStatus.Status)
					require.Empty(t, result.Artists[1].LibraryStatus.Problem)
					require.Len(t, result.Albums, 1)
					require.Equal(t, "In library", result.Albums[0].LibraryStatus.Status)
					require.Empty(t, result.Albums[0].LibraryStatus.Problem)
				}
				for _, secret := range []string{"music-secret", "lidarr-password", "lidarr-url-secret"} {
					require.NotContains(t, w.Body.String(), secret)
				}
				return
			}
			require.Equal(t, 200, w.Code, w.Body.String())
			type hit struct {
				LibraryStatus struct {
					Status, CoverageScope          string
					CompletenessKnown              bool
					ObservedAlbums, ObservedTracks int
					Servers                        []struct {
						ConnectionID string
						Status       string
						Problem      string
						Libraries    []struct {
							LibraryID, Status, MatchBasis, NativeURL string
							CompletenessKnown                        bool
							ObservedAlbums, ObservedTracks           int
							Releases                                 []struct {
								Status, NativeURL string
								ObservedTracks    int
							}
						}
					}
				}
			}
			var result struct {
				Artists []hit
				Albums  []hit
			}
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &result))
			hits := result.Artists
			if row.release {
				hits = result.Albums
			}
			if row.saved {
				var saved hit
				require.NoError(t, json.Unmarshal(w.Body.Bytes(), &saved))
				hits = []hit{saved}
			}
			if row.manyHits {
				require.Len(t, hits, 2)
				if row.unscopedOnly {
					require.Empty(t, result.Albums)
				} else {
					require.Len(t, result.Albums, 1)
					require.Equal(t, row.wantStatus, result.Albums[0].LibraryStatus.Status)
					if row.known {
						require.Equal(t, row.tracks, result.Albums[0].LibraryStatus.ObservedTracks)
					}
				}
				for _, library := range selected {
					require.Equal(t, 1, catalogReads["plex.invalid/library/sections/"+library+"/all"], "list each selected artist catalog once per HTTP request")
				}
				for host, count := range identityReads {
					require.Equal(t, 1, count, "identity is read once per connection, including failed reads: %s", host)
				}
				require.Len(t, identityReads, len(serverIDs))
				again := f.call("GET", target, nil, true)
				require.Equal(t, 200, again.Code, again.Body.String())
				for host, count := range identityReads {
					require.Equal(t, 2, count, "later HTTP requests get fresh identity evidence: %s", host)
				}
				for _, library := range selected {
					require.Equal(t, 2, catalogReads["plex.invalid/library/sections/"+library+"/all"], "a later HTTP request gets fresh catalog evidence")
				}
			} else {
				require.Len(t, hits, 1)
			}
			status := hits[0].LibraryStatus
			require.Equal(t, row.wantStatus, status.Status)
			switch {
			case row.release:
				require.Equal(t, "requested release", status.CoverageScope)
			case row.known:
				require.Equal(t, "known Lidarr albums", status.CoverageScope)
			default:
				require.Equal(t, "artist", status.CoverageScope)
			}
			require.Equal(t, row.known && row.wantStatus != "Unknown", status.CompletenessKnown, "only independently identified known metadata can establish completeness")
			require.Equal(t, row.albums, status.ObservedAlbums)
			wantTracks := row.tracks
			if !row.known && !row.release {
				wantTracks = 0
			}
			require.Equal(t, wantTracks, status.ObservedTracks)
			if row.albumIdentity == "overlapping editions" {
				require.Equal(t, 3, trackReads, "reuse the existing reads for each album")
				first := status.Servers[0].Libraries[0]
				require.Len(t, first.Releases, 1)
				require.Equal(t, "Partially in library", first.Releases[0].Status)
				require.Equal(t, 1, first.Releases[0].ObservedTracks)
				require.Contains(t, first.Releases[0].NativeURL, "%2Flibrary%2Fmetadata%2F21")
			}
			if row.unscopedOnly {
				require.Zero(t, trackReads, "unscoped artist searches do not enumerate tracks")
			}
			require.Len(t, status.Servers, len(serverIDs))
			actualIDs := make([]string, 0, len(status.Servers))
			for _, server := range status.Servers {
				actualIDs = append(actualIDs, server.ConnectionID)
				if row.identityFailure != "" {
					require.NotEmpty(t, server.Problem)
				}
				require.Len(t, server.Libraries, row.libraries)
				for _, library := range server.Libraries {
					basis := row.basis
					if library.LibraryID == "2" && strings.HasSuffix(row.layout, "failed") {
						basis = "unresolved"
					}
					require.Equal(t, basis, library.MatchBasis)
					if row.layout == "split tracks" || row.layout == "incompatible split tracks" || row.layout == "split albums" || row.layout == "duplicate tracks" {
						require.Equal(t, "Partially in library", library.Status)
					}
					releaseLinkUnavailable := row.release && (row.albumIdentity == "conflicting" || row.albumIdentity == "ambiguous" || row.albumIdentity == "absent")
					if basis != "unresolved" && !releaseLinkUnavailable {
						address, err := url.Parse(library.NativeURL)
						require.NoError(t, err)
						require.Nil(t, address.User)
						require.Empty(t, address.RawQuery)
						require.Contains(t, address.EscapedFragment(), "/server/current-machine/details?key=%2Flibrary%2Fmetadata%2F")
					} else {
						require.Empty(t, library.NativeURL)
					}
				}
			}
			require.ElementsMatch(t, serverIDs, actualIDs)
			for _, secret := range []string{"plex-secret", "url-secret", "password"} {
				require.NotContains(t, w.Body.String(), secret)
			}
		})
	}
}
