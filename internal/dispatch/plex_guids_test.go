// SPDX-License-Identifier: GPL-2.0-or-later

package dispatch_test

import (
	"encoding/json/v2"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/dispatch"
	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
)

func TestConfirmationRecordsPlexGUIDs(t *testing.T) {
	for _, series := range []bool{false, true} {
		for _, scenario := range []string{"matched", "path only", "legacy", "ambiguous", "shared GUID", "episode path", "episode fixed", "episode conflict", "episode copies", "episode legacy"} {
			if !series && strings.HasPrefix(scenario, "episode") {
				continue
			}
			t.Run(fmt.Sprintf("series=%v/%s", series, scenario), func(t *testing.T) {
				f := newAcceptanceFixture(t, "plex", time.Hour)
				identity, external, kind := "tmdb:7", "tmdb://7", "movie"
				if series {
					identity, external, kind = "tvdb:7", "tvdb://7", "show"
					var err error
					f.source, err = f.db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Refreshes: true}, Kind: "sonarr", URL: "http://arr.invalid"}, "key")
					require.NoError(t, err)
				}
				guid := "plex://" + kind + "/current"
				reads := 0
				if scenario == "episode fixed" {
					guid = "plex://show/fixed"
				}
				upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.URL.Path == "/library/sections/movies/refresh" {
						w.WriteHeader(200)
						return
					}
					reads++
					assert.Equal(t, "1", r.URL.Query().Get("includeGuids"))
					items := []any{}
					item := map[string]any{"ratingKey": "never-store-this-key", "guid": guid, "Guid": []map[string]string{{"id": external}}}
					if scenario == "path only" {
						delete(item, "Guid")
					}
					if scenario == "legacy" {
						item["guid"] = "legacy://7"
					}
					part := []any{map[string]any{"Part": []any{map[string]any{"file": "/media/Movies/Old {tmdb-7}/movie.mkv", "size": 123}}}}
					if !series || r.URL.Query().Get("type") == "2" {
						if !series {
							item["Media"] = part
						}
						items = append(items, item)
						if scenario == "ambiguous" || scenario == "shared GUID" {
							otherGUID := "plex://" + kind + "/other"
							if scenario == "shared GUID" {
								otherGUID = guid
							}
							items = append(items, map[string]any{"ratingKey": "another-key", "guid": otherGUID, "Guid": []map[string]string{{"id": external}}, "Media": part})
						}
					}
					if strings.HasPrefix(scenario, "episode") && r.URL.Query().Get("type") == "4" {
						parentGUID := guid
						if scenario == "episode legacy" {
							parentGUID = "legacy://show"
						}
						items = []any{map[string]any{"ratingKey": "episode1", "grandparentRatingKey": "show1", "grandparentGuid": parentGUID, "Media": part}, map[string]any{"ratingKey": "episode2", "grandparentRatingKey": "show1", "grandparentGuid": parentGUID, "Media": part}}
						if scenario == "episode conflict" {
							items = append(items, map[string]any{"ratingKey": "episode3", "grandparentRatingKey": "show1", "grandparentGuid": "plex://show/other", "Media": part})
						}
						if scenario == "episode copies" {
							items = append(items, map[string]any{"ratingKey": "episode3", "grandparentRatingKey": "show2", "grandparentGuid": parentGUID, "Media": part})
						}
					}
					if r.URL.Path == "/library/metadata/never-store-this-key/allLeaves" || r.URL.Path == "/library/metadata/another-key/allLeaves" {
						items = []any{map[string]any{"Media": part}}
					}
					data, err := json.Marshal(map[string]any{"MediaContainer": map[string]any{"size": len(items), "Metadata": items}})
					assert.NoError(t, err)
					_, err = w.Write(data)
					assert.NoError(t, err)
				}))
				defer upstream.Close()
				servers, err := f.db.Connections(t.Context())
				require.NoError(t, err)
				var server store.Connection
				for _, c := range servers {
					if c.Kind == "plex" {
						server = c
					}
				}
				server.URL = upstream.URL
				server.Libraries[0].Type = kind
				server, err = f.db.UpdateConnection(t.Context(), server, nil)
				require.NoError(t, err)
				require.NoError(t, f.db.RecordPlexGUIDs(t.Context(), server.ID, []store.PlexGUID{{LibraryID: "movies", Identity: identity, GUID: "plex://" + kind + "/old"}}, f.now))
				f.service = dispatch.New(f.db, 2*time.Minute, zerolog.Nop(), nil, dispatch.WithAnchorPath(f.anchor), dispatch.WithClock(func() time.Time { return f.now }))
				title := f.title()
				title.ExternalID = identity
				f.save(t, 1, "downloadFolderImported", title, map[string]any{"data": map[string]string{"importedPath": title.Files[0].Path}})
				f.dispatch(t)
				f.now = f.now.Add(time.Hour)
				require.NoError(t, f.service.Pass(t.Context(), f.now))
				expectedReads := 1
				if series && !strings.HasPrefix(scenario, "episode") {
					expectedReads = 3
					switch scenario {
					case "path only":
						expectedReads = 2
					case "ambiguous", "shared GUID":
						expectedReads = 4
					}
				}
				require.Equal(t, expectedReads, reads)
				observed, err := f.db.PlexGUID(t.Context(), server.ID, "movies", identity)
				require.NoError(t, err)
				switch scenario {
				case "matched", "episode path", "episode fixed":
					require.Equal(t, guid, observed)
				case "path only":
					require.Equal(t, "plex://"+kind+"/old", observed)
				default:
					require.Empty(t, observed)
				}
			})
		}
	}
}

func TestAlbumConfirmationRecordsPlexGUID(t *testing.T) {
	for _, scenario := range []string{"fixed match", "legacy", "distinct copies", "shared GUID"} {
		t.Run(scenario, func(t *testing.T) {
			f := newAlbumFixture(t, true, 2)
			connections, err := f.db.Connections(t.Context())
			require.NoError(t, err)
			var server store.Connection
			for _, c := range connections {
				if c.Kind == "plex" {
					server = c
				}
			}
			identity := "mbid:" + importedGroup
			require.NoError(t, f.db.RecordPlexGUIDs(t.Context(), server.ID, []store.PlexGUID{{LibraryID: "music", Identity: identity, GUID: "plex://album/old"}}, f.now))
			f.plex.guid = "plex://album/fixed"
			if scenario == "legacy" {
				f.plex.guid = "legacy://album"
			}
			if scenario == "distinct copies" || scenario == "shared GUID" {
				f.plex.secondGUID = "plex://album/other"
				if scenario == "shared GUID" {
					f.plex.secondGUID = f.plex.guid
				}
			}
			before := len(f.plex.seen())
			f.now = f.now.Add(time.Hour)
			_, err = f.service.CheckAlbums(t.Context(), f.now)
			require.NoError(t, err)
			require.Len(t, f.confirmations(t), 1)
			require.Equal(t, 2, len(f.plex.seen())-before)
			guid, err := f.db.PlexGUID(t.Context(), server.ID, "music", identity)
			require.NoError(t, err)
			if scenario == "fixed match" || scenario == "distinct copies" {
				require.Equal(t, "plex://album/fixed", guid)
			} else {
				require.Empty(t, guid)
			}
		})
	}
}
