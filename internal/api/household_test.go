// SPDX-License-Identifier: GPL-2.0-or-later

package api_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/api"
	"github.com/curatebrr/curatebrr/internal/auth"
	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
)

func TestHouseholdJourney(t *testing.T) {
	for _, base := range []string{"/", "/curatebrr/"} {
		t.Run(base, func(t *testing.T) {
			ctx := t.Context()
			var writes []string
			var managed bool
			f := newMovieAPI(t, requestTransport(func(r *http.Request) (*http.Response, error) {
				if r.Method != "GET" {
					writes = append(writes, r.URL.Path)
					defer func() { _ = r.Body.Close() }()
				}
				switch r.Method + " " + r.URL.Path {
				case "GET /3/trending/movie/day":
					return radarrResponse(200, `{"results":[{"id":42,"title":"Snow","overview":"private-tmdb","poster_path":"/poster.jpg"}]}`), nil
				case "GET /3/configuration":
					return radarrResponse(200, `{"images":{"secure_base_url":"https://image.tmdb.org/t/p/","poster_sizes":["w342"]}}`), nil
				case "GET /3/movie/42":
					return radarrResponse(200, `{"id":42,"original_language":"de","title":"Snow"}`), nil
				case "GET /base/api/v3/movie/lookup":
					if r.URL.Query().Get("term") == "fail" {
						return radarrResponse(503, `{"message":"private-upstream"}`), nil
					}
					return radarrResponse(200, `[{"id":9876,"tmdbId":42,"title":"Snow","monitored":true,"hasFile":true,"titleSlug":"private-slug","posterUrl":"https://private-arr.invalid","tags":[12345],"movieFile":{"id":54321},"overview":"private-text"}]`), nil
				case "GET /base/api/v3/movie":
					if managed {
						return radarrResponse(200, `[{"id":51,"tmdbId":42,"title":"Snow","monitored":true,"tags":[1]}]`), nil
					}
					return radarrResponse(200, "[]"), nil
				case "GET /base/api/v3/qualityprofile":
					return radarrResponse(200, `[{"id":4,"name":"private-profile"}]`), nil
				case "GET /base/api/v3/rootfolder":
					return radarrResponse(200, `[{"path":"/private-media"}]`), nil
				case "GET /base/api/v3/tag":
					return radarrResponse(200, `[{"id":1,"label":"private-tag"}]`), nil
				case "POST /base/api/v3/movie":
					body, err := io.ReadAll(r.Body)
					require.NoError(t, err)
					require.Contains(t, string(body), `"tags":[1]`)
					managed = true
					return radarrResponse(201, `{"id":51,"tmdbId":42,"title":"Snow","monitored":true,"tags":[1]}`), nil
				}
				t.Errorf("unexpected call %s %s", r.Method, r.URL.Path)
				return radarrResponse(500, "private-unexpected"), nil
			}))
			var err error
			f.router, err = api.NewRouter(auth.New(f.db, false, auth.WithCookiePath(base)), nil, api.WithBaseURL(base), api.WithGroups(f.db, groups.Providers{TMDB: true}), api.WithRequests(f.requests.Routes()), api.WithHousehold(f.requests.HouseholdRoutes()))
			require.NoError(t, err)
			require.NoError(t, f.db.SaveTMDBKey(ctx, "private-key"))
			require.NoError(t, f.db.SaveRequestRules(ctx, []store.RequestRule{{Name: "private-rule", Kind: "movie", ConnectionID: f.connection.ID, OriginalLanguage: "de", Tags: []store.RequestTag{{ID: 1, Label: "private-tag"}}}}))
			call := func(cookie, method, path, body string, status int) *httptest.ResponseRecorder {
				t.Helper()
				req := httptest.NewRequestWithContext(ctx, method, base+path, strings.NewReader(body))
				req.Header.Set("Content-Type", "application/json")
				if cookie == "owner" {
					req.Header.Set("X-API-Key", f.apiKey)
				} else {
					req.Header.Set("Cookie", cookie)
				}
				w := httptest.NewRecorder()
				f.router.ServeHTTP(w, req)
				require.Equal(t, status, w.Code, "%s %s %s", method, path, w.Body.String())
				require.Equal(t, "no-store", w.Header().Get("Cache-Control"))
				if cookie != "owner" {
					for _, s := range []string{"private-", f.connection.ID, "radarr", "request-secret", "connectionId", "destination", "tags", "qualityProfile", "rootFolder", "Tautulli", "watched", "viewer", "ownerId", "requesterId", "reason", "automatic"} {
						require.NotContains(t, w.Body.String(), s)
					}
				}
				return w
			}
			account := func(name string) (string, string) {
				t.Helper()
				credentials := `{"username":"` + name + `","password":"test-only-password"`
				created := call("owner", "POST", "api/auth/requesters", credentials+`,"enabled":true,"movies":true}`, 201)
				var a store.Requester
				require.NoError(t, json.Unmarshal(created.Body.Bytes(), &a))
				signed := call("", "POST", "auth/sign-in", credentials+"}", 200)
				return signed.Result().Cookies()[0].String(), a.ID
			}
			one, id := account("reader")
			two, _ := account("guest")
			const root = "api/household/"
			const list = root + "requests"
			get := func(user, path string) string { return call(user, "GET", path, "", 200).Body.String() }
			require.JSONEq(t, `[{"kind":"movie","titleId":42,"title":"Snow"}]`, get(one, root+"search?kind=movie&term=snow"))
			require.JSONEq(t, `{"kind":"movie","titleId":42,"title":"Snow"}`, get(one, root+"title?kind=movie&titleId=42"))
			require.JSONEq(t, `[{"kind":"movie","titleId":42,"title":"Snow","poster":"https://image.tmdb.org/t/p/w342/poster.jpg"}]`, get(one, root+"discover?kind=movie"))
			call(one, "GET", root+"search?kind=movie&term=fail", "", 503)
			call(one, "GET", root+"search?kind=movie&term=test&connectionId=private", "", 400)
			call(one, "GET", root+"discover?kind=tv", "", 403)
			call("owner", "GET", list, "", 403)
			for _, field := range []string{`"requesterId":"other"`, `"automatic":true`, `"state":"approved"`, `"choice":"Home"`, `"connectionId":"other"`, `"edits":{"tags":[]}`, `"overrideConnectionId":"other"`, `"tagGeneration":0`, `"reason":"ok"`} {
				call(one, "POST", list, `{"kind":"movie","titleId":42,"submissionId":"new",`+field+"}", 400)
			}
			add := func(user string) string {
				t.Helper()
				data := call(user, "POST", list, `{"kind":"movie","titleId":42,"submissionId":"new"}`, 200)
				var a []struct{ ID string }
				require.NoError(t, json.Unmarshal(data.Body.Bytes(), &a))
				require.Len(t, a, 1)
				return a[0].ID
			}
			first := add(one)
			require.JSONEq(t, "[]", get(two, list))
			second := add(two)
			require.NotEqual(t, first, second)
			check := func(user, approval, status string) string {
				t.Helper()
				body := get(user, list)
				require.JSONEq(t, `[{"kind":"movie","id":"`+approval+`","titleId":42,"title":"Snow","status":"`+status+`"}]`, body)
				return body
			}
			duplicate := func(user, key, expected string) {
				t.Helper()
				response := call(user, "POST", list, `{"kind":"movie","titleId":42,"submissionId":"`+key+`"}`, 200)
				require.JSONEq(t, expected, response.Body.String())
			}
			duplicate(one, "before", check(one, first, "pending"))
			check(two, second, "pending")
			call(two, "GET", list+"?requesterId="+id, "", 400)
			const queue = "api/requests/approvals"
			const decision = `{"revision":1,"reason":"private-review"}`
			require.Contains(t, get("owner", queue), "private-rule")
			call(one, "POST", queue+"/"+first+"/approve", decision, 403)
			call(two, "POST", "api/requests", `{"tmdbId":42}`, 403)
			call("owner", "POST", queue+"/"+second+"/decline", decision, 200)
			call("owner", "PUT", "api/auth/requesters/"+id, `{"enabled":true,"tv":true}`, 200)
			call("owner", "POST", queue+"/"+first+"/approve", decision, 403)
			require.JSONEq(t, "[]", get(one, list))
			duplicate(two, "again", check(two, second, "declined"))
			require.Empty(t, writes)
			call("owner", "PUT", "api/auth/requesters/"+id, `{"enabled":true,"movies":true}`, 200)
			call("owner", "POST", queue+"/"+first+"/approve", decision, 200)
			call("owner", "POST", queue+"/"+first+"/approve", decision, 200)
			require.Equal(t, []string{"/base/api/v3/movie"}, writes)
			require.JSONEq(t, "[]", get("owner", queue))
			call("owner", "PUT", "api/auth/requesters/"+id, `{"enabled":true,"movies":true,"autoMovies":true}`, 200)
			duplicate(one, "after", check(one, first, "approved"))
			require.JSONEq(t, `{"kind":"movie","titleId":42,"title":"Snow"}`, get(one, root+"title?kind=movie&titleId=42"))
			require.Len(t, writes, 1)
			plex, err := f.db.CreateConnection(ctx, store.Connection{Uses: &groups.Uses{Requests: true, Playback: true, Refreshes: true}, Kind: "plex", Name: "private-plex", URL: "http://private-plex.invalid", Libraries: []store.Library{{ID: "video", Paths: []string{"/private-media"}}}, SelectedLibraries: []string{"video"}}, "fixture")
			require.NoError(t, err)
			title := store.ArrTitle{ID: 51, Key: "/private-media/Snow", Path: "/private-media/Snow", ExternalID: "tmdb:42", Files: []store.ArrFile{{Path: "/private-media/Snow/file.mkv", Size: 42}}}
			files := []store.LibraryFile{{LibraryID: "video", Path: title.Files[0].Path, Size: 42, Identities: []string{"tmdb:42"}}}
			before, err := f.db.ArrTitles(ctx, f.connection.ID)
			require.NoError(t, err)
			require.NoError(t, f.db.SaveLibraryCompare(ctx, plex, []store.CompareSource{{Connection: f.connection, Before: before, Titles: []store.ArrTitle{title}}}, files, nil, true, f.db.RequestTime(), "", nil, ""))
			available := check(one, first, "available")
			declined := check(two, second, "declined")
			play := store.ViewerPlay{Viewer: store.Viewer{NativeID: "private-person", Name: "private-viewer"}, Play: store.Play{ServerKind: "plex", ServerID: "private-server", Source: "recorder", NativeID: "private-play", TMDBID: new(int64(42)), Completed: new(true), StartedAt: "2026-12-01T12:00:00Z", EndedAt: "2026-12-01T14:00:00Z"}}
			require.NoError(t, f.db.BeginWatchSync(ctx, plex, "private-server"))
			require.NoError(t, f.db.SaveWatchPage(ctx, plex, "private-server", []store.ViewerPlay{play}, nil, true))
			watch, err := f.db.MovieRequestWatch(ctx, 42)
			require.NoError(t, err)
			require.NotNil(t, watch)
			require.Equal(t, available, get(one, list))
			require.Equal(t, declined, get(two, list))
			managed = false
			require.JSONEq(t, `{"kind":"movie","titleId":42,"title":"Snow","pastRequests":["`+first+`"]}`, get(one, root+"title?kind=movie&titleId=42"))
			require.JSONEq(t, `{"kind":"movie","titleId":42,"title":"Snow"}`, get(two, root+"title?kind=movie&titleId=42"))
			duplicate(one, "after", available)
			require.Len(t, writes, 1)
			f.connection.URL = "http://replacement.invalid/base"
			_, err = f.db.UpdateConnection(ctx, f.connection, nil)
			require.NoError(t, err)
			require.JSONEq(t, `{"kind":"movie","titleId":42,"title":"Snow","pastRequests":["`+first+`"]}`, get(one, root+"title?kind=movie&titleId=42"))
			renewed := call(one, "POST", list, `{"kind":"movie","titleId":42,"submissionId":"replacement"}`, 200)
			require.Contains(t, renewed.Body.String(), `"status":"pending"`)
			require.NotContains(t, renewed.Body.String(), first)
			duplicate(one, "replacement-again", renewed.Body.String())
			require.Len(t, writes, 1)
			call("owner", "PUT", "api/auth/requesters/"+id, `{}`, 200)
			call(one, "GET", list, "", 401)
			call("owner", "PUT", "api/auth/requesters/"+id, `{"enabled":true,"movies":true}`, 200)
			call(one, "GET", list, "", 401)
			_, err = f.db.CreateConnection(ctx, store.Connection{Uses: &groups.Uses{Requests: true}, Kind: "lidarr", Name: "Albums", URL: "http://music.invalid"}, "music")
			require.NoError(t, err)
			chooseSources(t, f.db, groups.MusicBrainz)
			rt, err := f.db.Runtime(ctx)
			require.NoError(t, err)
			require.True(t, rt.Resolution.AlbumDiscovery)
			require.False(t, rt.Resolution.VideoDiscovery)
			call(two, "GET", root+"discover?kind=movie", "", 404)
			call("owner", "GET", root+"screens", "", 403)
			require.JSONEq(t, `{"paused":false,"discover":false,"movies":true,"tv":false,"downloads":true}`, get(two, root+"screens"))
			require.NotContains(t, get(two, "auth/status"), "groups")
			require.JSONEq(t, `[{"kind":"movie","titleId":42,"title":"Snow"}]`, get(two, root+"search?kind=movie&term=snow"))
			chooseSources(t, f.db, groups.TMDBAPI, groups.MusicBrainz)
			catalog := call(two, "GET", root+"discover?kind=movie", "", 200)
			require.JSONEq(t, `[{"kind":"movie","titleId":42,"title":"Snow"}]`, catalog.Body.String())
			require.Equal(t, "selected,tmdbApi", catalog.Header().Get("Curatebrr-Sources"))
			screens := call(two, "GET", root+"screens", "", 200)
			require.Equal(t, "selected,tmdbApi", screens.Header().Get("Curatebrr-Sources"))
			require.JSONEq(t, `{"paused":false,"discover":true,"movies":true,"tv":false,"downloads":true}`, screens.Body.String())
			snap, err := f.db.GroupSettings(ctx, groups.Providers{TMDB: true})
			require.NoError(t, err)
			snap.Settings.Groups[groups.Requests].Options[groups.Household] = false
			require.NoError(t, f.db.SaveGroupSettings(ctx, snap, snap.Settings))
			require.JSONEq(t, `{"paused":true,"discover":false,"movies":false,"tv":false,"downloads":false}`, get(two, root+"screens"))
			call(two, "GET", list, "", 404)
			call(two, "POST", root+"sign-out", "", 204)
			call(two, "GET", list, "", 401)
		})
	}
}
