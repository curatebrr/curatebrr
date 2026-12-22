// SPDX-License-Identifier: GPL-2.0-or-later

package requests

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
	"github.com/curatebrr/curatebrr/internal/store/storetest"
)

type approvalArr struct {
	sync.Mutex
	movie        Movie
	series       Series
	tags         []store.RequestTag
	writes       []string
	searches     [][]int64
	lost         string
	queued       bool
	unmonitored  []int64
	files        []int64
	alternatives bool
}

func (a *approvalArr) RoundTrip(r *http.Request) (*http.Response, error) {
	a.Lock()
	defer a.Unlock()
	path := strings.TrimPrefix(r.URL.Path, "/api/v3/")
	w := httptest.NewRecorder()
	var response any = []int{}
	if r.Method != "GET" {
		a.writes = append(a.writes, path)
		defer func() { _ = r.Body.Close() }()
	}
	switch r.Method + " " + path {
	case "GET qualityprofile":
		response = []qualityProfile{{ID: 4, Name: "House"}}
		if a.alternatives {
			response = []qualityProfile{{ID: 4, Name: "House"}, {ID: 5, Name: "Other"}}
		}
	case "GET rootfolder":
		response = []rootFolder{{Path: "/media"}}
		if a.alternatives {
			response = []rootFolder{{Path: "/media"}, {Path: "/other"}}
		}
	case "GET tag":
		response = a.tags
	case "GET movie/lookup":
		response = []Movie{{TMDBID: 42, Title: "Snow"}}
	case "GET series/lookup":
		response = []Series{{TVDBID: 42, Title: "Winter", Type: "standard", Seasons: []Season{{Number: 1}, {Number: 2}, {Number: 3}}}}
	case "GET movie":
		if a.movie.ID > 0 {
			response = []Movie{a.movie}
		}
	case "GET series":
		if a.series.ID > 0 {
			response = []Series{a.series}
		}
	case "POST movie":
		if err := json.NewDecoder(r.Body).Decode(&a.movie); err != nil {
			return nil, err
		}
		a.movie.ID = 51
		response = a.movie
	case "POST series":
		if err := json.NewDecoder(r.Body).Decode(&a.series); err != nil {
			return nil, err
		}
		a.series.ID = 52
		response = a.series
	case "GET queue/details":
		if a.queued {
			response = []map[string]int{{"movieId": 51, "episodeId": 101}}
		}
	case "GET episode":
		episodes := []episode{{ID: 101, SeriesID: 52, Season: 1, Monitored: true}, {ID: 102, SeriesID: 52, Season: 2, Monitored: true}, {ID: 103, SeriesID: 52, Season: 3, Monitored: true}}
		if len(a.series.Seasons) == 4 {
			episodes = append(episodes, episode{ID: 104, SeriesID: 52, Season: 4, Monitored: true})
		}
		for i, e := range episodes {
			episodes[i].Monitored = !slices.Contains(a.unmonitored, e.ID)
			episodes[i].HasFile = slices.Contains(a.files, e.ID)
		}
		response = episodes
	case "PUT episode/monitor":
		var v struct{ EpisodeIDs []int64 }
		if err := json.NewDecoder(r.Body).Decode(&v); err != nil {
			return nil, err
		}
		for _, id := range v.EpisodeIDs {
			if !slices.Contains(a.unmonitored, id) {
				return nil, errors.New("episode monitored twice")
			}
			a.unmonitored = slices.DeleteFunc(a.unmonitored, func(n int64) bool { return n == id })
		}
	case "POST seasonpass":
		var v struct{ Series []Series }
		if err := json.NewDecoder(r.Body).Decode(&v); err != nil {
			return nil, err
		}
		for _, s := range v.Series {
			for _, season := range s.Seasons {
				a.series.Seasons[season.Number-1] = season
			}
		}
	case "PUT movie/editor", "PUT series/editor":
		var v struct {
			Tags      []int64
			Monitored *bool
		}
		if err := json.NewDecoder(r.Body).Decode(&v); err != nil {
			return nil, err
		}
		if path == "movie/editor" {
			a.movie.Tags = append(a.movie.Tags, v.Tags...)
			if v.Monitored != nil {
				a.movie.Monitored = *v.Monitored
			}
		} else {
			a.series.Tags = append(a.series.Tags, v.Tags...)
		}
	case "POST command":
		var v struct{ EpisodeIDs []int64 }
		if err := json.NewDecoder(r.Body).Decode(&v); err != nil {
			return nil, err
		}
		a.searches = append(a.searches, v.EpisodeIDs)
	default:
		return nil, errors.New("unexpected " + r.Method + " " + path)
	}
	if a.lost == path && r.Method != "GET" {
		a.lost = ""
		return nil, errors.New("reply lost")
	}
	if err := json.NewEncoder(w).Encode(response); err != nil {
		return nil, err
	}
	return w.Result(), nil
}

type approvalFixture struct {
	db         *store.Store
	service    *Service
	arr        *approvalArr
	path       string
	connection store.Connection
	one, two   string
}

func (f *approvalFixture) open(t *testing.T) {
	t.Helper()
	db, err := storetest.Open(t.Context(), f.path)
	require.NoError(t, err)
	f.db = db
	f.service = New(db, zerolog.Nop(), f.arr)
}

func approvalSetup(t *testing.T, kind string) *approvalFixture {
	t.Helper()
	f := &approvalFixture{path: filepath.Join(t.TempDir(), "approval.db"), arr: &approvalArr{tags: []store.RequestTag{{ID: 1, Label: "shared"}, {ID: 2, Label: "manual"}}}}
	f.open(t)
	t.Cleanup(func() { require.NoError(t, f.db.Close()) })
	ctx := t.Context()
	_, err := f.db.CreateOwner(ctx, "owner", "local", "fixture")
	require.NoError(t, err)
	p := store.RequestPermissions{Enabled: true, Movies: kind == "movie", TV: kind == "tv"}
	f.one, err = f.db.CreateRequester(ctx, "first", "fixture", p)
	require.NoError(t, err)
	f.two, err = f.db.CreateRequester(ctx, "second", "fixture", p)
	require.NoError(t, err)
	f.connection, err = f.db.CreateConnection(ctx, store.Connection{Uses: &groups.Uses{Requests: true, Refreshes: true}, Kind: arrKind(kind), Name: "Home", URL: "http://home.invalid"}, "fixture")
	require.NoError(t, err)
	return f
}

func (f *approvalFixture) ask(t *testing.T, user string, seasons ...int) store.Approval {
	t.Helper()
	kind := "movie"
	if len(seasons) > 0 {
		kind = "tv"
	}
	a, err := f.service.propose(t.Context(), user, kind, 42, store.ApprovalScope{Source: f.connection.ID, Seasons: seasons})
	require.NoError(t, err)
	return a
}

func TestApprovalOverlap(t *testing.T) {
	for _, kind := range []string{"movie", "tv"} {
		t.Run(kind, func(t *testing.T) {
			f := approvalSetup(t, kind)
			ctx := t.Context()
			var left, right []int
			if kind == "tv" {
				left = []int{1, 2}
				right = []int{2, 3}
			}
			a, b := f.ask(t, f.one, left...), f.ask(t, f.two, right...)
			require.Empty(t, f.arr.writes)
			var wg sync.WaitGroup
			errs := make(chan error, 4)
			for _, v := range []store.Approval{a, b, b, a} {
				wg.Go(func() { _, err := f.service.approve(ctx, "owner", v.ID, v.Revision, "ok"); errs <- err })
			}
			wg.Wait()
			close(errs)
			for err := range errs {
				require.NoError(t, err)
			}
			for _, v := range []store.Approval{a, b} {
				history, err := f.db.Approvals(ctx, v.RequesterID)
				require.NoError(t, err)
				require.Len(t, history, 1)
				require.Equal(t, "approved", history[0].State)
				require.Equal(t, v.Scope, history[0].Scope)
				require.Equal(t, "owner", history[0].DecidedBy)
				require.Equal(t, "ok", history[0].Reason)
				rows, err := f.db.OwnerRequests(ctx, v.RequesterID)
				require.NoError(t, err)
				require.Len(t, rows, 1)
				require.Equal(t, history[0].RequestID, rows[0].ID)
			}
			if kind == "movie" {
				require.Equal(t, []string{"movie"}, f.arr.writes)
				return
			}
			require.Equal(t, []string{"series", "seasonpass", "command"}, f.arr.writes)
			require.Len(t, f.arr.searches, 1)
			require.Len(t, f.arr.searches[0], 1)
			require.NotContains(t, f.arr.searches[0], int64(102))
			for _, season := range f.arr.series.Seasons {
				require.True(t, season.Monitored)
			}
		})
	}
}

func TestApprovalRecovery(t *testing.T) {
	for _, lost := range []string{"series", "movie", "command", "movie/editor", "file"} {
		t.Run(lost, func(t *testing.T) {
			kind := "movie"
			var seasons []int
			if lost == "series" {
				kind = "tv"
				seasons = []int{1, 2}
			}
			f := approvalSetup(t, kind)
			ctx := t.Context()
			file := lost == "file"
			if file {
				lost = "command"
			}
			if lost == "command" || lost == "movie/editor" {
				f.arr.movie = Movie{ID: 51, TMDBID: 42, Monitored: true, HasFile: lost == "movie/editor"}
			}
			a := f.ask(t, f.one, seasons...)
			if lost == "movie/editor" {
				var err error
				a, err = f.service.reviewApproval(ctx, "owner", a.ID, a.Revision, store.ApprovalEdits{TagConnectionID: f.connection.ID, TagGeneration: new(int64), Tags: f.arr.tags})
				require.NoError(t, err)
			}
			f.arr.lost = lost
			_, err := f.service.approve(ctx, "owner", a.ID, a.Revision, "go")
			require.Error(t, err)
			require.Equal(t, []string{lost}, f.arr.writes)
			require.NoError(t, f.db.Close())
			f.open(t)
			if lost == "command" {
				_, err = f.service.approve(ctx, "owner", a.ID, a.Revision, "go")
				require.Error(t, err)
				f.arr.queued = !file
				f.arr.movie.HasFile = file
			}
			for range 2 {
				done, err := f.service.approve(ctx, "owner", a.ID, a.Revision, "go")
				require.NoError(t, err)
				require.Equal(t, "approved", done.State)
			}
			require.Equal(t, []string{lost}, f.arr.writes)
		})
	}
}

func TestApprovalRechecks(t *testing.T) {
	for _, change := range []string{"removed rule tag", "renamed", "deleted", "replaced", "revoked", "declined", "availability"} {
		t.Run(change, func(t *testing.T) {
			ctx := t.Context()
			f := approvalSetup(t, "movie")
			rule := store.RequestRule{Name: "House", Kind: "movie", Choice: "Local", ConnectionID: f.connection.ID, Tags: slices.Clone(f.arr.tags[:1])}
			require.NoError(t, f.db.SaveRequestRules(ctx, []store.RequestRule{rule}))
			a, err := f.service.propose(ctx, f.one, "movie", 42, store.ApprovalScope{Choice: "Local", Source: f.connection.ID})
			require.NoError(t, err)
			a, err = f.service.reviewApproval(ctx, "owner", a.ID, a.Revision, store.ApprovalEdits{Tags: f.arr.tags[1:], TagGeneration: new(int64), TagConnectionID: f.connection.ID})
			require.NoError(t, err)
			require.Len(t, a.Destination.Tags, 2)
			require.Len(t, a.Edits.Tags, 1)
			switch change {
			case "removed rule tag":
				rule.Tags = nil
				require.NoError(t, f.db.SaveRequestRules(ctx, []store.RequestRule{rule}))
			case "renamed":
				f.arr.tags[1].Label = "changed"
			case "deleted":
				f.arr.tags = f.arr.tags[:1]
			case "replaced":
				c := f.connection
				c.URL = "http://replacement.invalid"
				c, err = f.db.UpdateConnection(ctx, c, nil)
				require.NoError(t, err)
				rule.ArrGeneration = c.ArrGeneration
				require.NoError(t, f.db.SaveRequestRules(ctx, []store.RequestRule{rule}))
			case "revoked":
				require.NoError(t, f.db.SetRequestPermissions(ctx, f.one, store.RequestPermissions{Enabled: true, TV: true}))
			case "declined":
				_, err = f.db.DeclineApproval(ctx, "owner", a, "no")
				require.NoError(t, err)
			case "availability":
				require.NoError(t, f.db.SaveMovieDefaults(ctx, f.connection.ID, store.RequestDefaults{MinimumAvailability: "released"}))
			}
			require.NoError(t, f.db.Close())
			f.open(t)
			next, err := f.service.approve(ctx, "owner", a.ID, a.Revision, "ok")
			require.Error(t, err)
			require.Empty(t, f.arr.writes)
			if change == "removed rule tag" || change == "availability" {
				require.ErrorIs(t, err, store.ErrApprovalChanged)
				require.Greater(t, next.Revision, a.Revision)
				_, err = f.service.approve(ctx, "owner", next.ID, next.Revision, "reviewed")
				require.NoError(t, err)
				if change == "removed rule tag" {
					require.Equal(t, []int64{2}, f.arr.movie.Tags)
				}
			}
		})
	}
}

type approvalDestinations map[string]*approvalArr

func (servers approvalDestinations) RoundTrip(r *http.Request) (*http.Response, error) {
	return servers[r.URL.Host].RoundTrip(r)
}

func TestApprovalDistinctDestinations(t *testing.T) {
	for _, kind := range []string{"movie", "tv"} {
		t.Run(kind, func(t *testing.T) {
			ctx := t.Context()
			f := approvalSetup(t, kind)
			second := &approvalArr{tags: []store.RequestTag{{ID: 1, Label: "different"}, {ID: 9, Label: "other"}}}
			f.service.transport = approvalDestinations{"home.invalid": f.arr, "second.invalid": second}
			c, err := f.db.CreateConnection(ctx, store.Connection{Uses: &groups.Uses{Requests: true, Refreshes: true}, Kind: arrKind(kind), Name: "Second", URL: "http://second.invalid"}, "fixture")
			require.NoError(t, err)
			rules := []store.RequestRule{
				{Name: "Home", Choice: "House", ConnectionID: f.connection.ID, Kind: kind, Tags: f.arr.tags[:1]},
				{Name: "Other", Choice: "Cabin", ConnectionID: c.ID, Kind: kind, Tags: second.tags[1:]},
			}
			require.NoError(t, f.db.SaveRequestRules(ctx, rules))
			scope := store.ApprovalScope{Source: f.connection.ID}
			if kind == "tv" {
				scope.Seasons = []int{1}
			}
			for _, rule := range rules {
				scope.Choice = rule.Choice
				a, err := f.service.propose(ctx, f.one, kind, 42, scope)
				require.NoError(t, err)
				done, err := f.service.approve(ctx, "owner", a.ID, a.Revision, "ok")
				require.NoError(t, err)
				require.Equal(t, rule.ConnectionID, done.Destination.ConnectionID)
			}
			require.Len(t, f.arr.writes, 1)
			require.Len(t, second.writes, 1)
			rows, err := f.db.OwnerRequests(ctx, f.one)
			require.NoError(t, err)
			require.Len(t, rows, 2)
			scope.Choice = "House"
			a, err := f.service.propose(ctx, f.two, kind, 42, scope)
			require.NoError(t, err)
			require.True(t, a.Destination.Managed)
			edits := store.ApprovalEdits{OverrideConnectionID: c.ID, TagConnectionID: f.connection.ID, TagGeneration: new(int64), Tags: f.arr.tags[:1]}
			_, err = f.service.reviewApproval(ctx, "owner", a.ID, a.Revision, edits)
			require.Error(t, err)
			edits.TagConnectionID = c.ID
			edits.Tags = second.tags[:1]
			updated, err := f.service.reviewApproval(ctx, "owner", a.ID, a.Revision, edits)
			require.NoError(t, err)
			require.Equal(t, "House", updated.Scope.Choice)
			require.Equal(t, second.tags[:1], updated.Destination.Tags)
			_, err = f.service.approve(ctx, "owner", a.ID, a.Revision, "stale")
			require.ErrorIs(t, err, store.ErrApprovalChanged)
			_, err = f.service.approve(ctx, "owner", a.ID, updated.Revision, "override")
			require.NoError(t, err)
			require.Len(t, f.arr.writes, 1)
			if kind == "movie" {
				require.Equal(t, []int64{1}, f.arr.movie.Tags)
				require.Equal(t, []int64{9, 1}, second.movie.Tags)
			} else {
				require.Equal(t, []int64{1}, f.arr.series.Tags)
				require.Equal(t, []int64{9, 1}, second.series.Tags)
			}
		})
	}
}

type beforeApprovalWrite struct {
	http.RoundTripper
	intercept func(*http.Request) int
}

func (w beforeApprovalWrite) RoundTrip(r *http.Request) (*http.Response, error) {
	if code := w.intercept(r); code != 0 {
		response := httptest.NewRecorder()
		response.WriteHeader(code)
		return response.Result(), nil
	}
	return w.RoundTripper.RoundTrip(r)
}

func TestApprovalChangeDuringLookup(t *testing.T) {
	for _, kind := range []string{"movie", "tv"} {
		for _, change := range []string{"rule", "catalog", "revoked", "unavailable", "rejected"} {
			t.Run(kind+"/"+change, func(t *testing.T) {
				f := approvalSetup(t, kind)
				ctx := t.Context()
				rule := store.RequestRule{Name: "House", Kind: kind, ConnectionID: f.connection.ID, Tags: slices.Clone(f.arr.tags[:1])}
				require.NoError(t, f.db.SaveRequestRules(ctx, []store.RequestRule{rule}))
				var seasons []int
				if kind == "tv" {
					seasons = []int{1}
				}
				a := f.ask(t, f.one, seasons...)
				injected := false
				f.service.transport = beforeApprovalWrite{f.arr, func(r *http.Request) int {
					if change == "rejected" && r.Method == "POST" {
						injected = true
						return 422
					}
					if injected || !strings.HasSuffix(r.URL.Path, "/lookup") {
						return 0
					}
					current, err := f.db.Approval(ctx, a.ID)
					require.NoError(t, err)
					if current.State != "approving" {
						return 0
					}
					injected = true
					switch change {
					case "rule":
						rule.Tags = nil
						require.NoError(t, f.db.SaveRequestRules(ctx, []store.RequestRule{rule}))
					case "catalog":
						f.arr.tags[0].Label = "changed"
					case "revoked":
						require.NoError(t, f.db.SetRequestPermissions(ctx, f.one, store.RequestPermissions{}))
					case "unavailable":
						return 503
					}
					return 0
				}}
				_, err := f.service.approve(ctx, "owner", a.ID, a.Revision, "go")
				require.Error(t, err)
				require.True(t, injected)
				require.Empty(t, f.arr.writes)
				require.NoError(t, f.db.Close())
				f.open(t)
				saved, err := f.db.Approval(ctx, a.ID)
				require.NoError(t, err)
				require.Equal(t, "pending", saved.State)
				require.Greater(t, saved.Revision, a.Revision)
				if change == "rejected" || change == "unavailable" {
					rule.Tags = nil
					require.NoError(t, f.db.SaveRequestRules(ctx, []store.RequestRule{rule}))
					fresh, err := f.service.reviewApproval(ctx, "owner", a.ID, saved.Revision, store.ApprovalEdits{})
					require.NoError(t, err)
					_, err = f.service.approve(ctx, "owner", a.ID, fresh.Revision, "retry")
					require.NoError(t, err)
					require.Len(t, f.arr.writes, 1)
				} else {
					_, err = f.db.DeclineApproval(ctx, "owner", saved, "cancel")
					require.NoError(t, err)
				}
			})
		}
	}
}

func TestApprovalAfterRemoval(t *testing.T) {
	for _, kind := range []string{"movie", "tv"} {
		t.Run(kind, func(t *testing.T) {
			f := approvalSetup(t, kind)
			ctx := t.Context()
			var seasons []int
			if kind == "tv" {
				seasons = []int{1}
			}
			first := f.ask(t, f.one, seasons...)
			overlap := f.ask(t, f.two, seasons...)
			approve := func(a store.Approval) error {
				_, err := f.service.approve(ctx, "owner", a.ID, a.Revision, "ok")
				return err
			}
			require.NoError(t, approve(first))
			f.arr.movie, f.arr.series = Movie{}, Series{}
			require.NoError(t, f.db.Close())
			f.open(t)
			require.NoError(t, approve(first))
			require.Error(t, approve(overlap))
			require.Len(t, f.arr.writes, 1)

			next := f.ask(t, f.one, seasons...)
			other := f.ask(t, f.two, seasons...)
			for range 2 {
				f.service.transport = beforeApprovalWrite{f.arr, func(r *http.Request) int {
					if r.Method == "POST" {
						return 422
					}
					return 0
				}}
				require.Error(t, approve(next))
				require.NoError(t, f.db.Close())
				f.open(t)
				var err error
				next, err = f.db.Approval(ctx, next.ID)
				require.NoError(t, err)
				require.Equal(t, "pending", next.State)
				overlap, err = f.db.Approval(ctx, overlap.ID)
				require.NoError(t, err)
				require.Error(t, approve(overlap))
				require.Len(t, f.arr.writes, 1)
			}
			require.NoError(t, approve(next))
			require.NoError(t, approve(other))
			require.NoError(t, approve(next))
			require.NoError(t, approve(first))
			require.Len(t, f.arr.writes, 2)
			require.Equal(t, f.arr.writes[0], f.arr.writes[1])
		})
	}
}

func TestApprovalRestoresMovieMonitoring(t *testing.T) {
	f := approvalSetup(t, "movie")
	ctx := t.Context()
	a, b := f.ask(t, f.one), f.ask(t, f.two)
	_, err := f.service.approve(ctx, "owner", a.ID, a.Revision, "ok")
	require.NoError(t, err)
	f.arr.movie.Monitored = false
	f.arr.lost = "movie/editor"
	_, err = f.service.approve(ctx, "owner", b.ID, b.Revision, "ok")
	require.Error(t, err)
	require.True(t, f.arr.movie.Monitored)
	require.NoError(t, f.db.Close())
	f.open(t)
	for range 2 {
		done, err := f.service.approve(ctx, "owner", b.ID, b.Revision, "ok")
		require.NoError(t, err)
		require.Equal(t, "approved", done.State)
	}
	require.Equal(t, []string{"movie", "movie/editor", "command"}, f.arr.writes)
}

func TestApprovalOverrideAfterOtherAdd(t *testing.T) {
	f := approvalSetup(t, "movie")
	ctx := t.Context()
	a, b := f.ask(t, f.one), f.ask(t, f.two)
	_, err := f.service.approve(ctx, "owner", a.ID, a.Revision, "ok")
	require.NoError(t, err)
	c, err := f.db.CreateConnection(ctx, store.Connection{Uses: &groups.Uses{Requests: true, Refreshes: true}, Kind: "radarr", Name: "Second", URL: "http://second.invalid"}, "fixture")
	require.NoError(t, err)
	second := &approvalArr{movie: Movie{ID: 55, TMDBID: 42, HasFile: true}}
	f.service.transport = beforeApprovalWrite{approvalDestinations{"home.invalid": f.arr, "second.invalid": second}, func(r *http.Request) int {
		if strings.HasSuffix(r.URL.Path, "/qualityprofile") {
			return 503
		}
		return 0
	}}
	reviewed, err := f.service.reviewApproval(ctx, "owner", b.ID, b.Revision, store.ApprovalEdits{OverrideConnectionID: c.ID})
	require.NoError(t, err)
	require.True(t, reviewed.Destination.Managed)
	done, err := f.service.approve(ctx, "owner", b.ID, reviewed.Revision, "ok")
	require.NoError(t, err)
	require.Equal(t, c.ID, done.Destination.ConnectionID)
	require.Empty(t, second.writes)
	require.Equal(t, []string{"movie"}, f.arr.writes)
}

func TestApprovalAllSeasonsRecovery(t *testing.T) {
	f := approvalSetup(t, "tv")
	ctx := t.Context()
	a, err := f.service.propose(ctx, f.one, "tv", 42, store.ApprovalScope{Source: f.connection.ID, AllSeasons: true})
	require.NoError(t, err)
	f.arr.lost = "series"
	_, err = f.service.approve(ctx, "owner", a.ID, a.Revision, "ok")
	require.Error(t, err)
	require.NoError(t, f.db.Close())
	f.open(t)
	f.arr.series.Seasons = append(f.arr.series.Seasons, Season{Number: 4, Monitored: true})
	for range 2 {
		_, err = f.service.approve(ctx, "owner", a.ID, a.Revision, "ok")
		require.NoError(t, err)
	}
	require.Equal(t, [][]int64{{104}}, f.arr.searches)
	require.Equal(t, []string{"series", "command"}, f.arr.writes)
}

func TestApprovalReconfirmAfterDispatch(t *testing.T) {
	f := approvalSetup(t, "movie")
	ctx := t.Context()
	rule := store.RequestRule{Name: "House", Kind: "movie", ConnectionID: f.connection.ID, Tags: f.arr.tags[:1]}
	require.NoError(t, f.db.SaveRequestRules(ctx, []store.RequestRule{rule}))
	a := f.ask(t, f.one)
	f.arr.lost = "movie"
	_, err := f.service.approve(ctx, "owner", a.ID, a.Revision, "ok")
	require.Error(t, err)
	require.NoError(t, f.db.Close())
	f.open(t)
	rule.Tags = nil
	require.NoError(t, f.db.SaveRequestRules(ctx, []store.RequestRule{rule}))
	changed, err := f.service.approve(ctx, "owner", a.ID, a.Revision, "ok")
	require.ErrorIs(t, err, store.ErrApprovalChanged)
	require.Equal(t, "approving", changed.State)
	other, err := f.db.CreateConnection(ctx, store.Connection{Uses: &groups.Uses{Requests: true, Refreshes: true}, Kind: "radarr", Name: "Second", URL: "http://second.invalid"}, "fixture")
	require.NoError(t, err)
	f.service.transport = approvalDestinations{"home.invalid": f.arr, "second.invalid": &approvalArr{}}
	_, err = f.service.reviewApproval(ctx, "owner", a.ID, changed.Revision, store.ApprovalEdits{OverrideConnectionID: other.ID})
	require.ErrorIs(t, err, store.ErrApprovalChanged)
	reviewed, err := f.service.reviewApproval(ctx, "owner", a.ID, changed.Revision, a.Edits)
	require.NoError(t, err)
	require.Empty(t, reviewed.Destination.Tags)
	_, err = f.db.DeclineApproval(ctx, "owner", reviewed, "late")
	require.ErrorIs(t, err, store.ErrApprovalChanged)
	_, err = f.service.approve(ctx, "owner", a.ID, changed.Revision, "stale")
	require.ErrorIs(t, err, store.ErrApprovalChanged)
	require.Equal(t, []string{"movie"}, f.arr.writes)
	done, err := f.service.approve(ctx, "owner", a.ID, reviewed.Revision, "confirmed")
	require.NoError(t, err)
	require.Equal(t, "approved", done.State)
	require.Equal(t, []string{"movie"}, f.arr.writes)
}

func TestApprovalOwnerLookup(t *testing.T) {
	f := approvalSetup(t, "movie")
	a := f.ask(t, f.one)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := f.service.reviewApproval(ctx, "owner", a.ID, a.Revision, a.Edits)
	require.ErrorIs(t, err, context.Canceled)
	_, err = f.service.approve(ctx, "owner", a.ID, a.Revision, "")
	require.ErrorIs(t, err, context.Canceled)
	for _, id := range []string{f.one, "nonexistent"} {
		_, err = f.service.approve(t.Context(), id, a.ID, a.Revision, "")
		require.ErrorIs(t, err, store.ErrRequestDenied)
	}
	require.Empty(t, f.arr.writes)
}

func TestApprovalAdditionalEffects(t *testing.T) {
	ctx := t.Context()
	f := approvalSetup(t, "tv")
	f.arr.series = Series{ID: 52, TVDBID: 42, Monitored: true, MonitorNewItems: "all", Type: "standard", Seasons: []Season{{Number: 1}, {Number: 2}, {Number: 3}}}
	f.arr.unmonitored = []int64{101}
	rule := store.RequestRule{Name: "Local", Kind: "tv", ConnectionID: f.connection.ID, Tags: f.arr.tags[:1]}
	require.NoError(t, f.db.SaveRequestRules(ctx, []store.RequestRule{rule}))
	a, err := f.service.propose(ctx, f.one, "tv", 42, store.ApprovalScope{Source: f.connection.ID, AllSeasons: true})
	require.NoError(t, err)
	f.service.transport = beforeApprovalWrite{f.arr, func(r *http.Request) int {
		if r.URL.Path == "/api/v3/command" {
			return 422
		}
		return 0
	}}
	partial, err := f.service.approve(ctx, "owner", a.ID, a.Revision, "ok")
	require.Error(t, err)
	require.Empty(t, f.arr.unmonitored)
	require.Equal(t, []int64{1}, f.arr.series.Tags)
	require.NoError(t, f.db.Close())
	f.open(t)
	f.arr.series.Seasons = append(f.arr.series.Seasons, Season{Number: 4})
	f.arr.unmonitored = []int64{101, 104}
	rule.Tags = f.arr.tags[1:]
	require.NoError(t, f.db.SaveRequestRules(ctx, []store.RequestRule{rule}))
	reviewed, err := f.service.reviewApproval(ctx, "owner", a.ID, partial.Revision, a.Edits)
	require.NoError(t, err)
	for range 2 {
		done, err := f.service.approve(ctx, "owner", a.ID, reviewed.Revision, "ok")
		require.NoError(t, err)
		require.Equal(t, "approved", done.State)
	}
	require.Equal(t, []int64{1, 2}, f.arr.series.Tags)
	require.True(t, f.arr.series.Seasons[3].Monitored)
	require.Equal(t, []int64{101}, f.arr.unmonitored)
	require.Equal(t, [][]int64{{101, 102, 103, 104}}, f.arr.searches)
	require.Equal(t, []string{"series/editor", "seasonpass", "episode/monitor", "series/editor", "seasonpass", "episode/monitor", "command"}, f.arr.writes)
}

func TestApprovalNewEpisodesAfterSearch(t *testing.T) {
	for _, outcome := range []string{"lost", "completed"} {
		t.Run(outcome, func(t *testing.T) {
			ctx := t.Context()
			f := approvalSetup(t, "tv")
			f.arr.series = Series{ID: 52, TVDBID: 42, Monitored: true, MonitorNewItems: "all", Type: "standard",
				Seasons: []Season{{Number: 1, Monitored: true}, {Number: 2, Monitored: true}, {Number: 3, Monitored: true}}}
			a, err := f.service.propose(ctx, f.one, "tv", 42, store.ApprovalScope{Source: f.connection.ID, AllSeasons: true})
			require.NoError(t, err)
			if outcome == "lost" {
				f.arr.lost = "command"
			} else {
				f.service.transport = beforeApprovalWrite{f.arr, func(r *http.Request) int {
					if r.URL.Path == "/api/v3/command" {
						require.NoError(t, f.db.SetRequestPermissions(ctx, f.one, store.RequestPermissions{}))
					}
					return 0
				}}
			}
			_, err = f.service.approve(ctx, "owner", a.ID, a.Revision, "go")
			require.Error(t, err)
			require.Equal(t, [][]int64{{101, 102, 103}}, f.arr.searches)
			require.NoError(t, f.db.Close())
			f.open(t)
			f.arr.series.Seasons = append(f.arr.series.Seasons, Season{Number: 4})
			if outcome == "lost" {
				f.arr.files = []int64{102, 103}
				_, err = f.service.approve(ctx, "owner", a.ID, a.Revision, "go")
				require.EqualError(t, err, store.ErrActionUncertain.Error())
				require.Equal(t, [][]int64{{101, 102, 103}}, f.arr.searches)
				f.arr.queued = true
			} else {
				require.ErrorIs(t, err, store.ErrRequestDenied)
				require.NoError(t, f.db.SetRequestPermissions(ctx, f.one, store.RequestPermissions{Enabled: true, TV: true}))
			}
			for range 2 {
				done, err := f.service.approve(ctx, "owner", a.ID, a.Revision, "go")
				require.NoError(t, err)
				require.Equal(t, "approved", done.State)
			}
			require.Equal(t, [][]int64{{101, 102, 103}, {104}}, f.arr.searches)
		})
	}
}

func TestApprovalUncertainTagBatch(t *testing.T) {
	ctx := t.Context()
	f := approvalSetup(t, "movie")
	f.arr.movie = Movie{ID: 51, TMDBID: 42, HasFile: true}
	rule := store.RequestRule{Name: "Local", Kind: "movie", ConnectionID: f.connection.ID, Tags: f.arr.tags[1:]}
	require.NoError(t, f.db.SaveRequestRules(ctx, []store.RequestRule{rule}))
	a := f.ask(t, f.one)
	f.arr.lost = "movie/editor"
	partial, err := f.service.approve(ctx, "owner", a.ID, a.Revision, "ok")
	require.Error(t, err)
	require.Equal(t, []int64{2}, f.arr.movie.Tags)
	require.NoError(t, f.db.Close())
	f.open(t)
	f.arr.movie.Tags = nil
	rule.Tags = f.arr.tags
	require.NoError(t, f.db.SaveRequestRules(ctx, []store.RequestRule{rule}))
	reviewed, err := f.service.reviewApproval(ctx, "owner", a.ID, partial.Revision, a.Edits)
	require.NoError(t, err)
	_, err = f.service.approve(ctx, "owner", a.ID, reviewed.Revision, "retry")
	require.Error(t, err)
	require.Len(t, f.arr.writes, 1)
	f.arr.movie.Tags = []int64{2}
	_, err = f.service.approve(ctx, "owner", a.ID, reviewed.Revision, "retry")
	require.NoError(t, err)
	require.Equal(t, []int64{2, 1}, f.arr.movie.Tags)
	require.Len(t, f.arr.writes, 2)
}

func TestApprovalSeriesPollingRequiresCommit(t *testing.T) {
	ctx := t.Context()
	f := approvalSetup(t, "tv")
	a, err := f.service.propose(ctx, f.one, "tv", 42, store.ApprovalScope{Source: f.connection.ID, AllSeasons: true})
	require.NoError(t, err)
	f.service.transport = beforeApprovalWrite{f.arr, func(r *http.Request) int {
		if r.URL.Path == "/api/v3/series" && r.Method == "POST" {
			require.NoError(t, f.db.SetRequestPermissions(ctx, f.one, store.RequestPermissions{}))
		}
		return 0
	}}
	_, err = f.service.approve(ctx, "owner", a.ID, a.Revision, "go")
	require.ErrorIs(t, err, store.ErrRequestDenied)
	require.NoError(t, f.db.Close())
	f.open(t)
	f.arr.series.Seasons = append(f.arr.series.Seasons, Season{Number: 4})
	require.NoError(t, f.service.Reconcile(ctx, f.connection.ID))
	require.Equal(t, []string{"series"}, f.arr.writes)
	saved, err := f.db.Approval(ctx, a.ID)
	require.NoError(t, err)
	require.Equal(t, "approving", saved.State)
	require.NoError(t, f.db.SetRequestPermissions(ctx, f.one, store.RequestPermissions{Enabled: true, TV: true}))
	done, err := f.service.approve(ctx, "owner", a.ID, a.Revision, "go")
	require.NoError(t, err)
	require.Equal(t, "approved", done.State)
	require.Equal(t, []string{"series", "seasonpass", "command"}, f.arr.writes)
	require.Equal(t, [][]int64{{104}}, f.arr.searches)
	rows, err := f.db.AcceptedSeriesRequests(ctx, f.connection)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.Equal(t, done.RequestID, rows[0].ID)
}

func TestApprovalReplacedAfterDispatch(t *testing.T) {
	for _, change := range []string{"replace", "remove"} {
		t.Run(change, func(t *testing.T) {
			ctx := t.Context()
			f := approvalSetup(t, "movie")
			a, b := f.ask(t, f.one), f.ask(t, f.two)
			f.arr.lost = "movie"
			_, err := f.service.approve(ctx, "owner", a.ID, a.Revision, "ok")
			require.Error(t, err)
			c := f.connection
			if change == "replace" {
				c.URL = "http://replacement.invalid"
				c, err = f.db.UpdateConnection(ctx, c, nil)
			} else {
				err = f.db.DeleteConnection(ctx, c.ID)
			}
			require.NoError(t, err)
			require.NoError(t, f.db.Close())
			f.open(t)
			saved, err := f.db.Approval(ctx, a.ID)
			require.NoError(t, err)
			require.Equal(t, "superseded", saved.State)
			require.Equal(t, a.Destination, saved.Destination)
			require.Equal(t, "ok", saved.Reason)
			reserved, err := f.db.ApprovalAdd(ctx, saved)
			require.NoError(t, err)
			require.NotNil(t, reserved)
			queue, err := f.db.Approvals(ctx, "")
			require.NoError(t, err)
			require.Equal(t, []store.Approval{b}, queue)
			_, err = f.service.approve(ctx, "owner", saved.ID, saved.Revision, "retry")
			if change == "remove" {
				require.ErrorIs(t, err, store.ErrPaused)
			} else {
				require.ErrorIs(t, err, store.ErrApprovalChanged)
			}
			require.Equal(t, []string{"movie"}, f.arr.writes)
			if change == "replace" {
				f.arr.movie = Movie{}
				fresh := f.ask(t, f.one)
				require.Equal(t, c.ArrGeneration, fresh.Destination.Generation)
				_, err = f.service.approve(ctx, "owner", fresh.ID, fresh.Revision, "fresh")
				require.NoError(t, err)
				require.Equal(t, []string{"movie", "movie"}, f.arr.writes)
			}
		})
	}
}

func TestApprovalMovieReceiptRequiresCommit(t *testing.T) {
	ctx := t.Context()
	f := approvalSetup(t, "movie")
	a := f.ask(t, f.one)
	f.service.transport = beforeApprovalWrite{f.arr, func(r *http.Request) int {
		if r.URL.Path == "/api/v3/movie" && r.Method == "POST" {
			require.NoError(t, f.db.SetRequestPermissions(ctx, f.one, store.RequestPermissions{}))
		}
		return 0
	}}
	_, err := f.service.approve(ctx, "owner", a.ID, a.Revision, "go")
	require.ErrorIs(t, err, store.ErrRequestDenied)
	require.NoError(t, f.db.Close())
	f.open(t)
	stored, err := f.db.MovieRequestForTitle(ctx, f.one, f.connection.ID, f.connection.ArrGeneration, 42)
	require.NoError(t, err)
	require.NotEqual(t, "accepted", stored.State)
	require.NoError(t, f.db.SetRequestPermissions(ctx, f.one, store.RequestPermissions{Enabled: true, Movies: true}))
	done, err := f.service.approve(ctx, "owner", a.ID, a.Revision, "go")
	require.NoError(t, err)
	require.Equal(t, "approved", done.State)
	require.Equal(t, stored.ID, done.RequestID)
	require.Equal(t, []string{"movie"}, f.arr.writes)
}

func TestApprovalFreshAttachAfterRemoval(t *testing.T) {
	for _, kind := range []string{"movie", "tv"} {
		t.Run(kind, func(t *testing.T) {
			f := approvalSetup(t, kind)
			ctx := t.Context()
			var seasons []int
			if kind == "tv" {
				seasons = []int{1}
			}
			a := f.ask(t, f.one, seasons...)
			_, err := f.service.approve(ctx, "owner", a.ID, a.Revision, "first")
			require.NoError(t, err)
			movie, series := f.arr.movie, f.arr.series
			f.arr.movie, f.arr.series = Movie{}, Series{}
			b := f.ask(t, f.two, seasons...)
			f.arr.movie, f.arr.series = movie, series
			fresh, err := f.service.approve(ctx, "owner", b.ID, b.Revision, "again")
			require.ErrorIs(t, err, store.ErrApprovalChanged)
			require.True(t, fresh.Destination.Managed)
			require.Len(t, f.arr.writes, 1)
			for range 2 {
				_, err = f.service.approve(ctx, "owner", b.ID, fresh.Revision, "confirmed")
				require.NoError(t, err)
			}
			require.Len(t, f.arr.searches, 1)
			require.Len(t, f.arr.writes, 2)
		})
	}
}

func TestApprovalKeepsSentAddTarget(t *testing.T) {
	for _, kind := range []string{"movie", "tv"} {
		t.Run(kind, func(t *testing.T) {
			f := approvalSetup(t, kind)
			ctx := t.Context()
			var seasons []int
			f.arr.lost = "movie"
			if kind == "tv" {
				seasons = []int{1}
				f.arr.lost = "series"
			}
			f.arr.alternatives = true
			rule := store.RequestRule{Name: "Home", Kind: kind, ConnectionID: f.connection.ID, RequestTarget: store.RequestTarget{QualityProfileID: 4, RootFolderPath: "/media"}}
			require.NoError(t, f.db.SaveRequestRules(ctx, []store.RequestRule{rule}))
			a := f.ask(t, f.one, seasons...)
			partial, err := f.service.approve(ctx, "owner", a.ID, a.Revision, "first")
			require.Error(t, err)
			require.NoError(t, f.db.Close())
			f.open(t)
			for _, edit := range []store.RequestTarget{{QualityProfileID: 5}, {RootFolderPath: "/other"}} {
				_, err = f.service.reviewApproval(ctx, "owner", a.ID, partial.Revision, store.ApprovalEdits{RequestTarget: edit})
				require.ErrorIs(t, err, store.ErrApprovalChanged)
			}
			done, err := f.service.approve(ctx, "owner", a.ID, partial.Revision, "resume")
			require.NoError(t, err)
			require.Equal(t, a.Destination, done.Destination)
			require.Len(t, f.arr.writes, 1)
		})
	}
}

func TestApprovalRemovedAfterTagEdit(t *testing.T) {
	for _, kind := range []string{"movie", "tv"} {
		t.Run(kind, func(t *testing.T) {
			ctx := t.Context()
			f := approvalSetup(t, kind)
			var seasons []int
			endpoint := "movie"
			if kind == "movie" {
				f.arr.movie = Movie{ID: 51, TMDBID: 42, Monitored: true}
			} else {
				endpoint = "series"
				seasons = []int{1}
				f.arr.series = Series{ID: 52, TVDBID: 42, Monitored: true, Type: "standard", Seasons: []Season{{Number: 1, Monitored: true}}}
			}
			a := f.ask(t, f.one, seasons...)
			a, err := f.service.reviewApproval(ctx, "owner", a.ID, a.Revision, store.ApprovalEdits{
				TagConnectionID: f.connection.ID, TagGeneration: new(int64), Tags: f.arr.tags[1:],
			})
			require.NoError(t, err)
			require.True(t, a.Destination.Managed)
			f.service.transport = beforeApprovalWrite{f.arr, func(r *http.Request) int {
				if r.URL.Path == "/api/v3/queue/details" {
					return 503
				}
				return 0
			}}
			partial, err := f.service.approve(ctx, "owner", a.ID, a.Revision, "ok")
			require.Error(t, err)
			require.NoError(t, f.db.Close())
			f.open(t)
			f.arr.movie, f.arr.series = Movie{}, Series{}
			_, err = f.service.approve(ctx, "owner", a.ID, partial.Revision, "retry")
			require.ErrorIs(t, err, store.ErrApprovalChanged)
			reviewed, err := f.service.reviewApproval(ctx, "owner", a.ID, partial.Revision, a.Edits)
			require.NoError(t, err)
			require.Equal(t, "reconfirm", reviewed.State)
			require.False(t, reviewed.Destination.Managed)
			require.Equal(t, []string{endpoint + "/editor"}, f.arr.writes)
			for range 2 {
				done, err := f.service.approve(ctx, "owner", a.ID, reviewed.Revision, "replace")
				require.NoError(t, err)
				require.Equal(t, "approved", done.State)
			}
			require.Equal(t, []string{endpoint + "/editor", endpoint}, f.arr.writes)
			require.Equal(t, []int64{2}, append(f.arr.movie.Tags, f.arr.series.Tags...))
		})
	}
}
