// SPDX-License-Identifier: GPL-2.0-or-later

package api_test

import (
	"bytes"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/api"
	"github.com/curatebrr/curatebrr/internal/auth"
	"github.com/curatebrr/curatebrr/internal/connections"
	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/requests"
	"github.com/curatebrr/curatebrr/internal/store"
	"github.com/curatebrr/curatebrr/internal/store/storetest"
)

type requestTransport func(*http.Request) (*http.Response, error)

func (f requestTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type movieAPI struct {
	t          *testing.T
	db         *store.Store
	path       string
	connection store.Connection
	router     http.Handler
	apiKey     string
	transport  http.RoundTripper
	requests   *requests.Service
	logs       logBuffer
}

// testClock jumps forward when asked to wait. MusicBrainz spacing state is
// process-wide, so every fixture shares one clock that never moves backwards.
// It starts in 1970, so a service on the wall clock never waits behind it.
// The reverse does not hold: once a wall-clock service in this test binary
// calls MusicBrainz, this clock jumps to wall time and stays ahead of it, and
// later wall-clock requests really sleep. Only movieAPI fixtures call
// MusicBrainz today.
type testClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *testClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *testClock) After(d time.Duration) <-chan time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
	fired := make(chan time.Time, 1)
	fired <- c.now
	return fired
}

var musicBrainzClock = &testClock{now: time.Unix(0, 0)}

var emptyMovieDB struct {
	once sync.Once
	data []byte
}

func writeEmptyMovieDB(t *testing.T, path string) {
	t.Helper()
	emptyMovieDB.once.Do(func() {
		const name = "empty.db"
		dir := t.TempDir()
		db, err := storetest.Open(t.Context(), filepath.Join(dir, name))
		require.NoError(t, err)
		require.NoError(t, db.Close())
		data, err := fs.ReadFile(os.DirFS(dir), name)
		require.NoError(t, err)
		emptyMovieDB.data = data
	})
	require.NotEmpty(t, emptyMovieDB.data, "empty database initialization failed in an earlier fixture")
	require.NoError(t, os.WriteFile(path, emptyMovieDB.data, 0o600))
}

func newMovieAPI(t *testing.T, remote http.RoundTripper, address ...string) *movieAPI {
	t.Helper()
	f := &movieAPI{t: t, path: filepath.Join(t.TempDir(), "requests.db"), apiKey: "request-owner-api-key", transport: remote}
	writeEmptyMovieDB(t, f.path)
	var err error
	f.db, err = storetest.Open(t.Context(), f.path)
	require.NoError(t, err)
	base := "http://radarr.invalid/base"
	if len(address) > 0 {
		base = address[0]
	}
	f.connection, err = f.db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Requests: true, Refreshes: true}, Kind: "radarr", Name: "Movies", URL: base}, "request-secret")
	require.NoError(t, err)
	f.requests = requests.New(f.db, zerolog.New(&f.logs), remote, requests.WithClock(musicBrainzClock))
	f.router, err = api.NewRouter(auth.New(f.db, false), connections.New(f.db, nil, zerolog.Nop()), api.WithRequests(f.requests.Routes()), api.WithActivity(http.HandlerFunc(f.requests.Activity)), api.WithActivityOpen(http.HandlerFunc(f.requests.OpenActivity)))
	require.NoError(t, err)
	// Real setup and sign-in are proven in internal/auth; an argon2id hash per fixture is too slow.
	_, err = f.db.CreateOwner(t.Context(), "owner", "soren", "unused")
	require.NoError(t, err)
	hash := sha256.Sum256([]byte(f.apiKey))
	require.NoError(t, f.db.RotateAPIKey(t.Context(), "owner", hex.EncodeToString(hash[:])))
	t.Cleanup(func() { require.NoError(t, f.db.Close()) })
	return f
}

func (f *movieAPI) call(method, target string, value any, signedIn bool) *httptest.ResponseRecorder {
	f.t.Helper()
	data, err := json.Marshal(value)
	require.NoError(f.t, err)
	r := httptest.NewRequestWithContext(f.t.Context(), method, target, bytes.NewReader(data))
	r.Header.Set("Content-Type", "application/json")
	if signedIn {
		r.Header.Set("X-API-Key", f.apiKey)
	}
	w := httptest.NewRecorder()
	f.router.ServeHTTP(w, r)
	return w
}

func (f *movieAPI) restart(options ...store.Option) {
	f.t.Helper()
	require.NoError(f.t, f.db.Close())
	var err error
	f.db, err = storetest.Open(f.t.Context(), f.path, options...)
	require.NoError(f.t, err)
	f.requests = requests.New(f.db, zerolog.New(&f.logs), f.transport, requests.WithClock(musicBrainzClock))
	f.router, err = api.NewRouter(auth.New(f.db, false), connections.New(f.db, nil, zerolog.Nop()), api.WithRequests(f.requests.Routes()), api.WithActivity(http.HandlerFunc(f.requests.Activity)), api.WithActivityOpen(http.HandlerFunc(f.requests.OpenActivity)))
	require.NoError(f.t, err)
}

func radarrResponse(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(bytes.NewBufferString(body))}
}

func TestLookUpMovies(t *testing.T) {
	for _, row := range []struct {
		name, term, body          string
		status, wantStatus, count int
	}{
		{"known title", "Arrival", `[{"tmdbId":329865,"imdbId":"tt2543164","title":"Arrival","year":2016,"titleSlug":"arrival-329865"}]`, 200, 200, 1},
		{"empty result", "unknown", `[]`, 200, 200, 0},
		{"arr unavailable", "Arrival", `{}`, 503, 502, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			calls := 0
			f := newMovieAPI(t, requestTransport(func(r *http.Request) (*http.Response, error) {
				calls++
				require.Equal(t, "radarr.invalid", r.URL.Host, "lookup must never fall back to TMDB")
				require.Equal(t, "/base/api/v3/movie/lookup", r.URL.Path)
				require.Equal(t, row.term, r.URL.Query().Get("term"))
				require.Equal(t, "request-secret", r.Header.Get("X-Api-Key"))
				return radarrResponse(row.status, row.body), nil
			}))
			w := f.call("GET", "/api/requests/search?connectionId="+f.connection.ID+"&term="+url.QueryEscape(row.term), nil, true)
			require.Equal(t, row.wantStatus, w.Code, w.Body.String())
			require.Equal(t, 1, calls)
			if row.wantStatus == 200 {
				var movies []struct {
					TMDB int64  `json:"tmdbId"`
					IMDB string `json:"imdbId"`
				}
				require.NoError(t, json.Unmarshal(w.Body.Bytes(), &movies))
				require.Len(t, movies, row.count)
				if row.count > 0 {
					require.EqualValues(t, 329865, movies[0].TMDB)
					require.Equal(t, "tt2543164", movies[0].IMDB)
				}
			}
		})
	}
}

func TestEnforceOwnerAccess(t *testing.T) {
	for _, row := range []struct {
		name                 string
		signedIn, ownerField bool
		status, writes       int
	}{
		{name: "owner session", signedIn: true, status: 201, writes: 1},
		{name: "anonymous", status: 401},
		{name: "caller owner field rejected", signedIn: true, ownerField: true, status: 400},
	} {
		t.Run(row.name, func(t *testing.T) {
			writes := 0
			f := newMovieAPI(t, requestTransport(func(r *http.Request) (*http.Response, error) {
				require.Equal(t, "radarr.invalid", r.URL.Host)
				if r.Method != "GET" {
					writes++
				}
				if r.URL.Path == "/base/api/v3/movie/lookup" {
					return radarrResponse(200, `[{"tmdbId":329865,"title":"Arrival","year":2016}]`), nil
				}
				if r.Method == "POST" && r.URL.Path == "/base/api/v3/movie" {
					return radarrResponse(201, `{"id":31,"tmdbId":329865,"title":"Arrival","titleSlug":"arrival-329865"}`), nil
				}
				return radarrResponse(200, `[]`), nil
			}))
			input := map[string]any{"connectionId": f.connection.ID, "tmdbId": 329865, "qualityProfileId": 4, "rootFolderPath": "/movies"}
			if row.ownerField {
				input["ownerId"] = "forged-owner"
			}
			w := f.call("POST", "/api/requests", input, row.signedIn)
			require.Equal(t, row.status, w.Code, w.Body.String())
			require.Equal(t, row.writes, writes)
			if row.status == 201 {
				var record struct {
					ID      string `json:"id"`
					OwnerID string `json:"ownerId"`
				}
				require.NoError(t, json.Unmarshal(w.Body.Bytes(), &record))
				owner, err := f.db.UserByUsername(t.Context(), "soren")
				require.NoError(t, err)
				require.Equal(t, owner.ID, record.OwnerID)
				require.NotEmpty(t, record.ID)
				f.restart()
				read := f.call("GET", "/api/requests/"+record.ID, nil, true)
				require.Equal(t, 200, read.Code, read.Body.String())
				require.Contains(t, read.Body.String(), owner.ID)
			} else if !row.signedIn {
				require.JSONEq(t, `{"error":"Sign in required"}`, w.Body.String())
			}
		})
	}
}

func TestReadAndRetainRequestDefaults(t *testing.T) {
	for _, row := range []struct {
		name                    string
		override, removed       bool
		wantProfile, wantStatus int
	}{
		{"saved profile and root", false, false, 4, 201},
		{"request override retains saved defaults", true, false, 7, 201},
		{"removed upstream profile exposes validation", false, true, 4, 422},
	} {
		t.Run(row.name, func(t *testing.T) {
			removed, writes := false, 0
			f := newMovieAPI(t, requestTransport(func(r *http.Request) (*http.Response, error) {
				switch r.URL.Path {
				case "/base/api/v3/movie/lookup":
					return radarrResponse(200, `[{"tmdbId":329865,"title":"Arrival","year":2016}]`), nil
				case "/base/api/v3/qualityprofile":
					if removed {
						return radarrResponse(200, `[{"id":7,"name":"Ultra HD"}]`), nil
					}
					return radarrResponse(200, `[{"id":4,"name":"HD"},{"id":7,"name":"Ultra HD"}]`), nil
				case "/base/api/v3/rootfolder":
					return radarrResponse(200, `[{"id":1,"path":"/movies"}]`), nil
				case "/base/api/v3/movie":
					if r.Method == "GET" {
						return radarrResponse(200, `[]`), nil
					}
					writes++
					var input struct {
						Profile int    `json:"qualityProfileId"`
						Root    string `json:"rootFolderPath"`
					}
					require.NoError(t, json.NewDecoder(r.Body).Decode(&input))
					require.Equal(t, row.wantProfile, input.Profile)
					require.Equal(t, "/movies", input.Root)
					if removed {
						return radarrResponse(400, `[{"propertyName":"QualityProfileId","errorMessage":"Quality profile does not exist"}]`), nil
					}
					return radarrResponse(201, `{"id":31,"tmdbId":329865,"title":"Arrival"}`), nil
				default:
					t.Fatalf("unexpected upstream %s %s", r.Method, r.URL)
					return nil, nil
				}
			}))
			saved := f.call("PUT", "/api/requests/defaults?connectionId="+f.connection.ID, map[string]any{"qualityProfileId": 4, "rootFolderPath": "/movies"}, true)
			require.Equal(t, 200, saved.Code, saved.Body.String())
			f.restart()
			removed = row.removed
			readOptions := func() {
				t.Helper()
				w := f.call("GET", "/api/requests/options?connectionId="+f.connection.ID, nil, true)
				require.Equal(t, 200, w.Code, w.Body.String())
				var body struct {
					Defaults struct {
						Profile int    `json:"qualityProfileId"`
						Root    string `json:"rootFolderPath"`
					} `json:"defaults"`
					Profiles []struct {
						ID   int    `json:"id"`
						Name string `json:"name"`
					} `json:"qualityProfiles"`
					Roots []struct {
						Path string `json:"path"`
					} `json:"rootFolders"`
				}
				require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
				require.Equal(t, 4, body.Defaults.Profile)
				require.Equal(t, "/movies", body.Defaults.Root)
				require.Equal(t, "/movies", body.Roots[0].Path)
				if removed {
					require.Len(t, body.Profiles, 1)
					require.Equal(t, 7, body.Profiles[0].ID)
				} else {
					require.Len(t, body.Profiles, 2)
					require.Equal(t, "HD", body.Profiles[0].Name)
				}
			}
			readOptions()
			input := map[string]any{"connectionId": f.connection.ID, "tmdbId": 329865}
			if row.override {
				input["qualityProfileId"] = 7
			}
			w := f.call("POST", "/api/requests", input, true)
			require.Equal(t, row.wantStatus, w.Code, w.Body.String())
			require.Equal(t, 1, writes)
			if removed {
				require.Contains(t, w.Body.String(), "Quality profile does not exist")
			}
			readOptions()
		})
	}
}

func TestSubmitMovieIntent(t *testing.T) {
	for _, row := range []struct {
		name                                                                                                 string
		managed, hasFile, downloading, repeat, interrupted, acceptedBeforeInterruption, rejected             bool
		interruptedSearch, replacement, encodedSecret, unmonitored, reconciliationFailure, enrichmentFailure bool
		status, adds, searches, queueReads, monitors                                                         int
	}{
		{name: "new movie", status: 201, adds: 1},
		{name: "successful add survives unreadable enrichment", enrichmentFailure: true, status: 201, adds: 1},
		{name: "managed current file", managed: true, hasFile: true, status: 200},
		{name: "managed missing movie", managed: true, status: 200, searches: 1, queueReads: 1},
		{name: "managed downloading movie", managed: true, downloading: true, status: 200, queueReads: 1},
		{name: "accepted add still missing searches again after restart", repeat: true, status: 200, adds: 1, searches: 1, queueReads: 1},
		{name: "accepted add retries failed queue reconciliation", repeat: true, reconciliationFailure: true, status: 200, adds: 1, searches: 1, queueReads: 2},
		{name: "accepted add downloading skips search", repeat: true, downloading: true, status: 200, adds: 1, queueReads: 1},
		{name: "accepted search still missing searches again", managed: true, repeat: true, status: 200, searches: 2, queueReads: 2},
		{name: "managed unmonitored missing movie", managed: true, unmonitored: true, status: 200, searches: 1, queueReads: 1, monitors: 1},
		{name: "interrupted accepted add", repeat: true, interrupted: true, acceptedBeforeInterruption: true, status: 200, adds: 1},
		{name: "interrupted unaccepted add", repeat: true, interrupted: true, status: 201, adds: 2},
		{name: "arr rejection retained", rejected: true, status: 422, adds: 1},
		{name: "interrupted managed search retries", managed: true, repeat: true, interruptedSearch: true, status: 200, searches: 2, queueReads: 2},
		{name: "replacement Radarr has independent intent", repeat: true, replacement: true, status: 200, adds: 1, searches: 1, queueReads: 1},
		{name: "encoded connection secrets stay write-only", rejected: true, encodedSecret: true, status: 422, adds: 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			managed, adds, searches, identityReads, queueReads, monitors, lookups := row.managed, 0, 0, 0, 0, 0, 0
			monitored := !row.unmonitored
			movie := `{"id":31,"tmdbId":329865,"imdbId":"tt2543164","title":"Arrival","year":2016,"titleSlug":"arrival-329865","hasFile":false,"monitored":true}`
			if row.unmonitored {
				movie = strings.Replace(movie, `"monitored":true`, `"monitored":false`, 1)
			}
			if row.hasFile {
				movie = `{"id":31,"tmdbId":329865,"title":"Arrival","hasFile":true}`
			}
			remote := requestTransport(func(r *http.Request) (*http.Response, error) {
				require.Equal(t, "radarr.invalid", r.URL.Host)
				require.Equal(t, "request-secret", r.Header.Get("X-Api-Key"))
				endpoint := strings.Replace(r.URL.Path, "/replacement/", "/base/", 1)
				switch {
				case r.Method == "GET" && endpoint == "/base/api/v3/movie/lookup":
					lookups++
					require.Equal(t, "tmdb:329865", r.URL.Query().Get("term"))
					return radarrResponse(200, `[{"tmdbId":329865,"title":"Arrival","year":2016}]`), nil
				case r.Method == "GET" && endpoint == "/base/api/v3/movie":
					identityReads++
					require.Equal(t, "329865", r.URL.Query().Get("tmdbId"), "reconcile the selected identity without reading the full library")
					if managed {
						return radarrResponse(200, "["+movie+"]"), nil
					}
					return radarrResponse(200, `[]`), nil
				case r.Method == "GET" && endpoint == "/base/api/v3/queue/details":
					queueReads++
					if row.reconciliationFailure && queueReads == 1 {
						return radarrResponse(503, `{}`), nil
					}
					require.Equal(t, "31", r.URL.Query().Get("movieId"))
					if row.downloading {
						return radarrResponse(200, `[{"movieId":31,"status":"downloading"}]`), nil
					}
					return radarrResponse(200, `[]`), nil
				case r.Method == "POST" && endpoint == "/base/api/v3/movie":
					adds++
					require.GreaterOrEqual(t, identityReads, adds, "each add must follow reconciliation")
					var input struct {
						TMDB      int64  `json:"tmdbId"`
						Title     string `json:"title"`
						Year      int    `json:"year"`
						Profile   int    `json:"qualityProfileId"`
						Root      string `json:"rootFolderPath"`
						Monitored bool   `json:"monitored"`
						Options   struct {
							Monitor string `json:"monitor"`
							Search  bool   `json:"searchForMovie"`
						} `json:"addOptions"`
					}
					require.NoError(t, json.NewDecoder(r.Body).Decode(&input))
					if input.Title == "" {
						return radarrResponse(500, `{"message":"Object reference not set to an instance of an object."}`), nil
					}
					require.EqualValues(t, 329865, input.TMDB)
					require.Equal(t, "Arrival", input.Title)
					require.Equal(t, 2016, input.Year)
					require.Equal(t, 7, input.Profile)
					require.Equal(t, "/selected-movies", input.Root)
					require.True(t, input.Monitored)
					require.Equal(t, "movieOnly", input.Options.Monitor)
					require.True(t, input.Options.Search)
					if row.rejected {
						if row.encodedSecret {
							return radarrResponse(400, `[{"errorMessage":"Quality profile does not exist /api/v3/movie?token=alpha+beta"}]`), nil
						}
						return radarrResponse(400, `[{"errorMessage":"Quality profile does not exist request-secret"}]`), nil
					}
					if row.interrupted && adds == 1 {
						managed = row.acceptedBeforeInterruption
						return nil, errors.New("connection lost after send")
					}
					managed = true
					return radarrResponse(201, movie), nil
				case r.Method == "PUT" && endpoint == "/base/api/v3/movie/editor":
					monitors++
					data, err := io.ReadAll(r.Body)
					require.NoError(t, err)
					require.JSONEq(t, `{"movieIds":[31],"monitored":true}`, string(data))
					monitored = true
					return radarrResponse(200, `[]`), nil
				case r.Method == "POST" && endpoint == "/base/api/v3/command":
					require.True(t, monitored, "enable monitoring before searching")
					searches++
					data, err := io.ReadAll(r.Body)
					require.NoError(t, err)
					require.JSONEq(t, `{"name":"MoviesSearch","movieIds":[31]}`, string(data))
					if row.interruptedSearch && searches == 1 {
						return nil, errors.New("connection lost before search acceptance")
					}
					return radarrResponse(201, `{"id":12}`), nil
				default:
					t.Fatalf("unexpected upstream %s %s", r.Method, r.URL)
					return nil, nil
				}
			})
			address := "http://radarr.invalid/base"
			if row.encodedSecret {
				address += "?token=alpha%20beta"
			}
			f := newMovieAPI(t, remote, address)
			if row.enrichmentFailure {
				seedUnreadableRequestTitle(t, f, f.connection, "tmdb:329865")
			}
			input := map[string]any{"connectionId": f.connection.ID, "tmdbId": 329865, "qualityProfileId": 7, "rootFolderPath": "/selected-movies"}
			w := f.call("POST", "/api/requests", input, true)
			if row.enrichmentFailure {
				require.Equal(t, 201, w.Code, w.Body.String())
			}
			var first struct {
				ID string `json:"id"`
			}
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &first))
			require.NotEmpty(t, first.ID)
			if row.repeat {
				switch {
				case row.interrupted || row.interruptedSearch:
					require.Equal(t, 502, w.Code)
				case row.managed:
					require.Equal(t, 200, w.Code)
				default:
					require.Equal(t, 201, w.Code)
				}
				if row.replacement {
					updated := f.call("PUT", "/api/connections/"+f.connection.ID, map[string]any{"kind": "radarr", "name": "Replacement movies", "url": "http://radarr.invalid/replacement", "credential": "request-secret"}, true)
					require.Equal(t, 200, updated.Code, updated.Body.String())
				}
				f.restart()
				w = f.call("POST", "/api/requests", input, true)
				if row.reconciliationFailure {
					require.Equal(t, 502, w.Code, w.Body.String())
					f.restart()
					w = f.call("POST", "/api/requests", input, true)
				}
			}
			require.Equal(t, row.status, w.Code, w.Body.String())
			require.Equal(t, row.adds, adds)
			require.Equal(t, row.adds, lookups)
			require.Equal(t, row.searches, searches)
			require.Equal(t, row.queueReads, queueReads)
			require.Equal(t, row.monitors, monitors)
			var record struct {
				ID      string `json:"id"`
				Owner   string `json:"ownerId"`
				State   string `json:"state"`
				Problem string `json:"problem"`
				Movie   struct {
					ID   int `json:"id"`
					TMDB int `json:"tmdbId"`
				} `json:"movie"`
			}
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &record))
			if row.replacement {
				require.NotEqual(t, first.ID, record.ID)
			} else {
				require.Equal(t, first.ID, record.ID)
			}
			owner, err := f.db.UserByUsername(t.Context(), "soren")
			require.NoError(t, err)
			require.Equal(t, owner.ID, record.Owner)
			if row.rejected {
				require.Equal(t, "failed", record.State)
				require.Contains(t, record.Problem, "Quality profile does not exist", "the upstream rejection reaches the owner, with secrets removed")
			} else {
				require.Equal(t, "accepted", record.State)
				require.Equal(t, 31, record.Movie.ID)
				require.Equal(t, 329865, record.Movie.TMDB)
			}
			require.NotContains(t, w.Body.String(), "request-secret")
			if row.encodedSecret {
				for _, secret := range []string{"alpha+beta", "alpha%20beta", "alpha beta"} {
					require.NotContains(t, w.Body.String(), secret)
				}
			}
			if row.enrichmentFailure {
				setRequestTitleFiles(t, f, f.connection, `[]`)
			}
			f.restart()
			read := f.call("GET", "/api/requests/"+record.ID, nil, true)
			require.Equal(t, 200, read.Code, read.Body.String())
			if row.enrichmentFailure {
				require.Contains(t, read.Body.String(), `"state":"accepted"`)
			} else {
				require.JSONEq(t, w.Body.String(), read.Body.String())
			}
		})
	}
}

func TestMovieLookupFailureRetainsNoAddIntent(t *testing.T) {
	for _, row := range []struct {
		name, body string
		status     int
	}{
		{"unavailable", `{"message":"Radarr unavailable"}`, 503},
		{"different identity", `[{"tmdbId":1,"title":"Another movie","year":2000}]`, 200},
	} {
		t.Run(row.name, func(t *testing.T) {
			managed, searches := false, 0
			f := newMovieAPI(t, requestTransport(func(r *http.Request) (*http.Response, error) {
				switch {
				case r.Method == "GET" && r.URL.Path == "/base/api/v3/movie":
					if managed {
						return radarrResponse(200, `[{"id":31,"tmdbId":329865,"title":"Arrival","hasFile":false,"monitored":true}]`), nil
					}
					return radarrResponse(200, `[]`), nil
				case r.Method == "GET" && r.URL.Path == "/base/api/v3/movie/lookup":
					require.Equal(t, "tmdb:329865", r.URL.Query().Get("term"))
					return radarrResponse(row.status, row.body), nil
				case managed && r.Method == "GET" && r.URL.Path == "/base/api/v3/queue/details":
					return radarrResponse(200, `[]`), nil
				case managed && r.Method == "POST" && r.URL.Path == "/base/api/v3/command":
					searches++
					return radarrResponse(201, `{"id":12}`), nil
				default:
					t.Fatalf("unexpected upstream %s %s", r.Method, r.URL)
					return nil, nil
				}
			}))
			input := map[string]any{"connectionId": f.connection.ID, "tmdbId": 329865, "qualityProfileId": 4, "rootFolderPath": "/movies"}
			response := f.call("POST", "/api/requests", input, true)
			require.Equal(t, 502, response.Code, response.Body.String())
			var result struct {
				State string `json:"state"`
			}
			require.NoError(t, json.Unmarshal(response.Body.Bytes(), &result))
			require.Equal(t, "failed", result.State)
			// The movie appears in Radarr without our add. A retained add intent
			// would treat it as our add and skip the search the owner asked for.
			managed = true
			retried := f.call("POST", "/api/requests", input, true)
			require.Equal(t, 200, retried.Code, retried.Body.String())
			require.Equal(t, 1, searches)
		})
	}
}

func seedUnreadableRequestTitle(t *testing.T, f *movieAPI, c store.Connection, externalID string) {
	t.Helper()
	require.NoError(t, f.db.SaveArrPoll(t.Context(), c, time.Now(), nil, []store.ArrTitle{{ID: 31, ExternalID: externalID}}, true))
	setRequestTitleFiles(t, f, c, "unreadable")
}

func setRequestTitleFiles(t *testing.T, f *movieAPI, c store.Connection, files string) {
	t.Helper()
	seed, err := sql.Open("sqlite", f.path)
	require.NoError(t, err)
	defer func() { require.NoError(t, seed.Close()) }()
	_, err = seed.ExecContext(t.Context(), `UPDATE arr_titles SET files=? WHERE connection_id=?`, files, c.ID)
	require.NoError(t, err)
}
