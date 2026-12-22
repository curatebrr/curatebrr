// SPDX-License-Identifier: GPL-2.0-or-later

package api_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
)

func TestRadarrMinimumAvailability(t *testing.T) {
	for _, availability := range []string{"", "announced", "inCinemas", "released"} {
		t.Run(availability, func(t *testing.T) {
			var added map[string]any
			f := newMovieAPI(t, requestTransport(func(r *http.Request) (*http.Response, error) {
				if r.URL.Path == "/base/api/v3/movie/lookup" {
					require.Equal(t, "GET", r.Method)
					require.Equal(t, "tmdb:329865", r.URL.Query().Get("term"))
					return radarrResponse(200, `[{"tmdbId":1,"title":"Another movie","year":2000},{"tmdbId":329865,"title":"Arrival","year":2016}]`), nil
				}
				require.Equal(t, "/base/api/v3/movie", r.URL.Path)
				if r.Method == "GET" {
					return radarrResponse(200, `[]`), nil
				}
				require.NoError(t, json.NewDecoder(r.Body).Decode(&added))
				if title, _ := added["title"].(string); title == "" {
					return radarrResponse(500, `{"message":"Object reference not set to an instance of an object."}`), nil
				}
				return radarrResponse(201, `{"id":31,"tmdbId":329865,"title":"Arrival"}`), nil
			}))
			defaults := map[string]any{"qualityProfileId": 4, "rootFolderPath": "/movies"}
			if availability != "" {
				defaults["minimumAvailability"] = availability
			}
			saved := f.call("PUT", "/api/requests/defaults?connectionId="+f.connection.ID, defaults, true)
			require.Equal(t, 200, saved.Code, saved.Body.String())
			response := f.call("POST", "/api/requests", map[string]any{"connectionId": f.connection.ID, "tmdbId": 329865}, true)
			require.Equal(t, 201, response.Code, response.Body.String())
			want := availability
			if want == "" {
				want = "inCinemas"
			}
			require.Equal(t, want, added["minimumAvailability"])
			require.EqualValues(t, 4, added["qualityProfileId"])
			require.Equal(t, "/movies", added["rootFolderPath"])
			require.Equal(t, "Arrival", added["title"])
			require.EqualValues(t, 2016, added["year"])
		})
	}
}

func TestRequestDefaultsValidation(t *testing.T) {
	f := newMovieAPI(t, requestTransport(func(_ *http.Request) (*http.Response, error) {
		t.Fatal("validation must not call upstream")
		return nil, nil
	}))
	for _, kind := range []string{"radarr", "sonarr", "lidarr"} {
		c, err := f.db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Requests: true, Refreshes: true}, Kind: kind, Name: kind, URL: "http://arr.invalid"}, "secret")
		require.NoError(t, err)
		for _, row := range []struct {
			field   string
			value   any
			allowed bool
		}{
			{"minimumAvailability", "announced", kind == "radarr"},
			{"minimumAvailability", "", kind == "radarr"},
			{"minimumAvailability", "tba", false},
			{"anime", map[string]any{"qualityProfileId": 0, "rootFolderPath": ""}, kind == "sonarr"},
			{"anime", map[string]any{"unknown": 1}, false},
			{"anime", map[string]any{"qualityProfileId": -1, "rootFolderPath": ""}, false},
			{"unknown", true, false},
		} {
			body := map[string]any{"qualityProfileId": 4, "rootFolderPath": "/titles", row.field: row.value}
			response := f.call("PUT", "/api/requests/defaults?connectionId="+c.ID, body, true)
			want := 400
			if row.allowed {
				want = 200
			}
			require.Equal(t, want, response.Code, "%s %s: %s", kind, row.field, response.Body.String())
		}
	}
	for _, input := range []map[string]any{
		{"tmdbId": 1, "seriesType": "anime"},
		{"artistMbid": "artist", "seriesType": "anime"},
		{"tvdbId": 1, "allSeasons": true, "seriesType": "unknown"},
		{"tvdbId": 1, "allSeasons": true, "seriesType": ""},
	} {
		input["connectionId"] = f.connection.ID
		response := f.call("POST", "/api/requests", input, true)
		require.Equal(t, 400, response.Code, response.Body.String())
	}
}

func TestSeriesWithoutResolvedTarget(t *testing.T) {
	upstream := newSonarrFixture(t, false, "standard")
	upstream.series.Genres = []string{"Anime"}
	f := seriesAPI(t, upstream)
	response := f.call("POST", "/api/requests", map[string]any{"connectionId": f.connection.ID, "tvdbId": 1234, "seasons": []int{2}}, true)
	require.Equal(t, 400, response.Code, response.Body.String())
	require.Contains(t, response.Body.String(), "choose a quality profile and root folder")
	require.Zero(t, upstream.adds)
}
