// SPDX-License-Identifier: GPL-2.0-or-later

package requests

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
)

func (f *approvalFixture) choose(t *testing.T, edit func(groups.Settings)) {
	t.Helper()
	snapshot, err := f.db.GroupSettings(t.Context())
	require.NoError(t, err)
	next := snapshot.Settings
	edit(next)
	require.NoError(t, f.db.SaveGroupSettings(t.Context(), snapshot, next))
}

type runtimeTransport func(*http.Request) (*http.Response, error)

func (fn runtimeTransport) RoundTrip(r *http.Request) (*http.Response, error) { return fn(r) }

func TestPauseDuringApproval(t *testing.T) {
	for _, pauseAt := range []string{"GET /api/v3/movie/lookup", "PUT /api/v3/movie/editor", "POST /api/v3/movie"} {
		t.Run(pauseAt, func(t *testing.T) {
			ctx := t.Context()
			f := approvalSetup(t, "movie")
			if pauseAt == "PUT /api/v3/movie/editor" {
				f.arr.movie = Movie{ID: 51, TMDBID: 42, Title: "Snow"}
			}
			a := f.ask(t, f.one)
			paused := false
			f.service.transport = runtimeTransport(func(r *http.Request) (*http.Response, error) {
				require.False(t, paused, "call after pause: %s", r.URL.Path)
				response, err := f.arr.RoundTrip(r)
				if r.Method+" "+r.URL.Path == pauseAt {
					f.choose(t, func(s groups.Settings) { s.Groups[groups.Requests].Options[groups.Household] = false })
					paused = true
				}
				return response, err
			})
			_, err := f.service.approve(ctx, "owner", a.ID, a.Revision, "ok")
			require.True(t, paused)
			if pauseAt != "POST /api/v3/movie" {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
			require.NoError(t, f.db.Close())
			f.open(t)
			f.choose(t, func(s groups.Settings) { s.Groups[groups.Requests].Options[groups.Household] = true })
			current, err := f.db.Approval(ctx, a.ID)
			require.NoError(t, err)
			done, err := f.service.approve(ctx, "owner", a.ID, current.Revision, "ok")
			require.NoError(t, err)
			require.Equal(t, "approved", done.State)
			if pauseAt == "PUT /api/v3/movie/editor" {
				require.Equal(t, []string{"movie/editor", "command"}, f.arr.writes)
			} else {
				require.Equal(t, []string{"movie"}, f.arr.writes)
			}
		})
	}
}

func TestHouseholdUsesOnlyEligibleLookup(t *testing.T) {
	ctx := t.Context()
	f := approvalSetup(t, "movie")
	other, err := f.db.CreateConnection(ctx, store.Connection{Uses: &groups.Uses{Requests: true, Refreshes: true}, Kind: "radarr", Name: "Other", URL: "http://other.invalid"}, "fixture")
	require.NoError(t, err)
	f.choose(t, func(s groups.Settings) { s.Connections[other.ID] = groups.Uses{Refreshes: true} })
	a, err := f.service.requestHousehold(ctx, f.one, householdAsk("movie", "first"))
	require.NoError(t, err)
	require.Equal(t, f.connection.ID, a.Scope.Source)
	require.NoError(t, f.db.SaveHouseholdSource(ctx, "movie", store.HouseholdSource{ConnectionID: f.connection.ID, Generation: f.connection.ArrGeneration}))
	f.choose(t, func(s groups.Settings) {
		s.Connections[f.connection.ID] = groups.Uses{Requests: true, Paused: true}
		s.Connections[other.ID] = groups.Uses{Requests: true}
	})
	_, err = f.service.requestHousehold(ctx, f.one, householdAsk("movie", "second"))
	require.Error(t, err)
	_, err = f.service.approve(ctx, "owner", a.ID, a.Revision, "ok")
	require.Error(t, err)
	require.Empty(t, f.arr.writes)
}

func TestAvailabilityIndependentOfArrProgress(t *testing.T) {
	ctx := t.Context()
	f := approvalSetup(t, "movie")
	server := f.statusServer(t, "plex")
	a := f.approvedRequest(t, f.one)
	record, err := f.db.MovieRequest(ctx, a.RequestID, f.one)
	require.NoError(t, err)
	title := store.ArrTitle{ID: 51, Key: "/media/Snow", Path: "/media/Snow", ExternalID: "tmdb:42", Files: []store.ArrFile{{Path: "/media/Snow/movie.mkv", Size: 42}}}
	f.compareStatus(t, server, f.connection, title, store.LibraryFile{LibraryID: "video", Path: title.Files[0].Path, Size: 42, Identities: []string{"tmdb:42"}})
	for _, tc := range []struct {
		availability, use bool
		owner, household  string
	}{
		{false, true, "imported", "approved"}, {true, false, "imported", "approved"}, {true, true, "confirmed", "available"},
	} {
		f.choose(t, func(s groups.Settings) {
			s.Groups[groups.Requests].Options[groups.Availability] = tc.availability
			s.Connections[server.ID] = groups.Uses{Requests: tc.use, Refreshes: true}
		})
		got, err := movieRead(record, f.service.submittedCatalog(ctx, record.OwnerID, store.SavedRequest{ID: record.ID, Movie: &record}))
		require.NoError(t, err)
		require.Equal(t, tc.owner, got.ProgressStatus)
		if tc.owner == "imported" {
			require.Empty(t, got.MediaServers)
			require.Empty(t, got.ProgressProblems)
		}
		statuses, err := f.service.householdStatuses(ctx, f.one, []store.Approval{a})
		require.NoError(t, err)
		require.Equal(t, tc.household, statuses[a.ID])
	}
}

func TestRoutingOptionsAreIndependent(t *testing.T) {
	for _, tc := range []struct{ rules, tags bool }{
		{true, false}, {false, true}, {true, true},
	} {
		f := approvalSetup(t, "movie")
		ctx := t.Context()
		rule := store.RequestRule{Name: "House", Kind: "movie", ConnectionID: f.connection.ID, ArrGeneration: f.connection.ArrGeneration, Tags: f.arr.tags[:1]}
		require.NoError(t, f.db.SaveRequestRules(ctx, []store.RequestRule{rule}))
		f.choose(t, func(s groups.Settings) {
			s.Groups[groups.Requests].Options[groups.Rules] = tc.rules
			s.Groups[groups.Requests].Options[groups.Tags] = tc.tags
		})
		tagReads := 0
		f.service.transport = runtimeTransport(func(r *http.Request) (*http.Response, error) {
			if r.URL.Path == "/api/v3/tag" {
				tagReads++
			}
			return f.arr.RoundTrip(r)
		})
		a := f.approvedRequest(t, f.one)
		require.Equal(t, tc.rules, strings.Contains(a.Destination.Reason, rule.Name))
		require.Equal(t, tc.rules && tc.tags, tagReads > 0)
		require.Equal(t, tc.rules && tc.tags, len(f.arr.movie.Tags) > 0)
		saved, err := f.db.RequestRules(ctx)
		require.NoError(t, err)
		require.Equal(t, rule.Tags, saved[0].Tags)
	}
}

func TestSharedLidarrReads(t *testing.T) {
	f := approvalSetup(t, "movie")
	ctx := t.Context()
	plex := f.statusServer(t, "plex")
	music, err := f.db.CreateConnection(ctx, store.Connection{Uses: &groups.Uses{Requests: true, Refreshes: true}, Kind: "lidarr", Name: "Music", URL: "http://music.invalid", Webhook: &store.WebhookCredentials{Username: "test", PasswordHash: "fixture"}}, "fixture")
	require.NoError(t, err)
	var calls []string
	f.service.transport = runtimeTransport(func(r *http.Request) (*http.Response, error) {
		calls = append(calls, r.URL.Path)
		w := httptest.NewRecorder()
		_, err := w.WriteString(`[{"id":7,"artistName":"Song","foreignArtistId":"band","title":"Album","foreignAlbumId":"release","statistics":{"totalTrackCount":4}}]`)
		return w.Result(), err
	})
	require.NoError(t, f.db.SaveTMDBKey(ctx, "fixture"))
	f.choose(t, func(s groups.Settings) {
		s.Connections[music.ID] = groups.Uses{Requests: true}
		s.Sources[groups.TMDBAPI] = false
	})
	musicReads := NewMusicLookup(f.db, f.service.log, f.service.transport, time.Now)
	require.Len(t, f.service.upcomingAlbums(ctx).Albums, 1)
	_, err = f.service.householdDiscover(ctx, "movie")
	require.ErrorIs(t, err, errCatalogUnavailable)
	ids, err := musicReads.ArtistIDs(ctx)
	require.NoError(t, err)
	require.Equal(t, "band", ids["song"])
	check := store.AlbumCheck{ConnectionID: music.ID, ServerID: plex.ID, ReleaseGroupID: "release"}
	_, err = musicReads.AlbumScope(ctx, music, "fixture", check)
	require.Error(t, err)
	require.Equal(t, []string{"/api/v1/calendar", "/api/v1/artist"}, calls)
	calls = nil
	f.choose(t, func(s groups.Settings) {
		s.Connections[music.ID] = groups.Uses{Refreshes: true}
	})
	ids, err = musicReads.ArtistIDs(ctx)
	require.NoError(t, err)
	require.Empty(t, ids)
	_, err = musicReads.ArtistTracks(ctx, "band")
	require.ErrorIs(t, err, ErrArtistNotFound)
	require.Empty(t, f.service.upcomingAlbums(ctx).Albums)
	sources := musicReads.ArtworkSources(ctx, ArtworkQuery{Kind: "artist", ArtistID: "band"}, []store.Connection{music})
	require.Empty(t, sources.Lidarr(ctx))
	require.Empty(t, calls)
	scope, err := musicReads.AlbumScope(ctx, music, "fixture", check)
	require.NoError(t, err)
	require.Equal(t, 4, scope.Tracks)
	require.Equal(t, []string{"/api/v1/album"}, calls)
}

func TestWaitingMusicResumesAfterPause(t *testing.T) {
	f := approvalSetup(t, "movie")
	ctx := t.Context()
	music, err := f.db.CreateConnection(ctx, store.Connection{Uses: &groups.Uses{Requests: true, Refreshes: true}, Kind: "lidarr", Name: "Music", URL: "http://music.invalid"}, "fixture")
	require.NoError(t, err)
	record, err := f.db.BeginMusicRequest(ctx, store.MusicRequest{OwnerID: "owner", ConnectionID: music.ID, ArrGeneration: music.ArrGeneration, ArtistMbid: "band"})
	require.NoError(t, err)
	record.State = "waiting"
	record.Artist = []byte(`{"id":7,"foreignArtistId":"band"}`)
	record.PendingTags = f.arr.tags[:1]
	_, err = f.db.SaveMusicRequest(ctx, record)
	require.NoError(t, err)
	f.choose(t, func(s groups.Settings) { s.Groups[groups.Requests].Options[groups.Tags] = false })
	var writes []string
	calls := 0
	remote := runtimeTransport(func(r *http.Request) (*http.Response, error) {
		calls++
		w := httptest.NewRecorder()
		var body any
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v1/artist":
			body = []Artist{{ID: 7, ForeignArtistID: "band", MetadataProfileID: 3, Monitored: len(writes) > 0, MonitorNewItems: "all", Tags: []int64{1}}}
		case "GET /api/v1/tag":
			body = f.arr.tags
		case "GET /api/v1/album":
			body = []Album{}
		case "GET /api/v1/metadataprofile":
			body = []musicMetadataProfile{{ID: 3}}
		case "PUT /api/v1/artist/7":
			writes = append(writes, "artist")
			f.choose(t, func(s groups.Settings) { s.Connections[music.ID] = groups.Uses{Requests: true, Paused: true} })
			body = Artist{ID: 7}
		case "POST /api/v1/command":
			writes = append(writes, "search")
		default:
			t.Fatalf("unexpected call %s", r.URL.Path)
		}
		require.NoError(t, json.NewEncoder(w).Encode(body))
		return w.Result(), nil
	})
	f.service.transport = remote
	require.True(t, f.service.checkWaitingMusic(ctx))
	require.Zero(t, calls)
	f.choose(t, func(s groups.Settings) { s.Groups[groups.Requests].Options[groups.Tags] = true })
	require.True(t, f.service.checkWaitingMusic(ctx))
	require.Equal(t, []string{"artist"}, writes)
	require.NoError(t, f.db.Close())
	f.open(t)
	f.service.transport = remote
	calls = 0
	require.True(t, f.service.checkWaitingMusic(ctx))
	require.Zero(t, calls)
	f.choose(t, func(s groups.Settings) { s.Connections[music.ID] = groups.Uses{Requests: true} })
	require.False(t, f.service.checkWaitingMusic(ctx))
	require.Equal(t, []string{"artist", "search"}, writes)
	saved, err := f.db.MusicRequest(ctx, record.ID, "owner")
	require.NoError(t, err)
	require.Equal(t, "accepted", saved.State)
}

func TestSharedVideoTitle(t *testing.T) {
	f := approvalSetup(t, "movie")
	ctx := t.Context()
	plex := f.statusServer(t, "plex")
	title := store.ArrTitle{ID: 51, Name: "Snow", Key: "/media/Snow", Path: "/media/Snow", ExternalID: "tmdb:42", Files: []store.ArrFile{{Path: "/media/Snow/movie.mkv", Size: 42}}}
	require.NoError(t, f.db.SaveArrPoll(ctx, f.connection, f.db.RequestTime(), nil, []store.ArrTitle{title}, true))
	f.service.transport = runtimeTransport(func(r *http.Request) (*http.Response, error) {
		t.Fatalf("unexpected call %s", r.URL.Path)
		return nil, nil
	})
	f.choose(t, func(s groups.Settings) {
		s.Connections[f.connection.ID] = groups.Uses{Refreshes: true}
		s.Connections[plex.ID] = groups.Uses{Refreshes: true, Playback: true}
		s.Groups[groups.Refreshes].Options[groups.Confirmation] = false
	})
	get := func(path string, handler http.HandlerFunc) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		handler(w, httptest.NewRequestWithContext(ctx, "GET", path+"&connectionId="+f.connection.ID, nil))
		return w
	}
	status := get("/title?identity=tmdb:42", f.service.titleStatus)
	require.Equal(t, 200, status.Code)
	var info requestInfo
	require.NoError(t, json.Unmarshal(status.Body.Bytes(), &info))
	require.Equal(t, "Snow", info.Title)
	require.Equal(t, "imported", info.ArrStatus)
	require.Empty(t, info.MediaServers)
	require.Equal(t, 404, get("/search?term=Snow", f.service.search).Code)
	f.choose(t, func(s groups.Settings) { s.Connections[f.connection.ID] = groups.Uses{Refreshes: true, Paused: true} })
	require.Equal(t, 404, get("/title?identity=tmdb:42", f.service.titleStatus).Code)
	details := get("/details?kind=movie&id=42", f.service.titleDetails)
	require.Equal(t, 200, details.Code)
	require.Contains(t, details.Body.String(), "unavailable")
}

func TestSeriesReconcilePausesBeforeNextRead(t *testing.T) {
	f := approvalSetup(t, "tv")
	ctx := t.Context()
	a, err := f.service.propose(ctx, f.one, "tv", 42, store.ApprovalScope{Source: f.connection.ID, AllSeasons: true})
	require.NoError(t, err)
	_, err = f.service.approve(ctx, "owner", a.ID, a.Revision, "ok")
	require.NoError(t, err)
	f.arr.series.Seasons = append(f.arr.series.Seasons, Season{Number: 4})
	calls := 0
	f.service.transport = runtimeTransport(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.URL.Path == "/api/v3/series/52" {
			w := httptest.NewRecorder()
			require.NoError(t, json.NewEncoder(w).Encode(f.arr.series))
			return w.Result(), nil
		}
		response, err := f.arr.RoundTrip(r)
		if r.URL.Path == "/api/v3/command" {
			f.choose(t, func(s groups.Settings) { s.Connections[f.connection.ID] = groups.Uses{Refreshes: true} })
		}
		return response, err
	})
	f.choose(t, func(s groups.Settings) { s.Groups[groups.Requests].Options[groups.Household] = false })
	require.NoError(t, f.service.Reconcile(ctx, f.connection.ID))
	require.Zero(t, calls)
	f.choose(t, func(s groups.Settings) { s.Groups[groups.Requests].Options[groups.Household] = true })
	require.NoError(t, f.service.Reconcile(ctx, f.connection.ID))
	require.Len(t, f.arr.searches, 1)
	before := calls
	require.NoError(t, f.service.Reconcile(ctx, f.connection.ID))
	require.Equal(t, before, calls)
	f.choose(t, func(s groups.Settings) { s.Connections[f.connection.ID] = groups.Uses{Requests: true} })
	require.NoError(t, f.service.Reconcile(ctx, f.connection.ID))
	require.Greater(t, calls, before)
	require.Equal(t, [][]int64{{104}}, f.arr.searches)
}

func TestWatchedUsesRecordingServers(t *testing.T) {
	f := approvalSetup(t, "movie")
	ctx := t.Context()
	server := f.statusServer(t, "plex")
	other := f.statusServer(t, "silo")
	a := f.approvedRequest(t, f.one)
	record, err := f.db.MovieRequest(ctx, a.RequestID, f.one)
	require.NoError(t, err)
	play := store.ViewerPlay{Viewer: store.Viewer{NativeID: "one", Name: "One"}, Play: store.Play{ServerKind: "plex", ServerID: "one", Source: "recorder", NativeID: "play", TMDBID: new(int64(42)), Completed: new(true), StartedAt: "2026-12-01T12:00:00Z", EndedAt: "2026-12-01T14:00:00Z"}}
	require.NoError(t, f.db.BeginWatchSync(ctx, server, "one"))
	require.NoError(t, f.db.SaveWatchPage(ctx, server, "one", []store.ViewerPlay{play}, nil, true))
	for _, tc := range []struct{ use, record bool }{{false, true}, {true, false}, {true, true}} {
		f.choose(t, func(s groups.Settings) {
			s.Connections[other.ID] = groups.Uses{Playback: true}
			s.Connections[server.ID] = groups.Uses{Requests: true, Playback: tc.use}
			s.Groups[groups.Playback].Options[groups.Recording] = tc.record
		})
		got, err := movieRead(record, f.service.submittedCatalog(ctx, record.OwnerID, store.SavedRequest{ID: record.ID, Movie: &record}))
		require.NoError(t, err)
		require.Equal(t, tc.use && tc.record, got.Watch != nil)
	}
}

func TestArtworkRequiresMatchingPlexUse(t *testing.T) {
	ctx := t.Context()
	f := approvalSetup(t, "movie")
	plex, err := f.db.CreateConnection(ctx, store.Connection{Uses: &groups.Uses{Requests: true, Refreshes: true, Playback: true}, Kind: "plex", Name: "Music", URL: "http://plex.invalid", Libraries: []store.Library{{ID: "2", Type: "artist"}}, SelectedLibraries: []string{"2"}}, "fixture")
	require.NoError(t, err)
	var calls []string
	f.service.transport = runtimeTransport(func(r *http.Request) (*http.Response, error) {
		calls = append(calls, r.URL.Path)
		w := httptest.NewRecorder()
		_, err := w.WriteString(`{"MediaContainer":{"machineIdentifier":"home","size":0,"Metadata":[]}}`)
		return w.Result(), err
	})
	musicReads := NewMusicLookup(f.db, f.service.log, f.service.transport, time.Now)
	for _, tc := range []struct {
		use      groups.Uses
		expected []string
	}{
		{groups.Uses{Requests: true}, []string{"/library/sections/2/all"}},
		{groups.Uses{Playback: true}, []string{"/identity", "/library/metadata/17"}},
		{groups.Uses{Requests: true, Playback: true, Paused: true}, nil},
	} {
		f.choose(t, func(s groups.Settings) { s.Connections[plex.ID] = tc.use })
		calls = nil
		musicReads.ArtworkSources(ctx, ArtworkQuery{Kind: "artist", Artist: "Song"}, []store.Connection{plex})
		musicReads.ArtworkSources(ctx, ArtworkQuery{Kind: "track", ServerID: "home", RatingKey: "17"}, []store.Connection{plex})
		require.Equal(t, tc.expected, calls)
	}
}

func TestRequestAdviceFollowsRefreshOptionsAndUses(t *testing.T) {
	f := approvalSetup(t, "movie")
	server := f.statusServer(t, "plex")
	file := store.ArrFile{Path: "/media/Snow/movie.mkv", Size: 42}
	for _, tc := range []struct {
		name                             string
		off                              groups.Option
		disableGroup, disableServer      bool
		wantCompare, wantWait, wantRetry bool
	}{
		{name: "all", wantCompare: true, wantWait: true, wantRetry: true},
		{name: "no comparison", off: groups.Comparison, wantWait: true, wantRetry: true},
		{name: "no confirmation", off: groups.Confirmation, wantCompare: true},
		{name: "no retries", off: groups.Retries, wantCompare: true, wantWait: true},
		{name: "requests only", disableGroup: true},
		{name: "server used only for requests", disableServer: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f.choose(t, func(s groups.Settings) {
				refresh := s.Groups[groups.Refreshes]
				refresh.Enabled = !tc.disableGroup
				for _, opt := range []groups.Option{groups.Comparison, groups.Confirmation, groups.Retries} {
					refresh.Options[opt] = tc.off != opt
				}
				s.Groups[groups.Refreshes] = refresh
				s.Connections[server.ID] = groups.Uses{Requests: true, Refreshes: !tc.disableServer}
			})
			catalog := f.service.submittedCatalog(t.Context(), "")
			require.NoError(t, catalog.err)
			problem := func(state store.ConfirmationState) string {
				evidence := videoEvidence{source: f.connection}
				if state != "" {
					evidence.observations = []*store.RefreshConfirmation{{ServerID: server.ID, Expected: []store.ArrFile{file}, State: state}}
				}
				covered := evidence.coverage([]store.ArrFile{file}, catalog)
				var info requestInfo
				info.confirm([]store.ArrFile{file}, covered, catalog)
				require.NotEmpty(t, info.ProgressProblems)
				return strings.Join(info.ProgressProblems, " ")
			}
			require.Equal(t, tc.wantCompare, strings.Contains(problem(""), "Check now"))
			require.Equal(t, tc.wantWait, strings.Contains(problem(store.ConfirmationPending), "finish refreshing"))
			require.Equal(t, tc.wantRetry, strings.Contains(problem(store.ConfirmationMismatch), "Refresh the title"))
		})
	}
}

func TestMusicLookupFollowsLidarrUseChanges(t *testing.T) {
	ctx := t.Context()
	f := approvalSetup(t, "movie")
	sources := make([]store.Connection, 0, 2)
	for _, name := range []string{"first", "second"} {
		c, err := f.db.CreateConnection(ctx, store.Connection{
			Kind: "lidarr", Name: name, URL: "http://" + name + ".invalid",
			Uses:    &groups.Uses{Requests: true, Refreshes: true},
			Webhook: &store.WebhookCredentials{Username: "test", PasswordHash: "fixture"},
		}, "fixture")
		require.NoError(t, err)
		sources = append(sources, c)
	}
	var calls []string
	reader := NewMusicLookup(f.db, f.service.log, runtimeTransport(func(r *http.Request) (*http.Response, error) {
		calls = append(calls, r.Method+" "+r.URL.Host+r.URL.Path)
		w := httptest.NewRecorder()
		_, err := w.WriteString(`[{"id":1,"artistName":"Band","foreignArtistId":"` + r.URL.Host + `"}]`)
		return w.Result(), err
	}), time.Now)
	ids, err := reader.ArtistIDs(ctx)
	require.NoError(t, err)
	require.Empty(t, ids)
	require.ElementsMatch(t, []string{"GET first.invalid/api/v1/artist", "GET second.invalid/api/v1/artist"}, calls)
	art := reader.ArtworkSources(ctx, ArtworkQuery{Kind: "artist", ArtistID: "first.invalid"}, sources[:1])
	require.NotNil(t, art.Lidarr)
	for _, selected := range []int{1, 0} {
		f.choose(t, func(s groups.Settings) {
			for i, c := range sources {
				s.Connections[c.ID] = groups.Uses{Requests: i == selected, Refreshes: true}
			}
		})
		calls = nil
		if selected == 1 {
			require.Empty(t, art.Lidarr(ctx))
			require.Empty(t, calls, "a delayed fallback must recheck its use")
		}
		host := sources[selected].Name + ".invalid"
		for range 2 {
			ids, err = reader.ArtistIDs(ctx)
			require.NoError(t, err)
			require.Equal(t, map[string]string{"band": host}, ids)
		}
		require.Equal(t, []string{"GET " + host + "/api/v1/artist"}, calls)
	}
}
