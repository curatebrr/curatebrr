// SPDX-License-Identifier: GPL-2.0-or-later

package api_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/arr"
	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
)

type sonarrSeason struct {
	Number    int  `json:"seasonNumber"`
	Monitored bool `json:"monitored"`
}
type sonarrSeries struct {
	ID           int64               `json:"id"`
	TVDB         int64               `json:"tvdbId"`
	Title        string              `json:"title"`
	Type         string              `json:"seriesType"`
	Genres       []string            `json:"genres"`
	Path         string              `json:"path"`
	Root         string              `json:"rootFolderPath"`
	Profile      int                 `json:"qualityProfileId"`
	Monitored    bool                `json:"monitored"`
	Future       string              `json:"monitorNewItems"`
	Seasons      []sonarrSeason      `json:"seasons"`
	Tags         []int               `json:"tags"`
	Images       []map[string]string `json:"images,omitempty"`
	SeasonFolder bool                `json:"seasonFolder"`
	Add          struct {
		Monitor string `json:"monitor"`
		Missing bool   `json:"searchForMissingEpisodes"`
		Cutoff  bool   `json:"searchForCutoffUnmetEpisodes"`
	} `json:"addOptions"`
}
type sonarrEpisode struct {
	ID        int64 `json:"id"`
	SeriesID  int64 `json:"seriesId"`
	Season    int   `json:"seasonNumber"`
	HasFile   bool  `json:"hasFile"`
	Monitored bool  `json:"monitored"`
}
type sonarrFixture struct {
	t            *testing.T
	series       sonarrSeries
	exists       bool
	episodes     []sonarrEpisode
	queue        []int64
	searches     [][]int64
	adds, writes int
	reject       bool
	lostSearch   bool
	lostAdd      bool
	unavailable  bool
}

func newSonarrFixture(t *testing.T, existing bool, kind string) *sonarrFixture {
	return &sonarrFixture{t: t, exists: existing, series: sonarrSeries{ID: 31, TVDB: 1234, Title: "Example", Type: kind, Path: "/tv/keep/Example", Root: "/tv/keep", Profile: 9, Tags: []int{42}, SeasonFolder: true, Future: "none", Seasons: []sonarrSeason{{0, false}, {1, true}, {2, false}, {3, false}}}, episodes: []sonarrEpisode{{101, 31, 1, true, true}, {201, 31, 2, false, false}, {202, 31, 2, false, false}, {203, 31, 2, true, false}, {301, 31, 3, false, false}}}
}
func (f *sonarrFixture) response(status int, value any) *http.Response {
	f.t.Helper()
	data, err := json.Marshal(value)
	require.NoError(f.t, err)
	return radarrResponse(status, string(data))
}
func (f *sonarrFixture) remote(r *http.Request) (*http.Response, error) {
	f.t.Helper()
	require.Equal(f.t, "sonarr.invalid", r.URL.Host)
	require.Equal(f.t, "request-secret", r.Header.Get("X-Api-Key"))
	endpoint := strings.TrimPrefix(r.URL.Path, "/base")
	switch {
	case r.Method == "GET" && endpoint == "/api/v3/qualityprofile":
		return f.response(200, []map[string]any{{"id": 4, "name": "HD"}, {"id": 7, "name": "Ultra HD"}}), nil
	case r.Method == "GET" && endpoint == "/api/v3/rootfolder":
		return f.response(200, []map[string]any{{"id": 1, "path": "/tv"}, {"id": 2, "path": "/tv/override"}}), nil
	case r.Method == "GET" && endpoint == "/api/v3/series/lookup":
		require.Contains(f.t, []string{"Example", "tvdb:" + strconv.FormatInt(f.series.TVDB, 10)}, r.URL.Query().Get("term"))
		lookup := f.series
		if !f.exists {
			lookup.ID = 0
		}
		return f.response(200, []sonarrSeries{lookup}), nil
	case r.Method == "GET" && endpoint == "/api/v3/series":
		if f.unavailable {
			return f.response(503, map[string]string{"message": "Sonarr temporarily unavailable"}), nil
		}
		if !f.exists {
			return f.response(200, []sonarrSeries{}), nil
		}
		return f.response(200, []sonarrSeries{f.series}), nil
	case r.Method == "GET" && endpoint == "/api/v3/series/"+strconv.FormatInt(f.series.ID, 10):
		return f.response(200, f.series), nil
	case r.Method == "GET" && endpoint == "/api/v3/episode":
		require.Equal(f.t, strconv.FormatInt(f.series.ID, 10), r.URL.Query().Get("seriesId"))
		return f.response(200, f.episodes), nil
	case r.Method == "GET" && endpoint == "/api/v3/queue/details":
		queue := []map[string]any{}
		for _, id := range f.queue {
			queue = append(queue, map[string]any{"seriesId": f.series.ID, "episodeId": id})
		}
		return f.response(200, queue), nil
	case r.Method == "GET" && (endpoint == "/api/v3/episodefile" || endpoint == "/api/v3/history/since"):
		return f.response(200, []any{}), nil
	case r.Method == "POST" && endpoint == "/api/v3/series":
		var added sonarrSeries
		require.NoError(f.t, json.NewDecoder(r.Body).Decode(&added))
		require.EqualValues(f.t, 1234, added.TVDB)
		require.Equal(f.t, "skip", added.Add.Monitor)
		require.True(f.t, added.Add.Missing)
		require.False(f.t, added.Add.Cutoff)
		if f.reject {
			return f.response(400, []map[string]string{{"errorMessage": "Series monitoring rejected"}}), nil
		}
		f.adds++
		added.ID = 31
		added.Path = added.Root + "/Example"
		added.Images = f.series.Images
		f.series = added
		f.exists = true
		for i, e := range f.episodes {
			f.episodes[i].Monitored = seasonFlags(added)[e.Season]
		}
		if f.lostAdd {
			f.lostAdd = false
			return nil, errors.New("add response lost after Sonarr acceptance")
		}
		return f.response(201, f.series), nil
	case r.Method == "PUT" && endpoint == "/api/v3/series/"+strconv.FormatInt(f.series.ID, 10):
		f.writes++
		if f.reject {
			return f.response(400, []map[string]string{{"errorMessage": "Series monitoring rejected"}}), nil
		}
		var updated sonarrSeries
		require.NoError(f.t, json.NewDecoder(r.Body).Decode(&updated))
		require.Equal(f.t, f.series.Path, updated.Path, "existing location must survive")
		require.Equal(f.t, f.series.Type, updated.Type)
		require.Equal(f.t, f.series.Profile, updated.Profile, "existing profile must survive")
		require.Equal(f.t, f.series.Tags, updated.Tags)
		require.Equal(f.t, f.series.SeasonFolder, updated.SeasonFolder)
		// Sonarr updates all episodes when an existing season flag changes.
		oldFlags := seasonFlags(f.series)
		for _, season := range updated.Seasons {
			if oldFlags[season.Number] != season.Monitored {
				for i, e := range f.episodes {
					if e.Season == season.Number {
						f.episodes[i].Monitored = season.Monitored
					}
				}
			}
		}
		f.series = updated
		return f.response(202, updated), nil
	case r.Method == "POST" && endpoint == "/api/v3/seasonpass":
		f.writes++
		var body struct {
			Series []struct {
				ID        int64          `json:"id"`
				Monitored bool           `json:"monitored"`
				Seasons   []sonarrSeason `json:"seasons"`
			} `json:"series"`
			Options json.RawMessage `json:"monitoringOptions"`
		}
		require.NoError(f.t, json.NewDecoder(r.Body).Decode(&body))
		require.Empty(f.t, body.Options, "monitoringOptions must be omitted to preserve episode monitoring")
		require.Len(f.t, body.Series, 1)
		require.Equal(f.t, f.series.ID, body.Series[0].ID)
		if f.reject {
			return f.response(400, []map[string]string{{"errorMessage": "Series monitoring rejected"}}), nil
		}
		f.series.Monitored = body.Series[0].Monitored
		for i, season := range f.series.Seasons {
			for _, change := range body.Series[0].Seasons {
				if season.Number == change.Number {
					f.series.Seasons[i].Monitored = change.Monitored
				}
			}
		}
		return f.response(200, map[string]any{}), nil
	case r.Method == "PUT" && endpoint == "/api/v3/episode/monitor":
		var body struct {
			IDs       []int64 `json:"episodeIds"`
			Monitored bool    `json:"monitored"`
		}
		require.NoError(f.t, json.NewDecoder(r.Body).Decode(&body))
		for i, e := range f.episodes {
			for _, id := range body.IDs {
				if id == e.ID {
					if body.Monitored {
						require.False(f.t, e.HasFile, "current files must not be made newly upgrade-eligible")
					}
					f.episodes[i].Monitored = body.Monitored
				}
			}
		}
		return f.response(200, []any{}), nil
	case r.Method == "POST" && endpoint == "/api/v3/command":
		var body struct {
			Name string  `json:"name"`
			IDs  []int64 `json:"episodeIds"`
		}
		require.NoError(f.t, json.NewDecoder(r.Body).Decode(&body))
		require.Equal(f.t, "EpisodeSearch", body.Name)
		f.searches = append(f.searches, body.IDs)
		if f.lostSearch {
			f.lostSearch = false
			return nil, errors.New("search response lost after Sonarr acceptance")
		}
		return f.response(201, map[string]any{"id": 1}), nil
	default:
		f.t.Fatalf("unexpected Sonarr HTTP %s %s", r.Method, r.URL)
		return nil, nil
	}
}
func seriesAPI(t *testing.T, upstream *sonarrFixture) *movieAPI {
	t.Helper()
	api := newMovieAPI(t, requestTransport(upstream.remote))
	c, err := api.db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Requests: true}, Kind: "sonarr", Name: "TV", URL: "http://sonarr.invalid/base"}, "request-secret")
	require.NoError(t, err)
	api.connection = c
	return api
}

func (f *movieAPI) poller() *arr.Service {
	return arr.New(f.db, zerolog.Nop(), f.transport, arr.WithSeriesReconciler(f.requests.Reconcile))
}

func seriesInput(f *movieAPI, all bool) map[string]any {
	input := map[string]any{"connectionId": f.connection.ID, "tvdbId": 1234, "qualityProfileId": 4, "rootFolderPath": "/tv"}
	if all {
		input["allSeasons"] = true
	} else {
		input["seasons"] = []int{2}
	}
	return input
}
func seasonFlags(series sonarrSeries) map[int]bool {
	flags := map[int]bool{}
	for _, season := range series.Seasons {
		flags[season.Number] = season.Monitored
	}
	return flags
}

func TestSubmitTVMonitoringScope(t *testing.T) {
	for _, row := range []struct {
		name, prelude                                                   string
		existing, all, downloading, reject, override, enrichmentFailure bool
		posterCredentials                                               bool
	}{
		{name: "new finite season 2"},
		{name: "successful add survives unreadable enrichment", enrichmentFailure: true},
		{name: "successful add survives unreadable enrichment with poster credentials", enrichmentFailure: true, posterCredentials: true},
		{name: "all seasons 1 2 3 without specials", all: true},
		{name: "existing gaps 201 202", existing: true},
		{name: "existing series saves actual profile and root", existing: true, override: true},
		{name: "episode already downloading", existing: true, downloading: true},
		{name: "upstream write rejected", existing: true, reject: true},
		{name: "per-request overrides retain defaults", override: true},
		{name: "rejected All corrected to finite", prelude: "rejected all"},
		{name: "invalid finite corrected to season 2", prelude: "invalid season"},
		{name: "re-request searches current selection only", existing: true, prelude: "season 3"},
		{name: "finite re-request retains season 1 scope and progress", existing: true, prelude: "season 1"},
		{name: "lost add response followed by changed scope", prelude: "lost add"},
	} {
		t.Run(row.name, func(t *testing.T) {
			upstream := newSonarrFixture(t, row.existing, "standard")
			if row.posterCredentials {
				upstream.series.Images = []map[string]string{{"coverType": "poster", "remoteUrl": "https://user:secret@img.example/p.jpg?apikey=x"}} //nolint:gosec // Deliberate URL credentials verify that series posters omit private URL components.
			}
			upstream.reject = row.reject
			if row.downloading {
				upstream.queue = []int64{201}
			}
			f := seriesAPI(t, upstream)
			saved := f.call("PUT", "/api/requests/defaults?connectionId="+f.connection.ID, map[string]any{"qualityProfileId": 4, "rootFolderPath": "/tv"}, true)
			require.Equal(t, 200, saved.Code, saved.Body.String())
			input := seriesInput(f, row.all)
			delete(input, "qualityProfileId")
			delete(input, "rootFolderPath")
			if row.override {
				input["qualityProfileId"] = 7
				input["rootFolderPath"] = "/tv/override"
			}
			if row.prelude != "" {
				first := seriesInput(f, false)
				want := 200
				switch row.prelude {
				case "rejected all":
					first = seriesInput(f, true)
					upstream.reject = true
					want = 422
				case "invalid season":
					first["seasons"] = []int{99}
					want = 422
				case "season 3":
					first["seasons"] = []int{3}
				case "season 1":
					first["seasons"] = []int{1}
				case "lost add":
					first["seasons"] = []int{3}
					upstream.lostAdd = true
					want = 502
				}
				initial := f.call("POST", "/api/requests", first, true)
				require.Equal(t, want, initial.Code, initial.Body.String())
				upstream.reject = false
				upstream.searches = nil
				f.restart()
			}
			if row.enrichmentFailure {
				seedUnreadableRequestTitle(t, f, f.connection, "tvdb:1234")
			}
			w := f.call("POST", "/api/requests", input, true)
			var record struct {
				ID        string          `json:"id"`
				State     string          `json:"state"`
				PosterURL string          `json:"posterUrl"`
				Series    json.RawMessage `json:"series"`
			}
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &record))
			if row.reject {
				require.Equal(t, 422, w.Code, w.Body.String())
				require.Equal(t, "failed", record.State)
				require.Empty(t, upstream.searches)
				return
			}
			wantStatus := 201
			if row.existing || row.prelude == "lost add" {
				wantStatus = 200
			}
			require.Equal(t, wantStatus, w.Code, w.Body.String())
			require.Equal(t, "accepted", record.State)
			require.NotEmpty(t, record.ID)
			if row.posterCredentials {
				var series struct {
					PosterURL string `json:"posterUrl"`
				}
				require.NoError(t, json.Unmarshal(record.Series, &series))
				require.Equal(t, "https://img.example/p.jpg", series.PosterURL)
				require.Equal(t, series.PosterURL, record.PosterURL)
				require.NotContains(t, w.Body.String(), "user:secret")
				require.NotContains(t, w.Body.String(), "apikey")
			}
			if row.existing {
				require.Zero(t, upstream.adds)
				flags := map[int]bool{0: false, 1: true, 2: true, 3: row.prelude == "season 3"}
				require.Equal(t, flags, seasonFlags(upstream.series))
				expected := []int64{201, 202}
				if row.downloading {
					expected = []int64{202}
				}
				require.Equal(t, [][]int64{expected}, upstream.searches)
				require.False(t, upstream.episodes[3].Monitored, "current file monitoring is preserved")
				require.Equal(t, row.prelude == "season 3", upstream.episodes[4].Monitored, "unrelated episode monitoring is preserved")
			} else {
				require.Equal(t, 1, upstream.adds)
				flags := map[int]bool{0: false, 1: false, 2: true, 3: false}
				future := "none"
				if row.prelude == "lost add" {
					flags[3] = true
					require.Equal(t, [][]int64{{201, 202}}, upstream.searches)
				}
				if row.all {
					flags = map[int]bool{0: false, 1: true, 2: true, 3: true}
					future = "all"
				}
				require.Equal(t, flags, seasonFlags(upstream.series))
				require.Equal(t, future, upstream.series.Future)
				require.True(t, upstream.series.Monitored)
				profile, root := 4, "/tv"
				if row.override {
					profile, root = 7, "/tv/override"
				}
				require.Equal(t, profile, upstream.series.Profile)
				require.Equal(t, root, upstream.series.Root)
			}
			if row.enrichmentFailure {
				unreadable := f.call("GET", "/api/requests/"+record.ID, nil, true)
				require.Equal(t, 500, unreadable.Code, unreadable.Body.String())
				setRequestTitleFiles(t, f, f.connection, `[]`)
			}
			options := f.call("GET", "/api/requests/options?connectionId="+f.connection.ID, nil, true)
			require.Equal(t, 200, options.Code, options.Body.String())
			var current struct {
				Defaults store.RequestDefaults `json:"defaults"`
			}
			require.NoError(t, json.Unmarshal(options.Body.Bytes(), &current))
			require.Equal(t, store.RequestDefaults{RequestTarget: store.RequestTarget{QualityProfileID: 4, RootFolderPath: "/tv"}}, current.Defaults)
			f.restart()
			read := f.call("GET", "/api/requests/"+record.ID, nil, true)
			require.Equal(t, 200, read.Code, read.Body.String())
			var result store.SeriesRequest
			require.NoError(t, json.Unmarshal(read.Body.Bytes(), &result))
			require.EqualValues(t, 1234, result.TVDBID)
			if row.posterCredentials {
				require.JSONEq(t, string(record.Series), string(result.Series))
			}
			if row.existing && row.override {
				require.Equal(t, 9, result.QualityProfileID)
				require.Equal(t, "/tv/keep", result.RootFolderPath)
			}
			if row.prelude == "season 1" {
				require.Equal(t, []int{1, 2}, result.Seasons)
				require.Equal(t, store.SeriesProgress{Total: 4, Current: 2, Episodes: []store.RequestEpisode{
					{ID: 101, Season: 1},
					{ID: 201, Season: 2},
					{ID: 202, Season: 2},
					{ID: 203, Season: 2},
				}}, result.Progress)
			}
			repeated := f.call("POST", "/api/requests", input, true)
			require.Equal(t, 200, repeated.Code, repeated.Body.String())
			require.LessOrEqual(t, upstream.adds, 1)
		})
	}
}

func TestMaintainAllSeasonsAsSeasonsArrive(t *testing.T) {
	for _, row := range []struct {
		name         string
		later        int
		all          bool
		retryFailure bool
		finiteRetry  bool
		manual       bool
	}{
		{name: "later regular season 4", later: 4, all: true},
		{name: "later specials season 0 stays unmonitored", all: true},
		{name: "finite existing-series selection", later: 4},
		{name: "accepted All survives failed re-request", all: true, retryFailure: true},
		{name: "accepted All survives finite re-request", all: true, finiteRetry: true},
		{name: "manual monitoring survives new season", later: 3, all: true, manual: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			upstream := newSonarrFixture(t, true, "anime")
			if row.later == 0 {
				upstream.series.Seasons = upstream.series.Seasons[1:]
			}
			if row.manual {
				upstream.series.Seasons = upstream.series.Seasons[1:3]
				upstream.episodes = append(upstream.episodes[:4], sonarrEpisode{102, 31, 1, false, false})
			}
			f := seriesAPI(t, upstream)
			w := f.call("POST", "/api/requests", seriesInput(f, row.all), true)
			require.Equal(t, 200, w.Code, w.Body.String())
			var record struct {
				ID string `json:"id"`
			}
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &record))
			if row.finiteRetry {
				retry := f.call("POST", "/api/requests", seriesInput(f, false), true)
				require.Equal(t, 200, retry.Code, retry.Body.String())
				require.Equal(t, []int64{201, 202}, upstream.searches[len(upstream.searches)-1], "finite re-request searches only current selection")
			}
			if row.retryFailure {
				upstream.unavailable = true
				retry := f.call("POST", "/api/requests", seriesInput(f, true), true)
				require.Equal(t, 502, retry.Code, retry.Body.String())
				upstream.unavailable = false
			}
			f.restart()
			if row.manual {
				upstream.series.Seasons[0].Monitored = false
				upstream.series.Monitored = false
				upstream.series.Future = "none"
				upstream.episodes[4].Monitored = false
			}
			upstream.series.Seasons = append(upstream.series.Seasons, sonarrSeason{row.later, false})
			upstream.episodes = append(upstream.episodes, sonarrEpisode{401, 31, row.later, false, false})
			beforeSearch := len(upstream.searches)
			poller := f.poller()
			require.NoError(t, poller.Poll(t.Context(), f.connection.ID))
			read := f.call("GET", "/api/requests/"+record.ID, nil, true)
			require.Equal(t, 200, read.Code, read.Body.String())
			var result struct {
				Seasons  []int `json:"seasons"`
				All      bool  `json:"allSeasons"`
				Progress struct {
					Total   int `json:"total"`
					Current int `json:"current"`
				} `json:"progress"`
			}
			require.NoError(t, json.Unmarshal(read.Body.Bytes(), &result))
			switch {
			case row.all && row.later == 0:
				require.True(t, result.All)
				require.Equal(t, []int{1, 2, 3}, result.Seasons)
				require.False(t, seasonFlags(upstream.series)[0], "Plain All seasons never monitors Specials")
				require.False(t, upstream.episodes[len(upstream.episodes)-1].Monitored)
				require.Empty(t, upstream.searches[beforeSearch:])
				require.Equal(t, "all", upstream.series.Future)
				require.Equal(t, 5, result.Progress.Total)
				require.Equal(t, 2, result.Progress.Current)
			case row.all:
				require.True(t, result.All)
				require.Contains(t, result.Seasons, row.later)
				require.True(t, seasonFlags(upstream.series)[row.later])
				require.True(t, upstream.episodes[len(upstream.episodes)-1].Monitored)
				require.False(t, upstream.episodes[3].Monitored, "current-file monitoring stays intact on All polls")
				if row.manual {
					require.Equal(t, []int{1, 2, 3}, result.Seasons)
					require.False(t, seasonFlags(upstream.series)[1], "manual season unmonitoring survives")
					require.False(t, upstream.episodes[4].Monitored, "manual missing-episode unmonitoring survives")
					require.False(t, upstream.series.Monitored, "manual series unmonitoring survives")
					require.Equal(t, "none", upstream.series.Future)
				} else {
					require.Equal(t, "all", upstream.series.Future)
				}
				require.Equal(t, [][]int64{{401}}, upstream.searches[beforeSearch:], "search only the newly arrived season")
				require.Equal(t, 6, result.Progress.Total)
				require.Equal(t, 2, result.Progress.Current)
			default:
				require.False(t, result.All)
				require.Equal(t, []int{2}, result.Seasons)
				require.False(t, seasonFlags(upstream.series)[row.later])
				require.True(t, seasonFlags(upstream.series)[1])
				require.False(t, seasonFlags(upstream.series)[3])
				require.Equal(t, 3, result.Progress.Total)
				require.Equal(t, 1, result.Progress.Current)
				require.Equal(t, "none", upstream.series.Future)
			}
			// An unchanged next pass never searches or broadens an explicit selection.
			before := len(upstream.searches)
			beforeSeries, beforeEpisodes := upstream.series, append([]sonarrEpisode(nil), upstream.episodes...)
			beforeSeries.Seasons = slices.Clone(upstream.series.Seasons)
			require.NoError(t, poller.Poll(t.Context(), f.connection.ID))
			require.Len(t, upstream.searches, before, "polling only reconciles monitoring and progress")
			require.Equal(t, beforeSeries, upstream.series)
			require.Equal(t, beforeEpisodes, upstream.episodes)
		})
	}
}

// A poll snapshot must not overwrite scope accepted while earlier records are
// waiting on Sonarr. Both consumers share the production request serializer.
func TestPollPreservesConcurrentTVRequest(t *testing.T) {
	upstreams := map[int64]*sonarrFixture{}
	for i := int64(0); i < 3; i++ {
		upstream := newSonarrFixture(t, true, "standard")
		upstream.series.ID = 31 + i
		upstream.series.TVDB = 1234 + i
		for j := range upstream.episodes {
			upstream.episodes[j].SeriesID = upstream.series.ID
			upstream.episodes[j].ID += i * 1000
		}
		upstreams[upstream.series.ID] = upstream
	}
	gates := map[int64]chan struct{}{}
	reads := make(chan int64, 3)
	remote := requestTransport(func(r *http.Request) (*http.Response, error) {
		id := int64(31)
		if r.Method != http.MethodGet {
			body, err := io.ReadAll(r.Body)
			require.NoError(t, err)
			r.Body = io.NopCloser(bytes.NewReader(body))
			var command struct {
				Series []struct {
					ID int64 `json:"id"`
				} `json:"series"`
				Episodes []int64 `json:"episodeIds"`
			}
			require.NoError(t, json.Unmarshal(body, &command))
			if len(command.Series) > 0 {
				id = command.Series[0].ID
			} else if len(command.Episodes) > 0 {
				id += command.Episodes[0] / 1000
			}
		} else if tvdb := r.URL.Query().Get("tvdbId"); tvdb != "" {
			value, err := strconv.ParseInt(tvdb, 10, 64)
			require.NoError(t, err)
			id += value - 1234
		} else if series := r.URL.Query().Get("seriesId"); series != "" {
			var err error
			id, err = strconv.ParseInt(series, 10, 64)
			require.NoError(t, err)
		} else if strings.HasPrefix(r.URL.Path, "/base/api/v3/series/") {
			var err error
			id, err = strconv.ParseInt(strings.TrimPrefix(r.URL.Path, "/base/api/v3/series/"), 10, 64)
			require.NoError(t, err)
			reads <- id
			select {
			case <-gates[id]:
			case <-r.Context().Done():
				return nil, r.Context().Err()
			}
		}
		return upstreams[id].remote(r)
	})
	f := newMovieAPI(t, remote)
	var err error
	f.connection, err = f.db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Requests: true}, Kind: "sonarr", Name: "TV", URL: "http://sonarr.invalid/base"}, "request-secret")
	require.NoError(t, err)
	for id := int64(31); id <= 33; id++ {
		input := seriesInput(f, false)
		input["tvdbId"] = upstreams[id].series.TVDB
		w := f.call("POST", "/api/requests", input, true)
		require.Equal(t, 200, w.Code, w.Body.String())
		gates[id] = make(chan struct{}, 1)
	}
	// The store's batch order chooses the last request to extend. All assertions
	// about its accepted scope go through the public request API.
	records, err := f.db.AcceptedSeriesRequests(t.Context(), f.connection)
	require.NoError(t, err)
	require.Len(t, records, 3)
	poller := f.poller()
	pollDone, pollStopped := make(chan error, 1), make(chan struct{})
	go func() {
		defer close(pollStopped)
		pollDone <- poller.Poll(t.Context(), f.connection.ID)
	}()
	unblock := func() {
		for _, gate := range gates {
			select {
			case gate <- struct{}{}:
			default:
			}
		}
	}
	t.Cleanup(func() { unblock(); <-pollStopped })
	var first int64
	select {
	case first = <-reads:
	case <-time.After(5 * time.Second):
		t.Fatal("poll did not reach its first accepted record")
	}
	requestDone, requestStopped := make(chan *httptest.ResponseRecorder, 1), make(chan struct{})
	input := seriesInput(f, false)
	input["tvdbId"], input["seasons"] = records[2].TVDBID, []int{3}
	go func() {
		defer close(requestStopped)
		requestDone <- f.call("POST", "/api/requests", input, true)
	}()
	t.Cleanup(func() { unblock(); <-requestStopped })
	// Slow exchanges allow the queued mutex waiter to run. The mutex may let
	// the poll take another record first, so allow that before checking admission.
	time.Sleep(20 * time.Millisecond)
	gates[first] <- struct{}{}
	select {
	case second := <-reads:
		time.Sleep(20 * time.Millisecond)
		gates[second] <- struct{}{}
	case <-time.After(5 * time.Second):
		t.Fatal("poll did not reach its second accepted record")
	}
	select {
	case w := <-requestDone:
		require.Equal(t, 200, w.Code, w.Body.String())
	case <-time.After(5 * time.Second):
		t.Fatal("submission stayed blocked behind the remaining batch")
	}
	unblock()
	select {
	case err := <-pollDone:
		require.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("poll did not finish")
	}
	read := f.call("GET", "/api/requests/"+records[2].ID, nil, true)
	require.Equal(t, 200, read.Code, read.Body.String())
	var result store.SeriesRequest
	require.NoError(t, json.Unmarshal(read.Body.Bytes(), &result))
	require.Equal(t, []int{2, 3}, result.Seasons, "poll must retain the concurrent re-request's added season")
	require.Equal(t, store.SeriesProgress{Total: 4, Current: 1, Episodes: []store.RequestEpisode{
		{ID: 2201, Season: 2},
		{ID: 2202, Season: 2},
		{ID: 2203, Season: 2},
		{ID: 2301, Season: 3},
	}}, result.Progress)
	require.Equal(t, "accepted", result.State)
}

func TestSeriesTypeDefaults(t *testing.T) {
	for _, row := range []struct {
		name, lookupType, override, wantType, animeRoot, wantRoot string
		genres                                                    []string
		animeProfile, wantProfile                                 int
		managed                                                   bool
	}{
		{name: "detected anime", lookupType: "standard", genres: []string{"aNiMe"}, animeProfile: 7, animeRoot: "/anime", wantType: "anime", wantProfile: 7, wantRoot: "/anime"},
		{name: "standard on same defaults", lookupType: "standard", animeProfile: 7, animeRoot: "/anime", wantType: "standard", wantProfile: 4, wantRoot: "/tv"},
		{name: "anime root fallback", lookupType: "standard", genres: []string{"Anime"}, animeProfile: 7, wantType: "anime", wantProfile: 7, wantRoot: "/tv"},
		{name: "anime profile fallback", lookupType: "standard", genres: []string{"Anime"}, animeRoot: "/anime", wantType: "anime", wantProfile: 4, wantRoot: "/anime"},
		{name: "explicit override", lookupType: "standard", genres: []string{"Anime"}, override: "daily", animeProfile: 7, animeRoot: "/anime", wantType: "daily", wantProfile: 4, wantRoot: "/tv"},
		{name: "explicit anime", lookupType: "standard", override: "anime", animeProfile: 7, animeRoot: "/anime", wantType: "anime", wantProfile: 7, wantRoot: "/anime"},
		{name: "daily with anime genre", lookupType: "daily", genres: []string{"Anime"}, wantType: "daily", wantProfile: 4, wantRoot: "/tv"},
		{name: "managed keeps settings", lookupType: "standard", genres: []string{"Anime"}, override: "anime", managed: true, wantType: "standard", wantProfile: 9, wantRoot: "/tv/keep"},
	} {
		t.Run(row.name, func(t *testing.T) {
			upstream := newSonarrFixture(t, row.managed, row.lookupType)
			upstream.series.Genres = row.genres
			f := seriesAPI(t, upstream)
			saved := f.call("PUT", "/api/requests/defaults?connectionId="+f.connection.ID, map[string]any{"qualityProfileId": 4, "rootFolderPath": "/tv", "anime": map[string]any{"qualityProfileId": row.animeProfile, "rootFolderPath": row.animeRoot}}, true)
			require.Equal(t, 200, saved.Code, saved.Body.String())
			options := f.call("GET", "/api/requests/options?connectionId="+f.connection.ID, nil, true)
			require.Equal(t, 200, options.Code, options.Body.String())
			require.Contains(t, options.Body.String(), `"anime":`)
			lookup := f.call("GET", "/api/requests/search?connectionId="+f.connection.ID+"&term=Example", nil, true)
			require.Equal(t, 200, lookup.Code, lookup.Body.String())
			detected := row.lookupType
			if !row.managed && row.lookupType == "standard" && len(row.genres) > 0 {
				detected = "anime"
			}
			require.Contains(t, lookup.Body.String(), `"seriesType":"`+detected+`"`)
			input := map[string]any{"connectionId": f.connection.ID, "tvdbId": 1234, "seasons": []int{2}}
			if row.override != "" {
				input["seriesType"] = row.override
			}
			response := f.call("POST", "/api/requests", input, true)
			require.Contains(t, []int{200, 201}, response.Code, response.Body.String())
			require.Equal(t, row.wantType, upstream.series.Type)
			require.Equal(t, row.wantProfile, upstream.series.Profile)
			require.Equal(t, row.wantRoot, upstream.series.Root)
			if row.managed {
				require.Zero(t, upstream.adds)
			} else {
				require.Equal(t, 1, upstream.adds)
			}
		})
	}
}

func TestAllSeasonsWithSpecials(t *testing.T) {
	for _, existing := range []bool{false, true} {
		t.Run(strconv.FormatBool(existing), func(t *testing.T) {
			upstream := newSonarrFixture(t, existing, "standard")
			upstream.episodes = append(upstream.episodes, sonarrEpisode{1, 31, 0, false, false})
			f := seriesAPI(t, upstream)
			input := seriesInput(f, true)
			input["seasons"] = []int{0}
			response := f.call("POST", "/api/requests", input, true)
			if existing {
				require.Equal(t, 200, response.Code, response.Body.String())
				require.Equal(t, [][]int64{{201, 202, 301, 1}}, upstream.searches)
				require.False(t, upstream.episodes[3].Monitored)
			} else {
				require.Equal(t, 201, response.Code, response.Body.String())
				require.True(t, upstream.series.Add.Missing)
			}
			require.Equal(t, "all", upstream.series.Future)
			require.Equal(t, map[int]bool{0: true, 1: true, 2: true, 3: true}, seasonFlags(upstream.series))
			var record store.SeriesRequest
			require.NoError(t, json.Unmarshal(response.Body.Bytes(), &record))
			require.True(t, record.AllSeasons)
			require.Equal(t, []int{0, 1, 2, 3}, record.Seasons)

			poller := f.poller()
			before := len(upstream.searches)
			require.NoError(t, poller.Poll(t.Context(), f.connection.ID))
			require.Len(t, upstream.searches, before, "the first poll does not repeat the add or submission search")
			upstream.series.Seasons = append(upstream.series.Seasons, sonarrSeason{4, false})
			upstream.episodes = append(upstream.episodes, sonarrEpisode{401, 31, 4, false, false})
			before = len(upstream.searches)
			require.NoError(t, poller.Poll(t.Context(), f.connection.ID))
			require.Equal(t, [][]int64{{401}}, upstream.searches[before:])
			require.True(t, seasonFlags(upstream.series)[0])
			require.True(t, seasonFlags(upstream.series)[4])
			read := f.call("GET", "/api/requests/"+record.ID, nil, true)
			require.Equal(t, 200, read.Code, read.Body.String())
			require.NoError(t, json.Unmarshal(read.Body.Bytes(), &record))
			require.Equal(t, []int{0, 1, 2, 3, 4}, record.Seasons)
			require.Equal(t, 7, record.Progress.Total)
			var detail struct {
				Ongoing bool `json:"ongoing"`
				Counts  struct {
					Total int `json:"total"`
				} `json:"progressCounts"`
			}
			require.NoError(t, json.Unmarshal(read.Body.Bytes(), &detail))
			require.True(t, detail.Ongoing)
			require.Equal(t, 7, detail.Counts.Total)

			upstream.episodes = append(upstream.episodes, sonarrEpisode{2, 31, 0, false, false})
			upstream.queue = []int64{1}
			before = len(upstream.searches)
			require.NoError(t, poller.Poll(t.Context(), f.connection.ID))
			require.Len(t, upstream.searches, before, "new episodes in monitored seasons are left to Sonarr")
			require.False(t, upstream.episodes[len(upstream.episodes)-1].Monitored)
			before = len(upstream.searches)
			require.NoError(t, poller.Poll(t.Context(), f.connection.ID))
			require.Len(t, upstream.searches, before, "unchanged polls do not repeat searches")
		})
	}
}

func TestAllSeasonsSpecialsLostSearchResponse(t *testing.T) {
	upstream := newSonarrFixture(t, true, "standard")
	f := seriesAPI(t, upstream)
	input := seriesInput(f, true)
	input["seasons"] = []int{0}
	response := f.call("POST", "/api/requests", input, true)
	require.Equal(t, 200, response.Code, response.Body.String())
	upstream.episodes = append(upstream.episodes, sonarrEpisode{1, 31, 0, false, true})
	upstream.lostSearch = true
	response = f.call("POST", "/api/requests", input, true)
	require.Equal(t, 502, response.Code, response.Body.String())
	before := len(upstream.searches)
	require.Contains(t, upstream.searches[before-1], int64(1))
	poller := f.poller()
	require.NoError(t, poller.Poll(t.Context(), f.connection.ID))
	require.Len(t, upstream.searches, before, "polling does not repeat an accepted command whose reply was lost")
}

func TestAllSeasonsSpecialsValidation(t *testing.T) {
	for _, seasons := range [][]int{{1}, {0, 1}} {
		t.Run(fmt.Sprint(seasons), func(t *testing.T) {
			upstream := newSonarrFixture(t, false, "standard")
			f := seriesAPI(t, upstream)
			input := seriesInput(f, true)
			input["seasons"] = seasons
			response := f.call("POST", "/api/requests", input, true)
			require.Equal(t, 400, response.Code, response.Body.String())
			require.Zero(t, upstream.adds)
			require.Zero(t, upstream.writes)
		})
	}
}

func TestAllSeasonsSpecialsArrivalRetriesAfterFailedReconciliation(t *testing.T) {
	upstream := newSonarrFixture(t, true, "standard")
	upstream.series.Seasons = upstream.series.Seasons[1:]
	f := seriesAPI(t, upstream)
	input := seriesInput(f, true)
	input["seasons"] = []int{0}
	response := f.call("POST", "/api/requests", input, true)
	require.Equal(t, 200, response.Code, response.Body.String())

	upstream.series.Seasons = append(upstream.series.Seasons, sonarrSeason{0, false})
	upstream.episodes = append(upstream.episodes, sonarrEpisode{1, 31, 0, false, false})
	upstream.lostSearch = true
	poller := f.poller()
	require.NoError(t, poller.Poll(t.Context(), f.connection.ID))
	var record store.SeriesRequest
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &record))
	saved, err := f.db.SeriesRequest(t.Context(), record.ID, "owner")
	require.NoError(t, err)
	require.NotEmpty(t, saved.Problem)
	before := len(upstream.searches)
	require.NoError(t, poller.Poll(t.Context(), f.connection.ID))
	require.Equal(t, [][]int64{{1}}, upstream.searches[before:], "a failed arrival step is retried on the next poll")
}

func TestAllSeasonsSpecialsArriveLater(t *testing.T) {
	for _, existing := range []bool{false, true} {
		t.Run(strconv.FormatBool(existing), func(t *testing.T) {
			upstream := newSonarrFixture(t, existing, "standard")
			upstream.series.Seasons = upstream.series.Seasons[1:]
			f := seriesAPI(t, upstream)
			input := seriesInput(f, true)
			input["seasons"] = []int{0}
			response := f.call("POST", "/api/requests", input, true)
			require.Contains(t, []int{200, 201}, response.Code, response.Body.String())
			var record store.SeriesRequest
			require.NoError(t, json.Unmarshal(response.Body.Bytes(), &record))
			require.True(t, record.AllSeasons)
			require.Equal(t, []int{0, 1, 2, 3}, record.Seasons)
			require.NotContains(t, seasonFlags(upstream.series), 0)

			upstream.series.Seasons = append(upstream.series.Seasons, sonarrSeason{0, false})
			upstream.episodes = append(upstream.episodes, sonarrEpisode{1, 31, 0, false, false})
			before := len(upstream.searches)
			poller := f.poller()
			require.NoError(t, poller.Poll(t.Context(), f.connection.ID))
			require.True(t, seasonFlags(upstream.series)[0])
			require.True(t, upstream.episodes[len(upstream.episodes)-1].Monitored)
			require.Equal(t, [][]int64{{1}}, upstream.searches[before:])

			upstream.series.Seasons[len(upstream.series.Seasons)-1].Monitored = false
			upstream.episodes[len(upstream.episodes)-1].Monitored = false
			before, writes := len(upstream.searches), upstream.writes
			require.NoError(t, poller.Poll(t.Context(), f.connection.ID))
			require.Len(t, upstream.searches, before)
			require.Equal(t, writes, upstream.writes)
			require.False(t, seasonFlags(upstream.series)[0], "later polls preserve manual monitoring changes")
			require.False(t, upstream.episodes[len(upstream.episodes)-1].Monitored)
		})
	}
}

func TestAllSeasonsSpecialsRerequest(t *testing.T) {
	for _, row := range []struct {
		name                                                 string
		firstAll, firstSpecials, nextAll, nextSpecials, fail bool
	}{
		{name: "plain All keeps accepted Specials", firstAll: true, firstSpecials: true, nextAll: true},
		{name: "Specials upgrades plain All", firstAll: true, nextAll: true, nextSpecials: true},
		{name: "finite re-request keeps All and Specials", firstAll: true, firstSpecials: true},
		{name: "finite Specials upgrades accepted All", firstAll: true, nextSpecials: true},
		{name: "All retains accepted finite Specials", firstSpecials: true, nextAll: true},
		{name: "failed re-request restores Specials", firstAll: true, firstSpecials: true, nextAll: true, fail: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			upstream := newSonarrFixture(t, true, "standard")
			upstream.episodes = append(upstream.episodes, sonarrEpisode{1, 31, 0, false, false})
			f := seriesAPI(t, upstream)
			first := seriesInput(f, row.firstAll)
			if row.firstSpecials {
				first["seasons"] = []int{0}
			}
			response := f.call("POST", "/api/requests", first, true)
			require.Equal(t, 200, response.Code, response.Body.String())
			var accepted store.SeriesRequest
			require.NoError(t, json.Unmarshal(response.Body.Bytes(), &accepted))
			next := seriesInput(f, row.nextAll)
			if row.nextSpecials {
				next["seasons"] = []int{0}
			}
			upstream.episodes[1].HasFile = true
			upstream.unavailable = row.fail
			response = f.call("POST", "/api/requests", next, true)
			if row.fail {
				require.Equal(t, 502, response.Code, response.Body.String())
			} else {
				require.Equal(t, 200, response.Code, response.Body.String())
			}
			var result store.SeriesRequest
			require.NoError(t, json.Unmarshal(response.Body.Bytes(), &result))
			require.True(t, result.AllSeasons)
			require.Equal(t, []int{0, 1, 2, 3}, result.Seasons)
			if row.fail {
				require.Equal(t, accepted.Progress, result.Progress)
			} else {
				require.Equal(t, 3, result.Progress.Current, "successful re-requests retain fresh progress")
			}
		})
	}
}

func TestAllSeasonsSpecialsArrivalDuringRerequest(t *testing.T) {
	for _, row := range []struct {
		name          string
		all, specials bool
	}{
		{name: "plain All", all: true},
		{name: "All with Specials", all: true, specials: true},
		{name: "finite"},
	} {
		t.Run(row.name, func(t *testing.T) {
			upstream := newSonarrFixture(t, true, "standard")
			upstream.series.Seasons = upstream.series.Seasons[1:]
			f := seriesAPI(t, upstream)
			input := seriesInput(f, true)
			input["seasons"] = []int{0}
			response := f.call("POST", "/api/requests", input, true)
			require.Equal(t, 200, response.Code, response.Body.String())

			upstream.series.Seasons = append(upstream.series.Seasons, sonarrSeason{0, false})
			upstream.episodes = append(upstream.episodes, sonarrEpisode{1, 31, 0, false, false})
			upstream.queue = []int64{201, 202, 301}
			next := seriesInput(f, row.all)
			if row.specials {
				next["seasons"] = []int{0}
			}
			before := len(upstream.searches)
			response = f.call("POST", "/api/requests", next, true)
			require.Equal(t, 200, response.Code, response.Body.String())
			require.True(t, seasonFlags(upstream.series)[0], "the submission handles arriving Specials")
			require.True(t, upstream.episodes[len(upstream.episodes)-1].Monitored)
			require.Equal(t, [][]int64{{1}}, upstream.searches[before:])
			var record store.SeriesRequest
			require.NoError(t, json.Unmarshal(response.Body.Bytes(), &record))
			require.True(t, record.AllSeasons)
			require.Equal(t, []int{0, 1, 2, 3}, record.Seasons)

			before = len(upstream.searches)
			poller := f.poller()
			require.NoError(t, poller.Poll(t.Context(), f.connection.ID))
			require.Len(t, upstream.searches, before, "the next poll does not repeat the arrival search")
		})
	}
}

func TestAllSeasonsSpecialsArrivalAfterFailedRerequest(t *testing.T) {
	for _, afterRead := range []bool{false, true} {
		t.Run(strconv.FormatBool(afterRead), func(t *testing.T) {
			upstream := newSonarrFixture(t, true, "standard")
			upstream.series.Seasons = upstream.series.Seasons[1:]
			f := seriesAPI(t, upstream)
			input := seriesInput(f, true)
			input["seasons"] = []int{0}
			response := f.call("POST", "/api/requests", input, true)
			require.Equal(t, 200, response.Code, response.Body.String())
			var accepted store.SeriesRequest
			require.NoError(t, json.Unmarshal(response.Body.Bytes(), &accepted))

			upstream.series.Seasons = append(upstream.series.Seasons, sonarrSeason{0, false})
			upstream.episodes = append(upstream.episodes, sonarrEpisode{1, 31, 0, false, false})
			upstream.reject = afterRead
			upstream.unavailable = !afterRead
			response = f.call("POST", "/api/requests", input, true)
			if afterRead {
				require.Equal(t, 422, response.Code, response.Body.String())
			} else {
				require.Equal(t, 502, response.Code, response.Body.String())
			}
			var failed store.SeriesRequest
			require.NoError(t, json.Unmarshal(response.Body.Bytes(), &failed))
			require.JSONEq(t, string(accepted.Series), string(failed.Series), "a failed submission retains the old series snapshot")
			require.Equal(t, accepted.Seasons, failed.Seasons)
			require.Equal(t, accepted.Progress, failed.Progress)

			upstream.reject, upstream.unavailable = false, false
			before := len(upstream.searches)
			poller := f.poller()
			require.NoError(t, poller.Poll(t.Context(), f.connection.ID))
			require.True(t, seasonFlags(upstream.series)[0])
			require.True(t, upstream.episodes[len(upstream.episodes)-1].Monitored)
			require.Equal(t, [][]int64{{1}}, upstream.searches[before:], "the poll handles arrival after a failed submission")
		})
	}
}

func TestSeriesSearchEnrichmentFailure(t *testing.T) {
	for _, count := range []int{1, 2} {
		t.Run(strconv.Itoa(count)+" managed hits", func(t *testing.T) {
			upstream := newSonarrFixture(t, true, "standard")
			hits := []sonarrSeries{upstream.series}
			if count == 2 {
				other := upstream.series
				other.ID, other.TVDB, other.Title = 32, 5678, "Another"
				hits = append(hits, other)
			}
			f := seriesAPI(t, upstream)
			f.transport = requestTransport(func(r *http.Request) (*http.Response, error) {
				switch strings.TrimPrefix(r.URL.Path, "/base") {
				case "/api/v3/series/lookup":
					return upstream.response(200, hits), nil
				case "/api/v3/series/31", "/api/v3/series":
					return upstream.response(500, map[string]string{"message": "unavailable"}), nil
				default:
					return upstream.remote(r)
				}
			})
			f.restart()
			response := f.call("GET", "/api/requests/search?connectionId="+f.connection.ID+"&term=Example", nil, true)
			require.Equal(t, 200, response.Code, response.Body.String())
			var got []sonarrSeries
			require.NoError(t, json.Unmarshal(response.Body.Bytes(), &got))
			require.Len(t, got, len(hits))
			for i, hit := range hits {
				require.Equal(t, hit.ID, got[i].ID)
				require.Equal(t, hit.TVDB, got[i].TVDB)
				require.Equal(t, hit.Title, got[i].Title)
				require.Equal(t, hit.Seasons, got[i].Seasons)
			}
		})
	}
}
