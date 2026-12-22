// SPDX-License-Identifier: GPL-2.0-or-later

package api_test

import (
	"database/sql"
	"encoding/json/v2"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
)

func TestPlexGUIDLinkResolution(t *testing.T) {
	// Shows take the movie path with another Plex type; TestPlexGUIDLinkRequestCounts covers that type.
	for _, kind := range []string{"movie", "album"} {
		for _, scenario := range []string{"missing row", "stored", "stale", "duplicate", "legacy", "outage", "GUID error", "missing title", "shared GUID", "uncached copies", "write failure", "wrong GUID", "identity mismatch"} {
			if kind == "album" && scenario == "identity mismatch" {
				continue
			}
			t.Run(kind+"/"+scenario, func(t *testing.T) {
				reads, filtered, walked := 0, 0, 0
				identity, external, plexType := "tmdb:603", "tmdb://603", "1"
				if kind == "album" {
					identity, external, plexType = "mbid:22222222-2222-4222-8222-222222222222", "mbid://22222222-2222-4222-8222-222222222222", "9"
				}
				guid := "plex://" + kind + "/current"
				upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					reads++
					assert.Equal(t, http.MethodGet, r.Method)
					if r.URL.Path == "/identity" {
						fmt.Fprint(w, `{"MediaContainer":{"machineIdentifier":"machine"}}`)
						return
					}
					assert.Equal(t, "/library/sections/chosen/all", r.URL.Path)
					assert.Equal(t, plexType, r.URL.Query().Get("type"))
					assert.Equal(t, "1", r.URL.Query().Get("includeGuids"))
					item := map[string]any{"ratingKey": "current-key", "guid": guid, "Guid": []map[string]string{{"id": external}}, "type": kind, "title": "Album", "parentTitle": "Artist"}
					if scenario == "legacy" {
						item["guid"] = "com.plexapp.agents.legacy://603"
					}
					items := []any{item}
					if filter := r.URL.Query().Get("guid"); filter != "" {
						filtered++
						if scenario == "outage" || scenario == "GUID error" {
							w.WriteHeader(503)
							return
						}
						// Plex answers the current GUID normally once the link has healed to it.
						old := filter != guid
						if (scenario == "stale" && old) || scenario == "missing title" {
							items = nil
						}
						if scenario == "identity mismatch" && old {
							item["guid"] = "plex://" + kind + "/old"
							item["Guid"] = []map[string]string{{"id": "tmdb://99999"}}
						}
						if scenario == "wrong GUID" {
							item["guid"] = "plex://" + kind + "/other"
						}
					} else {
						walked++
						if scenario == "outage" {
							w.WriteHeader(503)
							return
						}
						if scenario == "missing title" {
							items = nil
						}
					}
					if scenario == "duplicate" || scenario == "shared GUID" || scenario == "uncached copies" {
						other := map[string]any{"ratingKey": "edition-key", "guid": guid, "Guid": []map[string]string{{"id": external}}, "type": kind, "title": "Album", "parentTitle": "Artist"}
						if kind == "album" && scenario == "duplicate" {
							delete(item, "Guid")
							delete(other, "Guid")
						}
						items = append(items, other)
					}
					data, err := json.Marshal(map[string]any{"MediaContainer": map[string]any{"size": len(items), "Metadata": items}})
					assert.NoError(t, err)
					_, err = w.Write(data)
					assert.NoError(t, err)
				}))
				defer upstream.Close()
				f := newMovieAPI(t, nil)
				libraryType := kind
				if kind == "album" {
					libraryType = "artist"
				}
				server, err := f.db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Refreshes: true}, Kind: "plex", URL: upstream.URL, Libraries: []store.Library{{ID: "chosen", Type: libraryType, Paths: []string{"/media"}}}, SelectedLibraries: []string{"chosen"}}, "token")
				require.NoError(t, err)
				link := plexGUIDTestLink(t, f, server, identity, kind)
				stored := guid
				if scenario == "stale" || scenario == "identity mismatch" {
					stored = "plex://" + kind + "/old"
				}
				if scenario != "missing row" && scenario != "uncached copies" {
					require.NoError(t, f.db.RecordPlexGUIDs(t.Context(), server.ID, []store.PlexGUID{{LibraryID: "chosen", Identity: identity, GUID: stored}}, time.Now()))
				}
				if scenario == "write failure" {
					seed, err := sql.Open("sqlite", f.path)
					require.NoError(t, err)
					defer seed.Close()
					_, err = seed.ExecContext(t.Context(), `CREATE TRIGGER fail_guid_write BEFORE INSERT ON plex_guids BEGIN SELECT RAISE(FAIL, 'write failed'); END`)
					require.NoError(t, err)
					require.NoError(t, f.db.RecordPlexGUIDs(t.Context(), server.ID, []store.PlexGUID{{LibraryID: "chosen", Identity: identity}}, time.Now()))
				}
				digest := f.call("GET", "/api/activity?since=2026-01-01T00:00:00Z", nil, true)
				require.Equal(t, 200, digest.Code, digest.Body.String())
				require.Zero(t, reads)
				result := f.call("GET", link, nil, true)
				if ((scenario == "shared GUID" || scenario == "uncached copies") && kind != "album") || scenario == "missing title" || scenario == "duplicate" || scenario == "outage" {
					require.Equal(t, 404, result.Code, result.Body.String())
					require.Empty(t, result.Header().Get("Location"))
				} else {
					require.Equal(t, 302, result.Code, result.Body.String())
					require.Equal(t, upstream.URL+"/web/index.html#!/server/machine/details?key=%2Flibrary%2Fmetadata%2Fcurrent-key", result.Header().Get("Location"))
				}
				if scenario == "stored" {
					require.Equal(t, 2, reads)
					require.Zero(t, walked)
				}
				if scenario == "outage" {
					require.Equal(t, 2, reads)
					require.Equal(t, 1, walked)
				}
				if scenario == "stale" || scenario == "duplicate" || scenario == "wrong GUID" || scenario == "identity mismatch" {
					require.Equal(t, 1, filtered)
					require.Equal(t, 1, walked)
				}
				if scenario == "write failure" || scenario == "missing row" {
					require.Equal(t, 2, reads)
				}
				if scenario == "legacy" {
					require.Equal(t, 3, reads)
				}
				if scenario == "GUID error" {
					require.Equal(t, 3, reads)
					require.Equal(t, 1, walked)
				}
				if scenario == "shared GUID" || scenario == "uncached copies" || scenario == "missing title" {
					firstReads := reads
					expected := 1
					if kind == "album" && scenario != "missing title" {
						expected = 2
					}
					firstExpected := expected + 1
					if scenario == "uncached copies" {
						firstExpected = expected
					}
					require.Equal(t, firstExpected, firstReads)
					for range 2 {
						reads = 0
						again := f.call("GET", link, nil, true)
						require.Equal(t, result.Code, again.Code)
						require.Equal(t, result.Header().Get("Location"), again.Header().Get("Location"))
						require.Equal(t, expected, reads)
					}
				}
				// The next follow shows what the first one cached: a stored GUID is
				// read with a filtered request and no walk, an empty one walks.
				switch scenario {
				case "missing row", "stale", "identity mismatch":
					filtered, walked = 0, 0
					again := f.call("GET", link, nil, true)
					require.Equal(t, 302, again.Code, again.Body.String())
					require.Equal(t, 1, filtered)
					require.Zero(t, walked)
				case "legacy", "duplicate", "write failure":
					filtered, walked = 0, 0
					f.call("GET", link, nil, true)
					require.Zero(t, filtered)
					require.Equal(t, 1, walked)
				}
			})
		}
	}
}

// plexGUIDTestLink confirms an album in the store rather than through the
// dispatch album pass: each scenario's Plex answers are for following the
// link, and a confirmation read would also cache a GUID the scenario sets.
func plexGUIDTestLink(t *testing.T, f *movieAPI, server store.Connection, identity, kind string) string {
	t.Helper()
	if kind != "album" {
		return "/api/activity/open?" + url.Values{"connectionId": {server.ID}, "libraryId": {"chosen"}, "identity": {identity}}.Encode()
	}
	source, err := f.db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Requests: true, Refreshes: true}, Kind: "lidarr", Webhook: &store.WebhookCredentials{Username: "test", PasswordHash: "fixture"}, URL: "http://lidarr.invalid"}, "key")
	require.NoError(t, err)
	group := strings.TrimPrefix(identity, "mbid:")
	at := time.Now()
	payload := []byte(`{"album":{"mbId":"` + group + `","title":"Album"},"artist":{"mbId":"artist","name":"Artist"}}`)
	require.NoError(t, f.db.SaveLidarrWebhook(t.Context(), source, store.ArrEvent{Type: "Download", Date: at, Payload: payload}, []string{"/media/Artist/Album"}))
	require.NoError(t, f.db.RecordAlbumRefreshSent(t.Context(), server, "/media/Artist/Album", at, at))
	checks, err := f.db.AlbumChecks(t.Context())
	require.NoError(t, err)
	require.Len(t, checks, 1)
	require.NoError(t, f.db.ConfirmAlbum(t.Context(), checks[0], at, 2, 2, store.AlbumMatch{LibraryID: "chosen"}))
	return "/api/activity/open?" + url.Values{"connectionId": {server.ID}, "lidarrId": {source.ID}, "identity": {group}}.Encode()
}

func TestPlexGUIDLinkRequestCounts(t *testing.T) {
	for _, kind := range []string{"movie", "show", "album"} {
		t.Run(kind, func(t *testing.T) {
			identity, external, plexType := "tmdb:603", "tmdb://603", "1"
			if kind == "show" {
				identity, external, plexType = "tvdb:603", "tvdb://603", "2"
			}
			if kind == "album" {
				identity, external, plexType = "mbid:22222222-2222-4222-8222-222222222222", "mbid://22222222-2222-4222-8222-222222222222", "9"
			}
			guid := "plex://" + kind + "/current"
			reads, filtered, walked := 0, 0, 0
			lateAlbum := false
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				reads++
				if r.URL.Path == "/identity" {
					fmt.Fprint(w, `{"MediaContainer":{"machineIdentifier":"machine"}}`)
					return
				}
				assert.Equal(t, "/library/sections/chosen/all", r.URL.Path)
				assert.Equal(t, plexType, r.URL.Query().Get("type"))
				item := map[string]any{"ratingKey": "current-key", "guid": guid, "Guid": []map[string]string{{"id": external}}, "type": kind, "title": "Album", "parentTitle": "Artist"}
				items := []any{item}
				total, offset := 1, 0
				if filter := r.URL.Query().Get("guid"); filter != "" {
					filtered++
					assert.Equal(t, guid, filter)
				} else {
					walked++
					offset, _ = strconv.Atoi(r.URL.Query().Get("X-Plex-Container-Start"))
					total = 501
					items = nil
					for i := offset; i < min(offset+500, total); i++ {
						target := i == 500
						if kind == "album" && !lateAlbum {
							target = i == 0
						}
						if target {
							items = append(items, item)
						} else {
							title := "Other"
							if kind == "album" {
								title = "Album"
							}
							items = append(items, map[string]any{"ratingKey": strconv.Itoa(i), "guid": "plex://" + kind + "/other-" + strconv.Itoa(i), "type": kind, "title": title, "parentTitle": "Other artist " + strconv.Itoa(i)})
						}
					}
				}
				data, err := json.Marshal(map[string]any{"MediaContainer": map[string]any{"size": len(items), "offset": offset, "totalSize": total, "Metadata": items}})
				assert.NoError(t, err)
				_, err = w.Write(data)
				assert.NoError(t, err)
			}))
			defer upstream.Close()
			f := newMovieAPI(t, nil)
			libraryType := kind
			if kind == "album" {
				libraryType = "artist"
			}
			server, err := f.db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Refreshes: true}, Kind: "plex", URL: upstream.URL, Libraries: []store.Library{{ID: "chosen", Type: libraryType, Paths: []string{"/media"}}}, SelectedLibraries: []string{"chosen"}}, "token")
			require.NoError(t, err)
			link := plexGUIDTestLink(t, f, server, identity, kind)
			baseline := 3
			if kind == "album" {
				baseline = 2
			}
			for _, cached := range []bool{false, true} {
				observed := ""
				if cached {
					observed = guid
				}
				require.NoError(t, f.db.RecordPlexGUIDs(t.Context(), server.ID, []store.PlexGUID{{LibraryID: "chosen", Identity: identity, GUID: observed}}, time.Now()))
				reads, filtered, walked = 0, 0, 0
				result := f.call("GET", link, nil, true)
				require.Equal(t, 302, result.Code, result.Body.String())
				require.Contains(t, result.Header().Get("Location"), "current-key")
				expected := baseline
				if cached {
					expected = 2
					require.Equal(t, 1, filtered)
					require.Zero(t, walked)
				}
				require.Equal(t, expected, reads, "cached %v", cached)
			}
			if kind == "album" {
				lateAlbum = true
				require.NoError(t, f.db.RecordPlexGUIDs(t.Context(), server.ID, []store.PlexGUID{{LibraryID: "chosen", Identity: identity}}, time.Now()))
				reads = 0
				result := f.call("GET", link, nil, true)
				require.Equal(t, 404, result.Code)
				require.Equal(t, 1, reads, "existing album fallback cannot read page 2 within its one-read budget")
				require.NoError(t, f.db.RecordPlexGUIDs(t.Context(), server.ID, []store.PlexGUID{{LibraryID: "chosen", Identity: identity, GUID: guid}}, time.Now()))
				reads = 0
				result = f.call("GET", link, nil, true)
				require.Equal(t, 302, result.Code)
				require.Equal(t, 2, reads)
			}
		})
	}
}

func TestPlexAlbumConfirmedCopyGUID(t *testing.T) {
	for _, shared := range []bool{false, true} {
		for _, listingReversed := range []bool{false, true} {
			t.Run(fmt.Sprintf("shared=%v/reversed=%v", shared, listingReversed), func(t *testing.T) {
				group := "22222222-2222-4222-8222-222222222222"
				guid := "plex://album/complete"
				reads, filtered := 0, 0
				reversed := listingReversed
				upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.URL.Path == "/api/v1/album" {
						fmt.Fprint(w, `[{"id":8,"title":"Album","foreignAlbumId":"`+group+`","statistics":{"totalTrackCount":2}}]`)
						return
					}
					reads++
					switch r.URL.Path {
					case "/identity":
						fmt.Fprint(w, `{"MediaContainer":{"machineIdentifier":"machine"}}`)
					case "/library/metadata/10/children":
						fmt.Fprint(w, `{"MediaContainer":{"size":1,"Metadata":[{"ratingKey":"101","type":"track","index":1,"parentIndex":1}]}}`)
					case "/library/metadata/20/children":
						fmt.Fprint(w, `{"MediaContainer":{"size":2,"Metadata":[{"ratingKey":"201","type":"track","index":1,"parentIndex":1},{"ratingKey":"202","type":"track","index":2,"parentIndex":1}]}}`)
					case "/library/sections/chosen/all":
						otherGUID := "plex://album/incomplete"
						if shared {
							otherGUID = guid
						}
						complete := map[string]any{"ratingKey": "20", "guid": guid, "type": "album", "title": "Album", "parentTitle": "Artist", "Guid": []map[string]string{{"id": "mbid://" + group}}}
						incomplete := map[string]any{"ratingKey": "10", "guid": otherGUID, "type": "album", "title": "Album", "parentTitle": "Artist", "Guid": []map[string]string{{"id": "mbid://" + group}}}
						items := []any{complete, incomplete}
						if reversed {
							items = []any{incomplete, complete}
						}
						if filter := r.URL.Query().Get("guid"); filter != "" {
							filtered++
							if filter != guid {
								items = nil
							} else if !shared {
								items = []any{complete}
							}
						}
						data, err := json.Marshal(map[string]any{"MediaContainer": map[string]any{"size": len(items), "Metadata": items}})
						assert.NoError(t, err)
						_, err = w.Write(data)
						assert.NoError(t, err)
					default:
						t.Errorf("unexpected Plex request %s", r.URL)
						w.WriteHeader(404)
					}
				}))
				defer upstream.Close()
				f := newMovieAPI(t, nil)
				server, err := f.db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Refreshes: true}, Kind: "plex", URL: upstream.URL, Libraries: []store.Library{{ID: "chosen", Type: "artist", Paths: []string{"/media"}}}, SelectedLibraries: []string{"chosen"}}, "token")
				require.NoError(t, err)
				source, err := f.db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Requests: true, Refreshes: true}, Kind: "lidarr", Webhook: &store.WebhookCredentials{Username: "test", PasswordHash: "fixture"}, URL: upstream.URL}, "key")
				require.NoError(t, err)
				at := time.Now()
				payload := []byte(`{"album":{"mbId":"` + group + `","title":"Album"},"artist":{"name":"Artist"}}`)
				require.NoError(t, f.db.SaveLidarrWebhook(t.Context(), source, store.ArrEvent{Type: "Download", Date: at, Payload: payload}, []string{"/media/Artist/Album"}))
				require.NoError(t, f.db.RecordAlbumRefreshSent(t.Context(), server, "/media/Artist/Album", at, at))
				// Album reads alternate between the copies, so the first two hourly
				// passes find incomplete copy 10 and the third confirms copy 20.
				for pass := range 3 {
					reads = 0
					confirmAlbums(t, f, at.Add(time.Duration(pass)*time.Hour))
					require.Equal(t, 2, reads, "each pass reads the album listing and one copy's tracks")
				}
				link := "/api/activity/open?" + url.Values{"connectionId": {server.ID}, "lidarrId": {source.ID}, "identity": {group}}.Encode()
				key := "20"
				reversed = !listingReversed
				if shared && reversed {
					key = "10"
				}
				// Confirmation stores copy 20's GUID unless another copy shares it.
				// A stored GUID is followed with a filtered read; none walks the listing.
				for range 2 {
					reads, filtered = 0, 0
					result := f.call("GET", link, nil, true)
					require.Equal(t, 302, result.Code, result.Body.String())
					require.Equal(t, upstream.URL+"/web/index.html#!/server/machine/details?key=%2Flibrary%2Fmetadata%2F"+key, result.Header().Get("Location"))
					require.Equal(t, 2, reads)
					if shared {
						require.Zero(t, filtered)
					} else {
						require.Equal(t, 1, filtered)
					}
				}
				if !shared {
					require.NoError(t, f.db.RecordPlexGUIDs(t.Context(), server.ID, []store.PlexGUID{{LibraryID: "chosen", Identity: "mbid:" + group, GUID: "plex://album/stale"}}, at))
					reads = 0
					result := f.call("GET", link, nil, true)
					require.Equal(t, 302, result.Code)
					fallbackKey := "20"
					if reversed {
						fallbackKey = "10"
					}
					require.Equal(t, upstream.URL+"/web/index.html#!/server/machine/details?key=%2Flibrary%2Fmetadata%2F"+fallbackKey, result.Header().Get("Location"))
					require.Equal(t, 3, reads)
					// Two copies of the release group leave no GUID to store, so the next follow walks.
					filtered = 0
					f.call("GET", link, nil, true)
					require.Zero(t, filtered)
				}
			})
		}
	}
}
