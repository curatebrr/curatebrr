// SPDX-License-Identifier: GPL-2.0-or-later

package compare

import (
	"encoding/json/v2"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
)

func TestCatalogCompareRecordsPlexGUIDs(t *testing.T) {
	for _, series := range []bool{false, true} {
		for _, scenario := range []string{"fixed match", "legacy", "ambiguous", "shared GUID"} {
			t.Run(fmt.Sprintf("series=%v/%s", series, scenario), func(t *testing.T) {
				f := newCompareFixture(t, nil, nil, nil, nil)
				require.NoError(t, f.db.DeleteConnection(t.Context(), f.server.ID))
				identity, external, kind := "tmdb:7", "tmdb://7", "movie"
				if series {
					identity, external, kind = "tvdb:7", "tvdb://7", "show"
				}
				reads := 0
				upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					reads++
					assert.Equal(t, http.MethodGet, r.Method)
					assert.Equal(t, "1", r.URL.Query().Get("includeGuids"))
					guid := "plex://" + kind + "/fixed"
					if scenario == "legacy" {
						guid = "legacy://7"
					}
					item := map[string]any{"ratingKey": "ephemeral-key", "guid": guid, "Guid": []map[string]string{{"id": external}}, "Media": []any{map[string]any{"Part": []any{map[string]any{"file": "/media/movie.mkv", "size": 123}}}}}
					items := []any{item}
					switch {
					case series && r.URL.Path == "/library/sections/chosen/all":
						items = []any{map[string]any{"grandparentRatingKey": "parent", "Media": item["Media"]}}
						if scenario == "ambiguous" || scenario == "shared GUID" {
							items = append(items, map[string]any{"grandparentRatingKey": "other-parent"})
						}
					case r.URL.Path == "/library/metadata/other-parent":
						if scenario != "shared GUID" {
							item["guid"] = "plex://show/other"
						}
					case !series && (scenario == "ambiguous" || scenario == "shared GUID"):
						otherGUID := "plex://movie/other"
						if scenario == "shared GUID" {
							otherGUID = guid
						}
						items = append(items, map[string]any{"ratingKey": "other", "guid": otherGUID, "Guid": item["Guid"]})
					}
					data, err := json.Marshal(map[string]any{"MediaContainer": map[string]any{"size": len(items), "Metadata": items}})
					assert.NoError(t, err)
					_, err = w.Write(data)
					assert.NoError(t, err)
				}))
				defer upstream.Close()
				var err error
				server, err := f.db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Refreshes: true}, Kind: "plex", URL: upstream.URL, Libraries: []store.Library{{ID: "chosen", Type: kind, Paths: []string{"/media"}}}, SelectedLibraries: []string{"chosen"}}, "token")
				require.NoError(t, err)
				require.NoError(t, f.db.RecordPlexGUIDs(t.Context(), server.ID, []store.PlexGUID{{LibraryID: "chosen", Identity: identity, GUID: "plex://" + kind + "/old"}}, f.now))
				s := f.service()

				s.transport = plexCompareTransport{plexHost: upstream.Listener.Addr().String(), arr: f}
				require.NoError(t, s.Tick(t.Context()))
				expectedReads := 1
				if series {
					expectedReads = 2
					if scenario == "ambiguous" || scenario == "shared GUID" {
						expectedReads = 3
					}
				}
				require.Equal(t, expectedReads, reads)
				guid, err := f.db.PlexGUID(t.Context(), server.ID, "chosen", identity)
				require.NoError(t, err)
				if scenario == "fixed match" {
					require.Equal(t, "plex://"+kind+"/fixed", guid)
				} else {
					require.Empty(t, guid)
				}
			})
		}
	}
}

type plexCompareTransport struct {
	plexHost string
	arr      *compareFixture
}

func (p plexCompareTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Host == p.plexHost {
		return http.DefaultTransport.RoundTrip(r)
	}
	return p.arr.RoundTrip(r)
}
