// SPDX-License-Identifier: GPL-2.0-or-later

package requests

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
)

func householdAsk(kind, key string) householdInput {
	return householdInput{Kind: kind, TitleID: 42, AllSeasons: kind == "tv", SubmissionID: key}
}

func TestHouseholdAutomaticPolicy(t *testing.T) {
	for _, kind := range []string{"movie", "tv"} {
		t.Run(kind, func(t *testing.T) {
			f := approvalSetup(t, kind)
			ctx := t.Context()
			p := store.RequestPermissions{Enabled: true, Movies: kind == "movie", TV: kind == "tv", AutoMovies: kind == "tv", AutoTV: kind == "movie"}
			require.NoError(t, f.db.SetRequestPermissions(ctx, f.one, p))
			other := "movie"
			if kind == "movie" {
				other = "tv"
			}
			_, err := f.service.requestHousehold(ctx, f.one, householdAsk(other, "forged"))
			require.ErrorIs(t, err, store.ErrRequestDenied)
			pending, err := f.service.requestHousehold(ctx, f.one, householdAsk(kind, "existing"))
			require.NoError(t, err)
			require.Equal(t, "pending", pending.State)
			require.False(t, pending.Automatic)
			p.AutoMovies, p.AutoTV = true, true
			require.NoError(t, f.db.SetRequestPermissions(ctx, f.one, p))
			for _, id := range []string{"existing", "fresh"} {
				replay, err := f.service.requestHousehold(ctx, f.one, householdAsk(kind, id))
				require.NoError(t, err)
				require.Equal(t, pending, replay)
			}
			declined, err := f.db.DeclineApproval(ctx, "owner", pending, "private")
			require.NoError(t, err)
			for _, id := range []string{"existing", "fresh", "another"} {
				replay, err := f.service.requestHousehold(ctx, f.one, householdAsk(kind, id))
				require.NoError(t, err)
				require.Equal(t, declined, replay)
			}
			require.Empty(t, f.arr.writes)
		})
	}
}

func TestHouseholdConcurrentDelivery(t *testing.T) {
	for _, kind := range []string{"movie", "tv"} {
		t.Run(kind, func(t *testing.T) {
			f := approvalSetup(t, kind)
			ctx := t.Context()
			endpoint := "series"
			if kind == "movie" {
				endpoint = "movie"
			}
			p := store.RequestPermissions{Enabled: true, Movies: true, TV: true, AutoMovies: true, AutoTV: true}
			require.NoError(t, f.db.SetRequestPermissions(ctx, f.one, p))
			entered, resume := make(chan struct{}), make(chan struct{})
			slow := New(f.db, f.service.log, beforeApprovalWrite{f.arr, func(*http.Request) int {
				select {
				case <-entered:
				default:
					close(entered)
					<-resume
				}
				return 0
			}})
			var wg sync.WaitGroup
			var delayed store.Approval
			var delayedErr error
			slowDone := make(chan struct{})
			go func() {
				defer close(slowDone)
				delayed, delayedErr = slow.requestHousehold(ctx, f.one, householdAsk(kind, "delayed"))
			}()
			<-entered
			results := make([]store.Approval, 4)
			errs := make([]error, len(results))
			for i := range results {
				wg.Go(func() { results[i], errs[i] = f.service.requestHousehold(ctx, f.one, householdAsk(kind, "new")) })
			}
			wg.Wait()
			close(resume)
			<-slowDone
			require.NoError(t, delayedErr)
			require.Equal(t, results[0].ID, delayed.ID)
			for i, result := range results {
				require.NoError(t, errs[i])
				require.Equal(t, results[0].ID, result.ID)
			}
			require.NoError(t, f.db.Close())
			f.open(t)
			approved, err := f.service.requestHousehold(ctx, f.one, householdAsk(kind, "new"))
			require.NoError(t, err)
			require.Equal(t, "approved", approved.State)
			require.True(t, approved.Automatic)
			redelivered, err := f.service.requestHousehold(ctx, f.one, householdAsk(kind, "delayed"))
			require.NoError(t, err)
			require.Equal(t, approved, redelivered)
			require.Equal(t, "owner", approved.DecidedBy)
			require.Equal(t, []string{endpoint}, f.arr.writes)
			history, err := f.db.Approvals(ctx, f.one)
			require.NoError(t, err)
			require.Len(t, history, 1)
			second, err := f.service.requestHousehold(ctx, f.two, householdAsk(kind, "new"))
			require.NoError(t, err)
			require.NotEqual(t, approved.ID, second.ID)
			require.Equal(t, "pending", second.State)
			p.AutoMovies, p.AutoTV = false, false
			require.NoError(t, f.db.SetRequestPermissions(ctx, f.one, p))
			stillManaged, err := f.service.requestHousehold(ctx, f.one, householdAsk(kind, "still-managed"))
			require.NoError(t, err)
			require.Equal(t, approved, stillManaged)
			f.arr.movie, f.arr.series = Movie{}, Series{}
			next, err := f.service.requestHousehold(ctx, f.one, householdAsk(kind, "after"))
			require.NoError(t, err)
			require.Equal(t, "pending", next.State)
			require.Equal(t, []string{endpoint}, f.arr.writes)
		})
	}
}

func TestHouseholdAutoRecheck(t *testing.T) {
	for _, change := range []string{"permission", "opt out", "rule", "invalid tag", "language unknown", "lookup"} {
		t.Run(change, func(t *testing.T) {
			f := approvalSetup(t, "movie")
			ctx := t.Context()
			p := store.RequestPermissions{Enabled: true, Movies: true, AutoMovies: true}
			require.NoError(t, f.db.SetRequestPermissions(ctx, f.one, p))
			rule := store.RequestRule{Name: "House", Kind: "movie", ConnectionID: f.connection.ID, Tags: f.arr.tags[:1]}
			switch change {
			case "invalid tag":
				rule.Tags = []store.RequestTag{{ID: 1, Label: "old"}}
			case "language unknown":
				rule.OriginalLanguage = "de"
			}
			require.NoError(t, f.db.SaveRequestRules(ctx, []store.RequestRule{rule}))
			injected := false
			f.service.transport = beforeApprovalWrite{f.arr, func(r *http.Request) int {
				if injected || r.Method != "GET" || !strings.HasSuffix(r.URL.Path, "/lookup") {
					return 0
				}
				if change == "lookup" {
					injected = true
					rule.Tags = nil
					require.NoError(t, f.db.SaveRequestRules(ctx, []store.RequestRule{rule}))
					return 0
				}
				a, err := f.db.Submission(ctx, f.one, "new")
				require.NoError(t, err)
				if a.State != "approving" {
					return 0
				}
				injected = true
				switch change {
				case "permission", "opt out":
					if change == "permission" {
						p.Movies = false
					} else {
						p.AutoMovies = false
					}
					require.NoError(t, f.db.SetRequestPermissions(ctx, f.one, p))
				case "rule":
					rule.Tags = nil
					require.NoError(t, f.db.SaveRequestRules(ctx, []store.RequestRule{rule}))
				}
				return 0
			}}
			a, err := f.service.requestHousehold(ctx, f.one, householdAsk("movie", "new"))
			require.NoError(t, err)
			require.Equal(t, "pending", a.State)
			require.False(t, a.Automatic)
			require.Empty(t, f.arr.writes)
			if change != "invalid tag" && change != "language unknown" {
				require.True(t, injected)
			}
		})
	}
}

func TestHouseholdSourceAndDestination(t *testing.T) {
	for _, kind := range []string{"movie", "tv"} {
		t.Run(kind, func(t *testing.T) {
			f := approvalSetup(t, kind)
			ctx := t.Context()
			source, err := f.db.HouseholdSource(ctx, kind)
			require.NoError(t, err)
			require.Equal(t, f.connection.ID, source.ConnectionID)
			c, err := f.db.CreateConnection(ctx, store.Connection{Uses: &groups.Uses{Requests: true}, Kind: arrKind(kind), Name: "Other", URL: "http://second.invalid"}, "fixture")
			require.NoError(t, err)
			other := &approvalArr{tags: []store.RequestTag{{ID: 1, Label: "different"}}}
			f.service.transport = approvalDestinations{"home.invalid": f.arr, "second.invalid": other}
			_, err = f.db.HouseholdSource(ctx, kind)
			require.ErrorIs(t, err, store.ErrRuleDestinationChanged)
			require.NoError(t, f.db.SaveHouseholdSource(ctx, kind, source))
			rule := store.RequestRule{Name: "Home", Kind: kind, ConnectionID: c.ID, Tags: other.tags}
			if kind == "tv" {
				rule.Anime = new(bool)
			}
			require.NoError(t, f.db.SaveRequestRules(ctx, []store.RequestRule{rule}))
			a, err := f.service.requestHousehold(ctx, f.one, householdAsk(kind, "a"))
			require.NoError(t, err)
			require.Equal(t, c.ID, a.Destination.ConnectionID)
			require.Equal(t, f.connection.ID, a.Scope.Source)
			require.NoError(t, f.db.SaveRequestRules(ctx, nil))
			distinct, err := f.service.requestHousehold(ctx, f.one, householdAsk(kind, "home"))
			require.NoError(t, err)
			require.NotEqual(t, a.ID, distinct.ID)
			require.Equal(t, f.connection.ID, distinct.Destination.ConnectionID)
			require.NoError(t, f.db.SaveRequestRules(ctx, []store.RequestRule{rule}))
			require.NoError(t, f.db.SaveHouseholdSource(ctx, kind, store.HouseholdSource{ConnectionID: c.ID, Generation: c.ArrGeneration}))
			a, err = f.service.approve(ctx, "owner", a.ID, a.Revision, "go")
			require.ErrorIs(t, err, store.ErrApprovalChanged)
			require.Empty(t, other.writes)
			_, err = f.service.approve(ctx, "owner", a.ID, a.Revision, "go")
			require.NoError(t, err)
			require.Len(t, other.writes, 1)
			require.Empty(t, f.arr.writes)
			c.URL = "http://replacement.invalid"
			_, err = f.db.UpdateConnection(ctx, c, nil)
			require.NoError(t, err)
			_, err = f.db.HouseholdSource(ctx, kind)
			require.ErrorIs(t, err, store.ErrRuleDestinationChanged)
			require.NoError(t, f.db.DeleteConnection(ctx, c.ID))
			_, err = f.db.HouseholdSource(ctx, kind)
			require.ErrorIs(t, err, store.ErrRuleDestinationChanged)
			require.NoError(t, f.db.SaveHouseholdSource(ctx, kind, store.HouseholdSource{}))
			live, err := f.db.HouseholdSource(ctx, kind)
			require.NoError(t, err)
			require.Equal(t, source, live)
		})
	}
}

type householdSeriesLookup struct {
	approvalDestinations
	seriesType string
}

func (l householdSeriesLookup) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Method == "GET" && r.URL.Path == "/api/v3/series/lookup" {
		w := httptest.NewRecorder()
		err := json.NewEncoder(w).Encode([]Series{{TVDBID: 42, Title: "Winter", Type: l.seriesType, Seasons: []Season{{Number: 1}}}})
		return w.Result(), err
	}
	return l.approvalDestinations.RoundTrip(r)
}

func TestHouseholdAutomaticSeriesRouting(t *testing.T) {
	for _, kind := range []string{"standard", "anime", "unknown"} {
		t.Run(kind, func(t *testing.T) {
			f := approvalSetup(t, "tv")
			ctx := t.Context()
			require.NoError(t, f.db.SetRequestPermissions(ctx, f.one, store.RequestPermissions{Enabled: true, TV: true, AutoTV: true}))
			c, err := f.db.CreateConnection(ctx, store.Connection{Uses: &groups.Uses{Requests: true}, Kind: "sonarr", Name: "Alternate", URL: "http://second.invalid"}, "fixture")
			require.NoError(t, err)
			other := &approvalArr{alternatives: true, tags: []store.RequestTag{{ID: 1, Label: "animation"}}}
			f.service.transport = householdSeriesLookup{approvalDestinations{"home.invalid": f.arr, "second.invalid": other}, kind}
			require.NoError(t, f.db.SaveHouseholdSource(ctx, "tv", store.HouseholdSource{ConnectionID: f.connection.ID, Generation: f.connection.ArrGeneration}))
			require.NoError(t, f.db.SaveRequestRules(ctx, []store.RequestRule{
				{Name: "Owner choice", Kind: "tv", Choice: "Favorite", ConnectionID: c.ID},
				{Name: "Animated series", Kind: "tv", Anime: new(true), ConnectionID: c.ID, RequestTarget: store.RequestTarget{QualityProfileID: 5, RootFolderPath: "/other"}, Tags: other.tags},
				{Name: "Standard series", Kind: "tv", ConnectionID: f.connection.ID, Tags: f.arr.tags[:1]},
			}))
			a, err := f.service.requestHousehold(ctx, f.one, householdAsk("tv", "once"))
			require.NoError(t, err)
			if kind == "unknown" {
				require.Equal(t, "pending", a.State)
				require.True(t, a.Destination.NeedsReview)
				require.Empty(t, other.writes)
				require.Empty(t, f.arr.writes)
				return
			}
			require.Equal(t, "approved", a.State)
			require.True(t, a.Automatic)
			require.Equal(t, f.connection.ID, a.Scope.Source)
			if kind == "anime" {
				require.Equal(t, c.ID, a.Destination.ConnectionID)
				require.Empty(t, f.arr.writes)
				require.Equal(t, []string{"series"}, other.writes)
				require.Equal(t, other.tags, a.Destination.Tags)
				require.Equal(t, []int64{1}, other.series.Tags)
				require.Equal(t, 5, other.series.QualityProfileID)
				require.Equal(t, "/other", other.series.RootFolderPath)
			} else {
				require.Equal(t, f.connection.ID, a.Destination.ConnectionID)
				require.Empty(t, other.writes)
				require.Equal(t, []string{"series"}, f.arr.writes)
				require.Equal(t, f.arr.tags[:1], a.Destination.Tags)
				require.Equal(t, 4, f.arr.series.QualityProfileID)
			}
		})
	}
}

func TestHouseholdOwnerRecovery(t *testing.T) {
	for _, kind := range []string{"movie", "tv"} {
		for _, failure := range []string{"rejected", "lost add", "lost search"} {
			t.Run(kind+"/"+failure, func(t *testing.T) {
				f := approvalSetup(t, kind)
				ctx := t.Context()
				p := store.RequestPermissions{Enabled: true, Movies: true, TV: true, AutoMovies: true, AutoTV: true}
				for _, user := range []string{f.one, f.two} {
					require.NoError(t, f.db.SetRequestPermissions(ctx, user, p))
				}
				endpoint := "movie"
				if kind == "tv" {
					endpoint = "series"
				}
				attempts := 0
				switch failure {
				case "rejected":
					f.service.transport = beforeApprovalWrite{f.arr, func(r *http.Request) int {
						if r.Method == "POST" {
							attempts++
							return 422
						}
						return 0
					}}
				case "lost add":
					f.arr.lost = endpoint
				case "lost search":
					f.arr.movie = Movie{ID: 51, TMDBID: 42, Monitored: true}
					f.arr.series = Series{ID: 52, TVDBID: 42, Monitored: true, MonitorNewItems: "all", Type: "standard",
						Seasons: []Season{{Number: 1, Monitored: true}, {Number: 2, Monitored: true}, {Number: 3, Monitored: true}}}
					endpoint = "command"
					f.arr.lost = endpoint
				}
				original, err := f.service.requestHousehold(ctx, f.one, householdAsk(kind, "original"))
				require.NoError(t, err)
				if failure == "rejected" {
					require.Equal(t, "pending", original.State)
					require.Equal(t, 1, attempts)
				} else {
					require.Equal(t, "approving", original.State)
					require.Equal(t, []string{endpoint}, f.arr.writes)
				}
				require.NoError(t, f.db.Close())
				f.open(t)
				for _, id := range []string{"original", "alias"} {
					replay, err := f.service.requestHousehold(ctx, f.one, householdAsk(kind, id))
					require.NoError(t, err)
					require.Equal(t, original, replay)
				}
				require.NoError(t, f.db.SetRequestPermissions(ctx, f.one, store.RequestPermissions{Enabled: true}))
				for _, id := range []string{"alias", "new"} {
					_, err := f.service.requestHousehold(ctx, f.one, householdAsk(kind, id))
					require.ErrorIs(t, err, store.ErrRequestDenied)
				}
				require.NoError(t, f.db.SetRequestPermissions(ctx, f.one, p))
				if failure != "rejected" {
					original, err = f.service.reviewApproval(ctx, "owner", original.ID, original.Revision, store.ApprovalEdits{})
					require.NoError(t, err)
					require.Equal(t, "reconfirm", original.State)
					replay, err := f.service.requestHousehold(ctx, f.one, householdAsk(kind, "again"))
					require.NoError(t, err)
					require.Equal(t, original, replay)
					other, err := f.service.requestHousehold(ctx, f.two, householdAsk(kind, "alias"))
					require.NoError(t, err)
					require.Equal(t, f.two, other.RequesterID)
					require.NotEqual(t, original.ID, other.ID)
					require.Equal(t, "pending", other.State)
					require.Equal(t, []string{endpoint}, f.arr.writes)
					if failure == "lost search" {
						_, err = f.service.approve(ctx, "owner", other.ID, other.Revision, "reviewed")
						require.Error(t, err)
						require.Equal(t, []string{endpoint}, f.arr.writes)
						f.arr.queued = true
						f.arr.files = []int64{102, 103}
					}
				} else {
					require.Empty(t, f.arr.writes)
				}
				done, err := f.service.approve(ctx, "owner", original.ID, original.Revision, "checked")
				require.NoError(t, err)
				require.Equal(t, "approved", done.State)
				require.False(t, done.Automatic)
				require.NoError(t, f.db.Close())
				f.open(t)
				replay, err := f.service.requestHousehold(ctx, f.one, householdAsk(kind, "alias"))
				require.NoError(t, err)
				require.Equal(t, done, replay)
				require.Equal(t, []string{endpoint}, f.arr.writes)
				history, err := f.db.Approvals(ctx, f.one)
				require.NoError(t, err)
				require.Equal(t, []store.Approval{done}, history)
			})
		}
	}
}

func TestHouseholdSeasonOverlap(t *testing.T) {
	f := approvalSetup(t, "tv")
	ctx := t.Context()
	ask := func(id string, seasons ...int) store.Approval {
		t.Helper()
		got, err := f.service.requestHousehold(ctx, f.one, householdInput{SubmissionID: id, Kind: "tv", TitleID: 42, Seasons: seasons, AllSeasons: len(seasons) == 0})
		require.NoError(t, err)
		return got
	}
	first := ask("first", 1)
	require.NoError(t, f.db.SetRequestPermissions(ctx, f.one, store.RequestPermissions{Enabled: true, TV: true, AutoTV: true}))
	expanded := ask("expanded", 2, 1, 2)
	require.NotEqual(t, first.ID, expanded.ID)
	require.Equal(t, "pending", expanded.State)
	require.Equal(t, expanded, ask("subset", 2))
	require.Equal(t, first, ask("same", 1))
	_, err := f.service.requestHousehold(ctx, f.one, householdInput{SubmissionID: "subset", Kind: "tv", TitleID: 42, Seasons: []int{1, 2}})
	require.ErrorIs(t, err, errHouseholdInput)
	require.Empty(t, f.arr.writes)
	disjoint := ask("disjoint", 3)
	require.Equal(t, "approved", disjoint.State)
	require.True(t, disjoint.Automatic)
	require.Equal(t, []string{"series"}, f.arr.writes)
	all := ask("all")
	require.Equal(t, "pending", all.State)
	require.Equal(t, disjoint, ask("covered", 3))
	require.Equal(t, all, ask("subset-of-all", 2, 3))
	require.Equal(t, first, ask("first-again", 1))
	require.Equal(t, []string{"series"}, f.arr.writes)
}

func TestHouseholdManagedRequests(t *testing.T) {
	for _, kind := range []string{"movie", "tv"} {
		t.Run(kind, func(t *testing.T) {
			f := approvalSetup(t, kind)
			ctx := t.Context()
			require.NoError(t, f.db.SetRequestPermissions(ctx, f.one, store.RequestPermissions{Enabled: true, Movies: true, TV: true, AutoMovies: true, AutoTV: true}))
			f.arr.movie = Movie{ID: 51, TMDBID: 42, Monitored: true}
			f.arr.series = Series{ID: 52, TVDBID: 42, Monitored: true, MonitorNewItems: "all", Type: "standard",
				Seasons: []Season{{Number: 1, Monitored: true}, {Number: 2, Monitored: true}, {Number: 3, Monitored: true}}}
			input := householdAsk(kind, "original")
			if kind == "tv" {
				input.AllSeasons, input.Seasons = false, []int{1, 2}
			}
			first, err := f.service.requestHousehold(ctx, f.one, input)
			require.NoError(t, err)
			require.Equal(t, "approved", first.State)
			require.NoError(t, f.db.Close())
			f.open(t)
			input.SubmissionID = "again"
			again, err := f.service.requestHousehold(ctx, f.one, input)
			require.NoError(t, err)
			require.Equal(t, first, again)
			require.Equal(t, []string{"command"}, f.arr.writes)
			if kind == "tv" {
				input.SubmissionID, input.Seasons = "more", []int{2, 3}
				more, err := f.service.requestHousehold(ctx, f.one, input)
				require.NoError(t, err)
				require.Equal(t, "approved", more.State)
				require.Equal(t, [][]int64{{101, 102}, {103}}, f.arr.searches)
			}
			f.arr.movie, f.arr.series = Movie{}, Series{}
			input.SubmissionID = "removed"
			replaced, err := f.service.requestHousehold(ctx, f.one, input)
			require.NoError(t, err)
			require.Equal(t, "approved", replaced.State)
			require.NotEqual(t, first.ID, replaced.ID)
			require.Contains(t, []string{"movie", "series"}, f.arr.writes[len(f.arr.writes)-1])
		})
	}
}

func TestHouseholdReplacedDestination(t *testing.T) {
	for _, kind := range []string{"movie", "tv"} {
		t.Run(kind, func(t *testing.T) {
			ctx := t.Context()
			f := approvalSetup(t, kind)
			require.NoError(t, f.db.SetRequestPermissions(ctx, f.one, store.RequestPermissions{Enabled: true, Movies: true, TV: true, AutoMovies: true, AutoTV: true}))
			rule := store.RequestRule{Name: "Home", Kind: kind, ConnectionID: f.connection.ID, Tags: f.arr.tags[:1]}
			require.NoError(t, f.db.SaveRequestRules(ctx, []store.RequestRule{rule}))
			ask := func(id string) store.Approval {
				t.Helper()
				a, err := f.service.requestHousehold(ctx, f.one, householdAsk(kind, id))
				require.NoError(t, err)
				return a
			}
			original := ask("first")
			require.Equal(t, "approved", original.State)
			f.arr.tags[0].Label = "renamed"
			require.Equal(t, original, ask("unresolved"))
			require.Len(t, f.arr.writes, 1)
			f.connection.URL = "http://replacement.invalid"
			replaced, err := f.db.UpdateConnection(ctx, f.connection, nil)
			require.NoError(t, err)
			require.NoError(t, f.db.Close())
			f.arr = &approvalArr{tags: []store.RequestTag{{ID: 1, Label: "different"}}}
			f.open(t)
			require.Equal(t, original, ask("first"))
			require.Equal(t, original, ask("unresolved"))
			pending := ask("new")
			require.NotEqual(t, original.ID, pending.ID)
			require.Equal(t, "pending", pending.State)
			require.True(t, pending.Destination.NeedsReview)
			require.Equal(t, pending, ask("duplicate"))
			require.Empty(t, f.arr.writes)
			rule.ArrGeneration, rule.Tags = replaced.ArrGeneration, f.arr.tags
			require.NoError(t, f.db.SaveRequestRules(ctx, []store.RequestRule{rule}))
			require.Equal(t, pending, ask("corrected"))
			review, err := f.service.approve(ctx, "owner", pending.ID, pending.Revision, "")
			require.ErrorIs(t, err, store.ErrApprovalChanged)
			require.Empty(t, f.arr.writes)
			require.Equal(t, f.arr.tags, review.Destination.Tags)
			done, err := f.service.approve(ctx, "owner", review.ID, review.Revision, "")
			require.NoError(t, err)
			require.Equal(t, "approved", done.State)
			require.Equal(t, replaced.ArrGeneration, done.Destination.Generation)
			require.Equal(t, original, ask("first"))
			require.Equal(t, done, ask("duplicate"))
			require.Len(t, f.arr.writes, 1)
		})
	}
}

func TestHouseholdRerouteRequiresReview(t *testing.T) {
	for _, kind := range []string{"movie", "tv"} {
		for _, state := range []string{"pending", "declined", "approving"} {
			t.Run(kind+"/"+state, func(t *testing.T) {
				ctx := t.Context()
				f := approvalSetup(t, kind)
				require.NoError(t, f.db.SaveHouseholdSource(ctx, kind, store.HouseholdSource{ConnectionID: f.connection.ID, Generation: f.connection.ArrGeneration}))
				c, err := f.db.CreateConnection(ctx, store.Connection{Uses: &groups.Uses{Requests: true}, Kind: arrKind(kind), Name: "Other", URL: "http://second.invalid"}, "fixture")
				require.NoError(t, err)
				other := &approvalArr{}
				f.service.transport = approvalDestinations{"home.invalid": f.arr, "second.invalid": other}
				auto := store.RequestPermissions{Enabled: true, Movies: true, TV: true, AutoMovies: true, AutoTV: true}
				if state == "approving" {
					require.NoError(t, f.db.SetRequestPermissions(ctx, f.one, auto))
					f.arr.lost = map[string]string{"movie": "movie", "tv": "series"}[kind]
				}
				first := householdAsk(kind, "original")
				if kind == "tv" && state == "pending" {
					first.AllSeasons, first.Seasons = false, []int{1}
				}
				original, err := f.service.requestHousehold(ctx, f.one, first)
				require.NoError(t, err)
				if state == "declined" {
					original, err = f.db.DeclineApproval(ctx, "owner", original, "private")
					require.NoError(t, err)
				}
				require.Equal(t, state, original.State)
				require.NoError(t, f.db.SetRequestPermissions(ctx, f.one, auto))
				require.NoError(t, f.db.SaveRequestRules(ctx, []store.RequestRule{{Kind: kind, Name: "New route", ConnectionID: c.ID}}))
				next := householdAsk(kind, "fresh")
				if kind == "tv" {
					next.AllSeasons, next.Seasons = false, []int{1, 2}
				}
				fresh, err := f.service.requestHousehold(ctx, f.one, next)
				require.NoError(t, err)
				require.NotEqual(t, original.ID, fresh.ID)
				require.Equal(t, c.ID, fresh.Destination.ConnectionID)
				require.Equal(t, "pending", fresh.State)
				require.Empty(t, other.writes)
				replay, err := f.service.requestHousehold(ctx, f.one, first)
				require.NoError(t, err)
				require.Equal(t, original, replay)
				approved, err := f.service.approve(ctx, "owner", fresh.ID, fresh.Revision, "reviewed")
				require.NoError(t, err)
				require.Equal(t, "approved", approved.State)
				require.False(t, approved.Automatic)
				require.Len(t, other.writes, 1)
				if state == "approving" {
					require.Len(t, f.arr.writes, 1)
				} else {
					require.Empty(t, f.arr.writes)
				}
			})
		}
	}
}
