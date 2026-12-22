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

type requestTagCatalog struct {
	host, body    string
	reads, writes int
}

func (f *movieAPI) serveTags(host, path string) *requestTagCatalog {
	f.t.Helper()
	catalog := &requestTagCatalog{
		host: host,
		body: `[{"id":9,"label":"weekend"},{"id":2,"label":"shared"},{"id":5,"label":"family"}]`,
	}
	upstream := f.transport
	f.transport = requestTransport(func(r *http.Request) (*http.Response, error) {
		require.Equal(f.t, catalog.host, r.URL.Host)
		if r.URL.Path == path {
			require.Equal(f.t, "GET", r.Method)
			catalog.reads++
			return radarrResponse(200, catalog.body), nil
		}
		if r.Method != "GET" {
			catalog.writes++
		}
		return upstream.RoundTrip(r)
	})
	f.restart()
	return catalog
}

func newTagMovies(t *testing.T) (*movieRouting, *requestTagCatalog) {
	t.Helper()
	f := newMovieRouting(t)
	require.NoError(t, f.db.DeleteTMDBKey(t.Context()))
	require.NoError(t, f.db.SaveRequestRules(t.Context(), nil))
	upstream := f.transport
	f.transport = requestTransport(func(r *http.Request) (*http.Response, error) {
		if r.Method == "GET" && r.URL.Path == "/base/api/v3/movie" && f.managed[r.URL.Host] {
			require.Equal(t, "329865", r.URL.Query().Get("tmdbId"))
			data, err := json.Marshal([]map[string]any{{
				"id": 31, "tmdbId": 329865, "title": "Arrival", "hasFile": true, "tags": f.added["tags"],
			}})
			require.NoError(t, err)
			return radarrResponse(200, string(data)), nil
		}
		return upstream.RoundTrip(r)
	})
	return f, f.serveTags("radarr.invalid", "/base/api/v3/tag")
}

func (f *movieAPI) submitTaggedRequest(catalog *requestTagCatalog, rule store.RequestRule, input map[string]any) {
	t := f.t
	t.Helper()
	rule.Name = "Evening"
	rule.Choice = "Den"
	rule.Tags = []store.RequestTag{{ID: 2, Label: "shared"}, {ID: 5, Label: "family"}}
	f.setRoutes(rule)
	require.Equal(t, 1, catalog.reads)

	input["choice"] = rule.Choice
	input["tags"] = []store.RequestTag{{ID: 9, Label: "weekend"}, {ID: 2, Label: "shared"}}
	input["tagConnectionId"] = rule.ConnectionID
	input["tagGeneration"] = rule.ArrGeneration
	w := f.call("POST", "/api/requests/preview", input, true)
	require.Equal(t, 200, w.Code, w.Body.String())
	var preview struct {
		routingPreview
		Tags []store.RequestTag `json:"tags"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &preview))
	require.Empty(t, preview.Problem)
	require.NotEmpty(t, preview.RouteToken)
	require.Equal(t, rule.ConnectionID, preview.ConnectionID)
	require.Equal(t, []store.RequestTag{{ID: 2, Label: "shared"}, {ID: 5, Label: "family"}, {ID: 9, Label: "weekend"}}, preview.Tags)
	require.Equal(t, 2, catalog.reads)
	require.Zero(t, catalog.writes)

	input["routeToken"] = preview.RouteToken
	if rule.Kind == "tv" {
		input["seasons"] = []int{2}
	}
	w = f.call("POST", "/api/requests", input, true)
	require.Equal(t, 201, w.Code, w.Body.String())
	require.Equal(t, 3, catalog.reads)
	replay := f.call("POST", "/api/requests", input, true)
	if rule.Kind == "music" {
		require.Equal(t, 202, replay.Code, replay.Body.String())
	} else {
		require.Equal(t, 200, replay.Code, replay.Body.String())
	}
}

func TestRequestTagsNewAdds(t *testing.T) {
	t.Run("movie on second Radarr", func(t *testing.T) {
		f, catalog := newTagMovies(t)
		catalog.host = "uhd.invalid"
		f.submitTaggedRequest(catalog, store.RequestRule{Kind: "movie", ConnectionID: f.second.ID}, f.input)
		require.Equal(t, []string{"uhd.invalid"}, f.writes)
		require.Equal(t, []any{float64(2), float64(5), float64(9)}, f.added["tags"])
	})

	t.Run("series", func(t *testing.T) {
		server := newSonarrFixture(t, false, "standard")
		f := newMovieAPI(t, requestTransport(server.remote))
		tv, err := f.db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Requests: true}, Kind: "sonarr", Name: "TV", URL: "http://sonarr.invalid/base"}, "request-secret")
		require.NoError(t, err)
		source, err := f.db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Requests: true}, Kind: "sonarr", Name: "Other", URL: "http://other.invalid/base"}, "other-secret")
		require.NoError(t, err)
		catalog := f.serveTags("sonarr.invalid", "/base/api/v3/tag")
		f.submitTaggedRequest(catalog, store.RequestRule{Kind: "tv", ConnectionID: tv.ID,
			RequestTarget: store.RequestTarget{QualityProfileID: 4, RootFolderPath: "/tv"}},
			map[string]any{"connectionId": source.ID, "tvdbId": 1234, "seriesType": "standard"})
		require.Equal(t, 1, server.adds)
		require.Zero(t, server.writes)
		require.Equal(t, []int{2, 5, 9}, server.series.Tags)
	})

	for field, id := range map[string]string{"artistMbid": musicArtistID, "releaseGroupId": musicReleaseID} {
		t.Run(field, func(t *testing.T) {
			server := &musicRemote{t: t, releaseType: "Album", albumMissing: true}
			f, music := newMusicAPI(t, server)
			source, err := f.db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Requests: true}, Kind: "lidarr", Name: "Other", URL: "http://other.invalid/base"}, "other-secret")
			require.NoError(t, err)
			catalog := f.serveTags("lidarr.invalid", "/base/api/v1/tag")
			f.submitTaggedRequest(catalog, store.RequestRule{Kind: "music", ConnectionID: music.ID},
				map[string]any{"connectionId": source.ID, field: id})
			if field == "releaseGroupId" {
				require.Len(t, server.albumAdds, 1)
				require.Empty(t, server.artistAdds)
				require.NotContains(t, server.albumAdds[0], "tags")
			} else {
				require.Len(t, server.artistAdds, 1)
				require.Empty(t, server.albumAdds)
			}
			require.Equal(t, []any{float64(2), float64(5), float64(9)}, server.artist["tags"])
			require.Empty(t, server.artistUpdates)
		})
	}
}

func TestRequestTagsOnDemand(t *testing.T) {
	f, catalog := newTagMovies(t)
	f.setRoutes(store.RequestRule{Kind: "movie", Name: "Films", ConnectionID: f.connection.ID})
	for _, term := range []string{"Arr", "Arrival"} {
		w := f.call("GET", "/api/requests/search?connectionId="+f.connection.ID+"&term="+term, nil, true)
		require.Equal(t, 200, w.Code, w.Body.String())
		require.Contains(t, w.Body.String(), "329865")
	}
	require.NotEmpty(t, f.previewRoute(f.input).RouteToken)
	require.Zero(t, catalog.reads)
	path := "/api/requests/tags?connectionId=" + f.second.ID
	require.Equal(t, 401, f.call("GET", path, nil, false).Code)
	require.Zero(t, catalog.reads)
	catalog.host = "uhd.invalid"
	catalog.body = `[{"id":2,"label":"archive"}]`
	w := f.call("GET", path, nil, true)
	require.Equal(t, 200, w.Code, w.Body.String())
	require.JSONEq(t, `{"arrGeneration":0,"tags":[{"id":2,"label":"archive"}]}`, w.Body.String())
	require.Equal(t, 1, catalog.reads)
	f.second.URL = "http://replacement.invalid/base"
	_, err := f.db.UpdateConnection(t.Context(), f.second, nil)
	require.NoError(t, err)
	catalog.host, catalog.body = "replacement.invalid", "[]"
	w = f.call("GET", path, nil, true)
	require.Equal(t, 200, w.Code, w.Body.String())
	require.JSONEq(t, `{"arrGeneration":1,"tags":[]}`, w.Body.String())
	require.Equal(t, 2, catalog.reads)
	require.Zero(t, catalog.writes)
}

func TestUnchangedTaggedRuleDoesNotBlockOtherDestinations(t *testing.T) {
	for _, tc := range []struct {
		name, catalog string
		status        int
	}{
		{"unavailable", "null", 502},
		{"renamed", `[{"id":2,"label":"other"}]`, 409},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, catalog := newTagMovies(t)
			tagged := store.RequestRule{Kind: "movie", Name: "Tagged", ConnectionID: f.connection.ID,
				Tags: []store.RequestTag{{ID: 2, Label: "shared"}}}
			other := store.RequestRule{Kind: "movie", Name: "Second", ConnectionID: f.second.ID}
			f.setRoutes(tagged)
			catalog.body = tc.catalog
			f.setRoutes(tagged, other)
			other.Name = "Changed"
			f.setRoutes(other, tagged)
			require.Equal(t, 1, catalog.reads)
			saved, err := f.db.RequestRules(t.Context())
			require.NoError(t, err)
			require.Equal(t, []store.RequestRule{other, tagged}, saved)
			w := f.call("PUT", "/api/requests/rules", []store.RequestRule{other, tagged, tagged}, true)
			require.Equal(t, tc.status, w.Code, w.Body.String())
			require.Contains(t, w.Body.String(), "rule 3")
			require.Equal(t, 2, catalog.reads)
			require.Zero(t, catalog.writes)
		})
	}
}

func TestRequestTagsStaleCatalog(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"missing", `[{"id":5,"label":"family"}]`},
		{"renamed", `[{"id":2,"label":"Shared"},{"id":5,"label":"family"}]`},
		{"swapped labels", `[{"id":2,"label":"family"},{"id":5,"label":"shared"}]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, catalog := newTagMovies(t)
			rule := store.RequestRule{Kind: "movie", Name: "Movies", ConnectionID: f.connection.ID,
				Tags: []store.RequestTag{{ID: 2, Label: "shared"}, {ID: 5, Label: "family"}}}
			f.setRoutes(rule)
			first := f.previewRoute(f.input)
			require.NotEmpty(t, first.RouteToken)
			catalog.body = tc.body
			rule.Name = "Rejected edit"
			save := f.call("PUT", "/api/requests/rules", []store.RequestRule{rule}, true)
			require.Equal(t, 409, save.Code, save.Body.String())
			var saved []store.RequestRule
			require.NoError(t, json.Unmarshal(f.call("GET", "/api/requests/rules", nil, true).Body.Bytes(), &saved))
			require.Len(t, saved, 1)
			require.Equal(t, "Movies", saved[0].Name)
			require.Equal(t, rule.Tags, saved[0].Tags)
			blocked := f.previewRoute(f.input)
			require.NotEmpty(t, blocked.Problem)
			require.Empty(t, blocked.RouteToken)
			f.input["routeToken"] = first.RouteToken
			w := f.call("POST", "/api/requests", f.input, true)
			require.Equal(t, 409, w.Code, w.Body.String())
			require.Zero(t, catalog.writes)
			require.JSONEq(t, "[]", f.call("GET", "/api/requests", nil, true).Body.String())
		})
	}
}

func TestRequestTagsRequireConfirmation(t *testing.T) {
	for _, change := range []string{"no token", "explicit tag", "rule tag", "renamed explicit tag", "other instance", "replacement", "missing generation", "missing connection"} {
		t.Run(change, func(t *testing.T) {
			f, catalog := newTagMovies(t)
			f.input["tags"] = []store.RequestTag{{ID: 2, Label: "shared"}}
			f.input["tagConnectionId"] = f.connection.ID
			f.input["tagGeneration"] = 0
			rule := store.RequestRule{Kind: "movie", Name: "Movies", ConnectionID: f.connection.ID}
			if change == "rule tag" {
				f.setRoutes(rule)
			}
			p := f.previewRoute(f.input)
			require.NotEmpty(t, p.RouteToken)
			f.input["routeToken"] = p.RouteToken
			var wantAfterConfirmation []any
			switch change {
			case "no token":
				delete(f.input, "routeToken")
				wantAfterConfirmation = []any{float64(2)}
			case "missing generation":
				delete(f.input, "tagGeneration")
			case "missing connection":
				delete(f.input, "tagConnectionId")
			case "explicit tag":
				f.input["tags"] = []store.RequestTag{{ID: 5, Label: "family"}}
				wantAfterConfirmation = []any{float64(5)}
			case "rule tag":
				rule.Tags = []store.RequestTag{{ID: 5, Label: "family"}}
				f.setRoutes(rule)
				wantAfterConfirmation = []any{float64(2), float64(5)}
			case "renamed explicit tag":
				catalog.body = `[{"id":2,"label":"other"}]`
			case "other instance":
				f.input["connectionId"] = f.second.ID
				catalog.host = "uhd.invalid"
			case "replacement":
				f.connection.URL = "http://replacement.invalid/base"
				_, err := f.db.UpdateConnection(t.Context(), f.connection, nil)
				require.NoError(t, err)
				catalog.host = "replacement.invalid"
			}
			w := f.call("POST", "/api/requests", f.input, true)
			require.Equal(t, 409, w.Code, w.Body.String())
			require.Zero(t, catalog.writes)
			require.JSONEq(t, "[]", f.call("GET", "/api/requests", nil, true).Body.String())
			next := f.previewRoute(f.input)
			if wantAfterConfirmation == nil {
				require.NotEmpty(t, next.Problem)
				require.Empty(t, next.RouteToken)
				return
			}
			require.NotEmpty(t, next.RouteToken)
			f.input["routeToken"] = next.RouteToken
			retry := f.call("POST", "/api/requests", f.input, true)
			require.Equal(t, 201, retry.Code, retry.Body.String())
			require.Equal(t, []string{"radarr.invalid"}, f.writes)
			require.Equal(t, wantAfterConfirmation, f.added["tags"])
		})
	}
}

func TestRuleTagRevision(t *testing.T) {
	f, catalog := newTagMovies(t)
	const path = "/api/requests/rules"
	rule := map[string]any{"kind": "movie", "name": "Films", "connectionId": f.connection.ID, "tags": []store.RequestTag{{ID: 2, Label: "shared"}}}
	save := func() int { return f.call("PUT", path, []any{rule, rule}, true).Code }
	require.Equal(t, 409, save())
	require.Zero(t, catalog.reads)
	rule["arrGeneration"] = 0
	require.Equal(t, 200, save())
	require.Equal(t, 1, catalog.reads)
	revision := func() string { return f.call("GET", path, nil, true).Header().Get("Request-Rules-Revision") }
	first := revision()
	require.NotEmpty(t, first)
	rule["tags"] = []store.RequestTag{{ID: 5, Label: "family"}, {ID: 5, Label: "family"}}
	require.Equal(t, 200, save())
	require.NotEqual(t, first, revision())
	f.restart()
	rules, err := f.db.RequestRules(t.Context())
	require.NoError(t, err)
	require.Len(t, rules, 2)
	require.Equal(t, []store.RequestTag{{ID: 5, Label: "family"}}, rules[0].Tags)
	require.Equal(t, 2, catalog.reads)
}
