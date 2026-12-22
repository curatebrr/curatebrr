// SPDX-License-Identifier: GPL-2.0-or-later

package api_test

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
)

type routingPreview struct {
	Choices          []string `json:"choices"`
	ConnectionID     string   `json:"connectionId"`
	Reason           string   `json:"reason"`
	OriginalLanguage string   `json:"originalLanguage"`
	RouteToken       string   `json:"routeToken"`
	Problem          string   `json:"problem"`
	Managed          bool     `json:"managed"`
	store.RequestTarget
}

func (f *movieAPI) previewRoute(input map[string]any) routingPreview {
	f.t.Helper()
	w := f.call("POST", "/api/requests/preview", input, true)
	require.Equal(f.t, 200, w.Code, w.Body.String())
	var route routingPreview
	require.NoError(f.t, json.Unmarshal(w.Body.Bytes(), &route))
	return route
}

func (f *movieAPI) setRoutes(rules ...store.RequestRule) {
	f.t.Helper()
	w := f.call("PUT", "/api/requests/rules", rules, true)
	require.Equal(f.t, 200, w.Code, w.Body.String())
}

type movieRouting struct {
	*movieAPI
	second                   store.Connection
	input                    map[string]any
	details, profiles, roots string
	managed                  map[string]bool
	beforeCheck              func()
	reject                   bool
	reads, writes            []string
	added                    map[string]any
}

func newMovieRouting(t *testing.T) *movieRouting {
	t.Helper()
	f := &movieRouting{
		details:  `{"id":329865,"original_language":"en"}`,
		profiles: `[{"id":4,"name":"HD"},{"id":7,"name":"UHD"}]`,
		roots:    `[{"id":1,"path":"/movies"},{"id":2,"path":"/uhd"}]`,
		managed:  map[string]bool{},
	}
	f.movieAPI = newMovieAPI(t, requestTransport(func(r *http.Request) (*http.Response, error) {
		if r.Method != "GET" {
			f.writes = append(f.writes, r.URL.Host)
			if f.reject {
				return radarrResponse(400, `[{"errorMessage":"rejected"}]`), nil
			}
			f.managed[r.URL.Host] = true
			require.Equal(t, "POST", r.Method)
			require.Equal(t, "/base/api/v3/movie", r.URL.Path)
			require.NoError(t, json.NewDecoder(r.Body).Decode(&f.added))
			return radarrResponse(201, `{"id":31,"tmdbId":329865,"title":"Arrival"}`), nil
		}
		if r.URL.Path == "/3/movie/329865" {
			return radarrResponse(200, f.details), nil
		}
		f.reads = append(f.reads, r.URL.Host)
		switch r.URL.Path {
		case "/base/api/v3/qualityprofile":
			return radarrResponse(200, f.profiles), nil
		case "/base/api/v3/rootfolder":
			return radarrResponse(200, f.roots), nil
		case "/base/api/v3/movie":
			if f.beforeCheck != nil {
				f.beforeCheck()
				f.beforeCheck = nil
			}
			require.Equal(t, "329865", r.URL.Query().Get("tmdbId"))
			if f.managed[r.URL.Host] {
				return radarrResponse(200, `[{"id":31,"tmdbId":329865,"title":"Arrival","hasFile":true}]`), nil
			}
			return radarrResponse(200, `[]`), nil
		case "/base/api/v3/movie/lookup":
			return radarrResponse(200, `[{"tmdbId":329865,"title":"Arrival","year":2016}]`), nil
		default:
			t.Fatalf("unexpected read %s", r.URL)
			return nil, nil
		}
	}))
	var err error
	f.second, err = f.db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Requests: true}, Kind: "radarr", Name: "UHD", URL: "http://uhd.invalid/base"}, "uhd-secret")
	require.NoError(t, err)
	require.NoError(t, f.db.SaveTMDBKey(t.Context(), "fixture-key"))
	for _, id := range []string{f.connection.ID, f.second.ID} {
		require.NoError(t, f.db.SaveMovieDefaults(t.Context(), id, store.RequestDefaults{RequestTarget: store.RequestTarget{QualityProfileID: 4, RootFolderPath: "/movies"}}))
	}
	f.setRoutes(
		store.RequestRule{Name: "English films", Kind: "movie", OriginalLanguage: "en", ConnectionID: f.second.ID, RequestTarget: store.RequestTarget{QualityProfileID: 7, RootFolderPath: "/uhd"}},
		store.RequestRule{Name: "Other films", Kind: "movie", ConnectionID: f.connection.ID},
	)
	f.input = map[string]any{"connectionId": f.connection.ID, "tmdbId": 329865}
	return f
}

func TestMovieRouting(t *testing.T) {
	for _, row := range []struct {
		name, language, host, root string
		profile                    int
	}{
		{"first match", "en", "uhd.invalid", "/uhd", 7},
		{"unknown language", "", "radarr.invalid", "/movies", 4},
		{"no TMDB key", "", "radarr.invalid", "/movies", 4},
		{"owner override", "en", "radarr.invalid", "/movies", 4},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newMovieRouting(t)
			want := f.connection.ID
			switch row.name {
			case "first match":
				want = f.second.ID
			case "unknown language":
				f.details = `{"id":329865,"original_language":"xx"}`
			case "no TMDB key":
				require.NoError(t, f.db.DeleteTMDBKey(t.Context()))
			case "owner override":
				f.input["overrideConnectionId"] = f.connection.ID
			}
			p := f.previewRoute(f.input)
			require.Empty(t, p.Problem)
			require.NotEmpty(t, p.RouteToken)
			require.Equal(t, row.language, p.OriginalLanguage)
			require.Equal(t, want, p.ConnectionID)
			require.Equal(t, row.profile, p.QualityProfileID)
			require.Equal(t, row.root, p.RootFolderPath)
			if want == f.second.ID {
				require.Contains(t, p.Reason, "English films")
			}
			require.Equal(t, []string{row.host, row.host}, f.reads)
			require.Empty(t, f.writes)
			f.input["routeToken"] = p.RouteToken
			w := f.call("POST", "/api/requests", f.input, true)
			require.Equal(t, 201, w.Code, w.Body.String())
			require.Equal(t, []string{row.host}, f.writes)
			require.EqualValues(t, 329865, f.added["tmdbId"])
			require.EqualValues(t, row.profile, f.added["qualityProfileId"])
			require.Equal(t, row.root, f.added["rootFolderPath"])
			require.Equal(t, map[string]any{"monitor": "movieOnly", "searchForMovie": true}, f.added["addOptions"])
		})
	}
}

func TestMovieRoutingRefusesUnconfirmedDestination(t *testing.T) {
	for _, name := range []string{"no token", "changed defaults", "removed profile", "removed folder", "replaced connection", "newly managed"} {
		t.Run(name, func(t *testing.T) {
			f := newMovieRouting(t)
			if name == "changed defaults" {
				f.setRoutes(store.RequestRule{Name: "All films", Kind: "movie", ConnectionID: f.second.ID})
			}
			p := f.previewRoute(f.input)
			require.Equal(t, f.second.ID, p.ConnectionID)
			require.NotEmpty(t, p.RouteToken)
			f.input["routeToken"] = p.RouteToken

			switch name {
			case "no token":
				delete(f.input, "routeToken")
				f.input["qualityProfileId"], f.input["rootFolderPath"] = 4, "/movies"
			case "changed defaults":
				require.NoError(t, f.db.SaveMovieDefaults(t.Context(), f.second.ID, store.RequestDefaults{RequestTarget: store.RequestTarget{QualityProfileID: 7, RootFolderPath: "/movies"}}))
			case "removed profile":
				f.profiles = `[{"id":4,"name":"HD"}]`
			case "removed folder":
				f.roots = `[{"id":1,"path":"/movies"}]`
			case "replaced connection":
				f.second.URL = "http://replacement.invalid/base"
				_, err := f.db.UpdateConnection(t.Context(), f.second, nil)
				require.NoError(t, err)
			case "newly managed":
				f.managed["uhd.invalid"] = true
			}
			w := f.call("POST", "/api/requests", f.input, true)
			require.Equal(t, 409, w.Code, w.Body.String())
			require.Empty(t, f.writes)
			require.JSONEq(t, "[]", f.call("GET", "/api/requests", nil, true).Body.String())
			switch name {
			case "removed profile", "removed folder", "replaced connection":
				blocked := f.previewRoute(f.input)
				require.NotEmpty(t, blocked.Problem)
				require.Empty(t, blocked.RouteToken)
			case "newly managed":
				f.input["live"] = true
				live := f.previewRoute(f.input)
				require.True(t, live.Managed)
				require.Equal(t, f.second.ID, live.ConnectionID)
				delete(f.input, "live")
				f.input["routeToken"] = live.RouteToken
				w = f.call("POST", "/api/requests", f.input, true)
				require.Equal(t, 200, w.Code, w.Body.String())
				require.Empty(t, f.writes)
			}
		})
	}
}

func TestMovieRoutingOverrideIgnoresManagedPeer(t *testing.T) {
	f := newMovieRouting(t)
	f.managed["radarr.invalid"] = true
	require.NoError(t, f.db.SaveArrPoll(t.Context(), f.connection, time.Now(), nil, []store.ArrTitle{{ID: 31, ExternalID: "tmdb:329865"}}, true))
	f.input["overrideConnectionId"] = f.second.ID
	p := f.previewRoute(f.input)
	require.False(t, p.Managed)
	require.Equal(t, f.second.ID, p.ConnectionID)
	f.input["routeToken"] = p.RouteToken
	w := f.call("POST", "/api/requests", f.input, true)
	require.Equal(t, 201, w.Code, w.Body.String())
	require.Equal(t, []string{"uhd.invalid"}, f.writes)
	require.NotContains(t, f.reads, "radarr.invalid")
}

func TestSeriesRoutingPreservesSeasonScope(t *testing.T) {
	anime := newSonarrFixture(t, false, "anime")
	managed := "[]"
	f := newMovieAPI(t, requestTransport(func(r *http.Request) (*http.Response, error) {
		switch r.URL.Path {
		case "/3/find/1234":
			return radarrResponse(200, `{"tv_results":[{"id":77}]}`), nil
		case "/3/tv/77":
			return radarrResponse(200, `{"id":77,"original_language":"ja","external_ids":{"tvdb_id":1234}}`), nil
		}
		if r.URL.Host == "tv.invalid" {
			require.Equal(t, "GET", r.Method)
			switch r.URL.Path {
			case "/api/v3/qualityprofile":
				return radarrResponse(200, `[{"id":4,"name":"HD"}]`), nil
			case "/api/v3/rootfolder":
				return radarrResponse(200, `[{"id":1,"path":"/tv"}]`), nil
			}
			require.Equal(t, "/api/v3/series", r.URL.Path)
			require.Equal(t, "1234", r.URL.Query().Get("tvdbId"))
			return radarrResponse(200, managed), nil
		}
		return anime.remote(r)
	}))
	require.NoError(t, f.db.SaveTMDBKey(t.Context(), "fixture-key"))
	tv, err := f.db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Requests: true}, Kind: "sonarr", Name: "TV", URL: "http://tv.invalid"}, "tv-secret")
	require.NoError(t, err)
	target, err := f.db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Requests: true}, Kind: "sonarr", Name: "Anime", URL: "http://sonarr.invalid/base"}, "request-secret")
	require.NoError(t, err)
	f.setRoutes(
		store.RequestRule{Name: "Other TV", Kind: "tv", Anime: new(false), ConnectionID: tv.ID},
		store.RequestRule{Name: "Japanese anime", Kind: "tv", OriginalLanguage: "ja", Anime: new(true), ConnectionID: target.ID, RequestTarget: store.RequestTarget{QualityProfileID: 7, RootFolderPath: "/tv/override"}},
		store.RequestRule{Name: "All TV", Kind: "tv", ConnectionID: tv.ID},
	)
	input := map[string]any{"connectionId": tv.ID, "tvdbId": 1234, "seriesType": "anime"}
	p := f.previewRoute(input)
	require.Equal(t, target.ID, p.ConnectionID)
	require.Equal(t, "ja", p.OriginalLanguage)
	require.Contains(t, p.Reason, "Japanese anime")
	require.NotEmpty(t, p.RouteToken)
	require.Zero(t, anime.adds)
	input["routeToken"], input["seasons"] = p.RouteToken, []int{2}
	managed = `[{"id":31,"tvdbId":1234}]`
	w := f.call("POST", "/api/requests", input, true)
	require.Equal(t, 201, w.Code, w.Body.String())
	require.Equal(t, 1, anime.adds)
	require.Equal(t, "anime", anime.series.Type)
	require.Equal(t, 7, anime.series.Profile)
	require.Equal(t, "/tv/override", anime.series.Root)
	require.Equal(t, "none", anime.series.Future)
	require.Equal(t, map[int]bool{0: false, 1: false, 2: true, 3: false}, seasonFlags(anime.series))
}

func TestUnroutedAPIRequestIgnoresOtherInstance(t *testing.T) {
	f := newMovieRouting(t)
	require.NoError(t, f.db.SaveRequestRules(t.Context(), nil))
	f.managed["uhd.invalid"] = true
	f.profiles, f.roots = "", ""
	f.input["qualityProfileId"], f.input["rootFolderPath"] = 4, "/movies"
	w := f.call("POST", "/api/requests", f.input, true)
	require.Equal(t, 201, w.Code, w.Body.String())
	require.Equal(t, []string{"radarr.invalid"}, f.writes)
	require.NotContains(t, f.reads, "uhd.invalid")
}

func TestSeriesRoutingDetectsOmittedType(t *testing.T) {
	for _, mode := range []string{"legacy", "preview", "rule"} {
		t.Run(mode, func(t *testing.T) {
			upstream := newSonarrFixture(t, false, "standard")
			upstream.series.Genres = []string{"Anime"}
			f := newMovieAPI(t, requestTransport(func(r *http.Request) (*http.Response, error) {
				if r.URL.Host == "other.invalid" {
					require.Equal(t, "GET", r.Method)
					require.Equal(t, "/api/v3/series", r.URL.Path)
					return radarrResponse(200, "[]"), nil
				}
				return upstream.remote(r)
			}))
			tv, err := f.db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Requests: true}, Kind: "sonarr", Name: "TV", URL: "http://sonarr.invalid/base"}, "request-secret")
			require.NoError(t, err)
			_, err = f.db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Requests: true}, Kind: "sonarr", Name: "Other", URL: "http://other.invalid"}, "other")
			require.NoError(t, err)
			require.NoError(t, f.db.SaveSeriesDefaults(t.Context(), tv.ID, store.RequestDefaults{
				RequestTarget: store.RequestTarget{QualityProfileID: 4, RootFolderPath: "/tv"},
				Anime:         &store.RequestTarget{QualityProfileID: 7, RootFolderPath: "/tv/override"},
			}))
			input := map[string]any{"connectionId": tv.ID, "tvdbId": 1234}
			if mode == "rule" {
				f.setRoutes(store.RequestRule{Name: "Anime only", Kind: "tv", Anime: new(true), ConnectionID: tv.ID})
			}
			if mode != "legacy" {
				preview := f.previewRoute(input)
				if mode == "rule" {
					require.Contains(t, preview.Reason, "Anime only")
				}
				require.Equal(t, 7, preview.QualityProfileID)
				input["routeToken"] = preview.RouteToken
			}
			input["seasons"] = []int{2}
			response := f.call("POST", "/api/requests", input, true)
			require.Equal(t, 201, response.Code, response.Body.String())
			require.Equal(t, "anime", upstream.series.Type)
			require.Equal(t, 7, upstream.series.Profile)
			require.Equal(t, "/tv/override", upstream.series.Root)
		})
	}
}

func TestRuleSaveDuringLiveCheck(t *testing.T) {
	f := newMovieRouting(t)
	f.input["routeToken"] = f.previewRoute(f.input).RouteToken
	saved := make(chan int, 1)
	f.beforeCheck = func() {
		go func() {
			defer close(saved)
			saved <- f.call("PUT", "/api/requests/rules", []store.RequestRule{}, true).Code
		}()
		select {
		case status := <-saved:
			require.Equal(t, 200, status)
		case <-time.After(2 * time.Second):
			t.Error("a Radarr check blocked an independent rule save")
		}
	}
	response := f.call("POST", "/api/requests", f.input, true)
	require.Equal(t, 409, response.Code, response.Body.String())
	require.Empty(t, f.writes)
}

func TestLegacyMovieRequiresConfiguredTarget(t *testing.T) {
	f := newMovieRouting(t)
	require.NoError(t, f.db.SaveRequestRules(t.Context(), nil))
	require.NoError(t, f.db.SaveMovieDefaults(t.Context(), f.connection.ID, store.RequestDefaults{}))
	f.profiles = `[{"id":4,"name":"HD"}]`
	f.roots = `[{"id":1,"path":"/movies"}]`
	w := f.call("POST", "/api/requests", f.input, true)
	require.Equal(t, 400, w.Code, w.Body.String())
	require.Empty(t, f.writes)
	require.JSONEq(t, "[]", f.call("GET", "/api/requests", nil, true).Body.String())
}

func TestManagedMovieIgnoresUnusedDefaults(t *testing.T) {
	for _, mode := range []string{"legacy", "preview"} {
		t.Run(mode, func(t *testing.T) {
			f := newMovieRouting(t)
			require.NoError(t, f.db.SaveRequestRules(t.Context(), nil))
			f.managed["radarr.invalid"] = true
			f.profiles, f.roots = "[]", "[]"
			if mode == "preview" {
				f.input["live"] = true
				route := f.previewRoute(f.input)
				require.True(t, route.Managed)
				require.NotEmpty(t, route.RouteToken)
				delete(f.input, "live")
				f.input["routeToken"] = route.RouteToken
			}
			w := f.call("POST", "/api/requests", f.input, true)
			require.Equal(t, 200, w.Code, w.Body.String())
			require.Empty(t, f.writes)
		})
	}
}

func (f *movieAPI) submitChoice(rule store.RequestRule, input map[string]any, retry bool) {
	f.t.Helper()
	input["choice"], input["live"] = rule.Choice, true
	p := f.previewRoute(input)
	require.Empty(f.t, p.Problem)
	require.ElementsMatch(f.t, []string{"Den", "Loft"}, p.Choices)
	require.Equal(f.t, rule.ConnectionID, p.ConnectionID)
	require.Equal(f.t, retry, p.Managed)
	require.NotEmpty(f.t, p.RouteToken)
	delete(input, "live")
	input["routeToken"] = p.RouteToken
	if rule.Kind == "tv" {
		input["seasons"] = []int{2}
	}
	w := f.call("POST", "/api/requests", input, true)
	status := 201
	if retry {
		status = 200
	}
	require.Equal(f.t, status, w.Code, w.Body.String())
	if !retry {
		replay := f.call("POST", "/api/requests", input, true)
		require.Equal(f.t, 200, replay.Code, replay.Body.String())
	}
}

func TestMovieRoutingIndependentChoices(t *testing.T) {
	for _, first := range []int{0, 1} {
		hosts := []string{"radarr.invalid", "uhd.invalid"}
		t.Run(hosts[first]+" first", func(t *testing.T) {
			f := newMovieRouting(t)
			rules := []store.RequestRule{
				{Name: "Living room", Choice: "Den", Kind: "movie", ConnectionID: f.connection.ID, RequestTarget: store.RequestTarget{QualityProfileID: 4, RootFolderPath: "/movies"}},
				{Name: "Projector", Choice: "Loft", Kind: "movie", ConnectionID: f.second.ID, RequestTarget: store.RequestTarget{QualityProfileID: 7, RootFolderPath: "/uhd"}},
			}
			f.setRoutes(rules...)
			order := []int{first, 1 - first}
			for _, retry := range []bool{false, true} {
				for _, i := range order {
					f.reads = nil
					f.submitChoice(rules[i], map[string]any{"connectionId": f.connection.ID, "tmdbId": 329865}, retry)
					require.NotContains(t, f.reads, hosts[1-i])
					if !retry {
						require.EqualValues(t, rules[i].QualityProfileID, f.added["qualityProfileId"])
						require.Equal(t, rules[i].RootFolderPath, f.added["rootFolderPath"])
					}
				}
				require.Equal(t, []string{hosts[first], hosts[1-first]}, f.writes)
			}
		})
	}
}

func TestSeriesRoutingIndependentChoices(t *testing.T) {
	hosts := []string{"den.invalid", "loft.invalid"}
	for _, first := range []int{0, 1} {
		t.Run(hosts[first]+" first", func(t *testing.T) {
			upstreams := []*sonarrFixture{newSonarrFixture(t, false, "standard"), newSonarrFixture(t, false, "standard")}
			var selected int
			f := newMovieAPI(t, requestTransport(func(r *http.Request) (*http.Response, error) {
				require.Equal(t, hosts[selected], r.URL.Host)
				r = r.Clone(r.Context())
				r.URL.Host = "sonarr.invalid"
				return upstreams[selected].remote(r)
			}))
			rules := []store.RequestRule{
				{Name: "Living room", Choice: "Den", Kind: "tv", RequestTarget: store.RequestTarget{QualityProfileID: 4, RootFolderPath: "/tv"}},
				{Name: "Projector", Choice: "Loft", Kind: "tv", RequestTarget: store.RequestTarget{QualityProfileID: 7, RootFolderPath: "/tv/override"}},
			}
			for i, host := range hosts {
				c, err := f.db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Requests: true}, Kind: "sonarr", Name: rules[i].Choice, URL: "http://" + host + "/base"}, "request-secret")
				require.NoError(t, err)
				rules[i].ConnectionID = c.ID
			}
			f.setRoutes(rules...)
			for _, retry := range []bool{false, true} {
				for _, i := range []int{first, 1 - first} {
					selected = i
					f.submitChoice(rules[i], map[string]any{"connectionId": rules[0].ConnectionID, "tvdbId": 1234, "seriesType": "standard"}, retry)
					upstream := upstreams[i]
					require.Equal(t, 1, upstream.adds)
					require.Equal(t, rules[i].QualityProfileID, upstream.series.Profile)
					require.Equal(t, rules[i].RootFolderPath, upstream.series.Root)
					require.Equal(t, map[int]bool{0: false, 1: false, 2: true, 3: false}, seasonFlags(upstream.series))
				}
			}
		})
	}
}

func TestNamedChoiceNeverFallsThrough(t *testing.T) {
	f := newMovieRouting(t)
	f.setRoutes(store.RequestRule{Name: "Automatic", Kind: "movie", ConnectionID: f.connection.ID}, store.RequestRule{Name: "French", Kind: "movie", Choice: "Projector", ConnectionID: f.second.ID, OriginalLanguage: "fr"})
	for _, name := range []string{"Deleted", "Projector"} {
		f.input["choice"] = name
		preview := f.previewRoute(f.input)
		require.NotEmpty(t, preview.Problem)
		require.Empty(t, preview.RouteToken)
		require.Equal(t, 409, f.call("POST", "/api/requests", f.input, true).Code)
	}
	require.Empty(t, f.writes)
}

func TestRoutingIncompleteProfileWithMultipleChoices(t *testing.T) {
	f := newMovieRouting(t)
	require.NoError(t, f.db.SaveMovieDefaults(t.Context(), f.second.ID, store.RequestDefaults{}))
	require.NoError(t, f.db.SaveRequestRules(t.Context(), nil))
	input := map[string]any{"tmdbId": 329865, "connectionId": f.second.ID}
	result := f.previewRoute(input)
	require.Empty(t, result.RouteToken)
	input["qualityProfileId"] = 7
	input["rootFolderPath"] = "/uhd"
	require.NotEmpty(t, f.previewRoute(input).RouteToken)
	require.Empty(t, f.writes)
}

func TestMovieRoutingExternalAddAfterRejection(t *testing.T) {
	f := newMovieRouting(t)
	f.input["routeToken"] = f.previewRoute(f.input).RouteToken
	f.reject = true
	require.Equal(t, 422, f.call("POST", "/api/requests", f.input, true).Code)
	f.reject = false
	f.managed["uhd.invalid"] = true
	retry := f.call("POST", "/api/requests", f.input, true)
	require.Equal(t, 409, retry.Code, retry.Body.String())
	require.Equal(t, []string{"uhd.invalid"}, f.writes)
}

func TestSeriesRoutingExternalAddAfterRejection(t *testing.T) {
	upstream := newSonarrFixture(t, false, "standard")
	f := newMovieAPI(t, requestTransport(upstream.remote))
	tv, err := f.db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Requests: true}, Kind: "sonarr", Name: "TV", URL: "http://sonarr.invalid/base"}, "request-secret")
	require.NoError(t, err)
	f.setRoutes(store.RequestRule{Name: "TV", Kind: "tv", ConnectionID: tv.ID, RequestTarget: store.RequestTarget{QualityProfileID: 4, RootFolderPath: "/tv"}})
	input := map[string]any{"connectionId": tv.ID, "tvdbId": 1234, "seriesType": "standard"}
	input["routeToken"], input["seasons"] = f.previewRoute(input).RouteToken, []int{2}
	upstream.reject = true
	require.Equal(t, 422, f.call("POST", "/api/requests", input, true).Code)
	upstream.reject, upstream.exists = false, true
	retry := f.call("POST", "/api/requests", input, true)
	require.Equal(t, 409, retry.Code, retry.Body.String())
	require.Zero(t, upstream.writes)
	require.Empty(t, upstream.searches)
}
