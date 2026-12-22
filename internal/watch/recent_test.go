// SPDX-License-Identifier: GPL-2.0-or-later

package watch

import (
	"encoding/json/v2"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
	"github.com/curatebrr/curatebrr/internal/store/storetest"
)

func recentService(t *testing.T, handler http.HandlerFunc, libraryType string) (*Service, string) {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	db, err := storetest.Open(t.Context(), filepath.Join(t.TempDir(), "recent.db"))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	var plexID string
	for _, kind := range []string{"plex", "silo"} {
		c, err := db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Playback: true, RecentlyAdded: true},
			Kind: kind, URL: server.URL, SelectedLibraries: []string{"selected"},
			Libraries: []store.Library{
				{ID: "selected", Type: libraryType, Paths: []string{"/media"}},
				{ID: "private", Type: libraryType, Paths: []string{"/other"}},
			},
		}, "fake")
		require.NoError(t, err)
		if kind == "plex" {
			plexID = c.ID
		}
	}
	return New(db, zerolog.Nop(), nil), plexID
}

func TestRecentlyAddedShowIdentity(t *testing.T) {
	for _, tc := range []struct {
		name         string
		ambiguous    bool
		count, reads int
	}{
		{"learn once across episodes and loads", false, 2, 1},
		{"ambiguous GUID stays separate", true, 3, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var reads atomic.Int32
			s, id := recentService(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/v2/catalog":
					_, _ = fmt.Fprint(w, `{"items":[{"content_id":"episode-tvdb-42-2-7","type":"episode"}]}`)
				case "/library/metadata/10":
					reads.Add(1)
					_, _ = fmt.Fprint(w, `{"MediaContainer":{"Metadata":[{"ratingKey":"10","type":"show","guid":"plex://show/a","Guid":[{"id":"tvdb://42"}]}]}}`)
				default:
					_, _ = fmt.Fprint(w, `{"MediaContainer":{"Metadata":[{"ratingKey":"1","type":"episode","grandparentGuid":"plex://show/a","grandparentRatingKey":"10","parentIndex":2,"index":7},{"ratingKey":"2","type":"episode","grandparentGuid":"plex://show/a","grandparentRatingKey":"10","parentIndex":2,"index":8}]}}`)
				}
			}, "show")
			if tc.ambiguous {
				require.NoError(t, s.db.RecordPlexGUIDs(t.Context(), id, []store.PlexGUID{{LibraryID: "selected", Identity: "tvdb:42", GUID: "plex://show/a"}, {LibraryID: "selected", Identity: "tvdb:43", GUID: "plex://show/a"}}, time.Now()))
			}
			for range 2 {
				items, unavailable, err := s.RecentlyAdded(t.Context(), "episode")
				require.NoError(t, err)
				require.Empty(t, unavailable)
				require.Len(t, items, tc.count)
				if !tc.ambiguous {
					for _, item := range items {
						assert.Equal(t, new(int64(42)), item.TVDBID)
						if *item.EpisodeNumber == 7 {
							assert.ElementsMatch(t, []string{"silo", "plex"}, item.Servers)
						}
					}
				}
			}
			assert.EqualValues(t, tc.reads, reads.Load())
		})
	}
}

func TestRecentlyAddedOutsidePage(t *testing.T) {
	for _, tc := range []struct{ name, library, kind, silo, plex string }{
		{"movie", "movie", "movie", "movie-tmdb-4", `{"type":"movie","ratingKey":"21","addedAt":1700000000,"guid":"plex://movie/a","Guid":[{"id":"tmdb://4"}]}`},
		{"episode", "show", "episode", "episode-tvdb-42-2-7", `{"type":"episode","ratingKey":"21","addedAt":1700000000,"grandparentGuid":"plex://show/a","parentIndex":2,"index":7}`},
	} {
		for _, other := range []struct {
			server  string
			matches bool
		}{{"plex", true}, {"silo", true}, {"plex", false}, {"silo", false}} {
			older := other.server
			t.Run(fmt.Sprintf("%s older on %s match=%t", tc.name, older, other.matches), func(t *testing.T) {
				var reads atomic.Int32
				s, id := recentService(t, func(w http.ResponseWriter, r *http.Request) {
					reads.Add(1)
					q := r.URL.Query()
					switch {
					case r.URL.Path == "/api/v2/catalog":
						if older == "plex" {
							_, _ = fmt.Fprintf(w, `{"items":[{"content_id":%q,"type":%q,"added_at":"2026-12-12T13:00:00Z"}]}`, tc.silo, tc.kind)
							return
						}
						rows := make([]map[string]string, 20)
						for i := range rows {
							rows[i] = map[string]string{"type": tc.kind, "content_id": strconv.Itoa(i)}
						}
						assert.NoError(t, json.MarshalWrite(w, map[string]any{"items": rows}))
					case r.URL.Path == "/api/v2/catalog/items/"+tc.silo:
						path := "/media/other.mkv"
						if !other.matches {
							path = "/other/other.mkv"
						}
						_, _ = fmt.Fprintf(w, `{"content_id":%q,"type":%q,"versions":[{"file_path":%q}]}`, tc.silo, tc.kind, path)
					case q.Get("X-Plex-Container-Size") == "20" && older == "plex":
						rows := make([]map[string]string, 20)
						for i := range rows {
							rows[i] = map[string]string{"type": tc.kind, "ratingKey": strconv.Itoa(i)}
						}
						assert.NoError(t, json.MarshalWrite(w, map[string]any{"MediaContainer": map[string]any{"Metadata": rows}}))
					default:
						if older == "plex" {
							assert.Equal(t, "/library/sections/selected/all", r.URL.Path)
							if tc.kind == "movie" {
								assert.Equal(t, "tmdb://4", q.Get("guid"))
							} else {
								assert.Equal(t, "2", q.Get("season.index"))
								assert.Equal(t, "7", q.Get("episode.index"))
							}
						}
						response := tc.plex
						if older == "plex" && !other.matches {
							response = strings.NewReplacer("tmdb://4", "tmdb://5", "plex://show/a", "plex://show/b").Replace(response)
						}
						_, _ = fmt.Fprintf(w, `{"MediaContainer":{"Metadata":[%s]}}`, response)
					}
				}, tc.library)
				require.NoError(t, s.db.RecordPlexGUIDs(t.Context(), id, []store.PlexGUID{{LibraryID: "selected", Identity: "tvdb:42", GUID: "plex://show/a"}}, time.Now()))
				items, unavailable, err := s.RecentlyAdded(t.Context(), tc.kind)
				require.NoError(t, err)
				require.Empty(t, unavailable)
				require.Len(t, items, 20)
				if other.matches {
					assert.ElementsMatch(t, []string{"silo", "plex"}, items[0].Servers)
				} else {
					assert.NotContains(t, items[0].Servers, older)
				}
				assert.EqualValues(t, 3, reads.Load())
			})
		}
	}
}

func TestRecentlyAddedMultiplePlexSections(t *testing.T) {
	var lookups atomic.Int32
	s, id := recentService(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/catalog":
			_, _ = fmt.Fprint(w, `{"items":[{"content_id":"movie-tmdb-4","type":"movie","title":"Arrival","added_at":"2026-12-12T13:00:00Z"},{"content_id":"movie-tmdb-5","type":"movie","title":"Private","added_at":"2026-12-12T12:00:00Z"}]}`)
		case "/library/all":
			lookups.Add(1)
			switch r.URL.Query().Get("title") {
			case "Arrival":
				_, _ = fmt.Fprint(w, `{"MediaContainer":{"Metadata":[{"librarySectionID":2,"ratingKey":"41","type":"movie","guid":"tmdb://4"}]}}`)
			case "Private":
				_, _ = fmt.Fprint(w, `{"MediaContainer":{"Metadata":[{"librarySectionID":3,"ratingKey":"51","type":"movie","guid":"tmdb://5"}]}}`)
			}
		default:
			if r.URL.Query().Get("sort") != "addedAt:desc" {
				_, _ = fmt.Fprint(w, `{"MediaContainer":{"size":0}}`)
				return
			}
			rows := make([]map[string]string, 20)
			for i := range rows {
				rows[i] = map[string]string{"type": "movie", "ratingKey": strconv.Itoa(i)}
			}
			assert.NoError(t, json.MarshalWrite(w, map[string]any{"MediaContainer": map[string]any{"Metadata": rows}}))
		}
	}, "movie")
	ctx := t.Context()
	c, err := s.db.Connection(ctx, id)
	require.NoError(t, err)
	c.Libraries = []store.Library{{ID: "1", Type: "movie"}, {ID: "2", Type: "movie"}, {ID: "3", Type: "movie"}}
	c.SelectedLibraries = []string{"1", "2"}
	_, err = s.db.UpdateConnection(ctx, c, nil)
	require.NoError(t, err)
	items, unavailable, err := s.RecentlyAdded(ctx, "movie")
	require.NoError(t, err)
	require.Empty(t, unavailable)
	require.Len(t, items, 20)
	assert.ElementsMatch(t, []string{"silo", "plex"}, items[0].Servers)
	assert.Equal(t, []string{"silo"}, items[1].Servers)
	assert.EqualValues(t, 2, lookups.Load())
}
