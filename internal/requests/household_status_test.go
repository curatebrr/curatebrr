// SPDX-License-Identifier: GPL-2.0-or-later

package requests

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
)

func (f *approvalFixture) approvedRequest(t *testing.T, user string, seasons ...int) store.Approval {
	t.Helper()
	a := f.ask(t, user, seasons...)
	done, err := f.service.approve(t.Context(), "owner", a.ID, a.Revision, "ok")
	require.NoError(t, err)
	return done
}

func (f *approvalFixture) statusServer(t *testing.T, kind string) store.Connection {
	t.Helper()
	server, err := f.db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Requests: true, Refreshes: true, Playback: true},
		Kind: kind, Name: kind, URL: "http://" + kind + ".invalid",
		Libraries: []store.Library{{ID: "video", Paths: []string{"/media"}}}, SelectedLibraries: []string{"video"},
	}, "fixture")
	require.NoError(t, err)
	return server
}

func (f *approvalFixture) compareStatus(t *testing.T, server, source store.Connection, title store.ArrTitle, files ...store.LibraryFile) {
	t.Helper()
	ctx := t.Context()
	before, err := f.db.ArrTitles(ctx, source.ID)
	require.NoError(t, err)
	input := store.CompareSource{Connection: source, Before: before, Titles: []store.ArrTitle{title}}
	require.NoError(t, f.db.SaveLibraryCompare(ctx, server, []store.CompareSource{input}, files, nil, true, f.db.RequestTime(), "", nil, ""))
}

func TestHouseholdStatusesPrivateMovieAvailability(t *testing.T) {
	ctx := t.Context()
	f := approvalSetup(t, "movie")
	home := f.connection
	plex := f.statusServer(t, "plex")
	first := f.approvedRequest(t, f.one)
	second := f.approvedRequest(t, f.two)
	other, err := f.db.CreateConnection(ctx, store.Connection{Uses: &groups.Uses{Requests: true, Refreshes: true}, Kind: "radarr", Name: "Other", URL: "http://other.invalid"}, "fixture")
	require.NoError(t, err)
	f.connection = other
	f.arr.queued = true
	alternate := f.approvedRequest(t, f.one)
	history := []store.Approval{first, second, alternate}
	check := func(homeStatus string) {
		t.Helper()
		got, err := f.service.householdStatuses(ctx, f.one, history)
		require.NoError(t, err)
		require.Equal(t, map[string]string{first.ID: homeStatus, alternate.ID: "approved"}, got)
		got, err = f.service.householdStatuses(ctx, f.two, history)
		require.NoError(t, err)
		require.Equal(t, map[string]string{second.ID: homeStatus}, got)
	}
	check("approved")
	play := store.ViewerPlay{
		Viewer: store.Viewer{NativeID: "private", Name: "Another viewer"},
		Play: store.Play{ServerKind: "plex", ServerID: "installation", Source: "recorder", NativeID: "play",
			TMDBID: new(int64(42)), Completed: new(true), StartedAt: "2026-12-01T12:00:00Z", EndedAt: "2026-12-01T14:00:00Z"},
	}
	require.NoError(t, f.db.BeginWatchSync(ctx, plex, "installation"))
	require.NoError(t, f.db.SaveWatchPage(ctx, plex, "installation", []store.ViewerPlay{play}, nil, true))
	watch, err := f.db.MovieRequestWatch(ctx, 42)
	require.NoError(t, err)
	require.NotNil(t, watch)
	check("approved")

	title := store.ArrTitle{ID: 51, Key: "/media/Snow", Path: "/media/Snow", ExternalID: "tmdb:42", Files: []store.ArrFile{{Path: "/media/Snow/movie.mkv", Size: 42}}}
	library := store.LibraryFile{LibraryID: "video", Path: title.Files[0].Path, Size: 41, Identities: []string{"tmdb:42"}}
	f.compareStatus(t, plex, home, title, library)
	check("approved")
	library.Size = 42
	f.compareStatus(t, plex, home, title, library)
	check("available")

	for _, tc := range []struct {
		name   string
		change func(*store.Approval)
	}{
		{"other requester receipt", func(a *store.Approval) { a.RequestID = second.RequestID }},
		{"other destination receipt", func(a *store.Approval) { a.RequestID = alternate.RequestID }},
		{"wrong generation", func(a *store.Approval) { a.Destination.Generation++ }},
		{"wrong title", func(a *store.Approval) { a.ExternalID++ }},
		{"missing receipt", func(a *store.Approval) { a.RequestID = "" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := first
			tc.change(&a)
			got, err := f.service.householdStatuses(ctx, f.one, []store.Approval{a})
			require.NoError(t, err)
			require.Equal(t, map[string]string{a.ID: "approved"}, got)
		})
	}

	silo := f.statusServer(t, "silo")
	check("approved")
	library.Size = 41
	f.compareStatus(t, silo, home, title, library)
	check("available")
	home.URL = "http://replacement.invalid"
	replaced, err := f.db.UpdateConnection(ctx, home, nil)
	require.NoError(t, err)
	f.compareStatus(t, silo, replaced, title, library)
	check("approved")
}

func TestHouseholdStatusesSharedSeriesReceipt(t *testing.T) {
	ctx := t.Context()
	f := approvalSetup(t, "tv")
	silo := f.statusServer(t, "silo")
	first := f.approvedRequest(t, f.one, 1)
	second := f.approvedRequest(t, f.one, 2)
	require.Equal(t, first.RequestID, second.RequestID)
	record, err := f.db.SeriesRequest(ctx, first.RequestID, f.one)
	require.NoError(t, err)
	title := store.ArrTitle{ID: 52, Key: "/media/Winter", Path: "/media/Winter", ExternalID: "tvdb:42", Files: []store.ArrFile{
		{Path: "/media/Winter/one.mkv", Size: 12}, {Path: "/media/Winter/two.mkv", Size: 21},
	}}
	aired := f.db.RequestTime().Add(-time.Hour).Format(time.RFC3339)
	future := f.db.RequestTime().Add(time.Hour).Format(time.RFC3339)
	record.Progress = store.SeriesProgress{Total: 3, Episodes: []store.RequestEpisode{
		{ID: 101, Season: 1, AirDateUTC: aired, File: &title.Files[0]},
		{ID: 102, Season: 2, AirDateUTC: aired, File: &title.Files[1]},
		{ID: 103, Season: 1, AirDateUTC: future},
	}}
	file1 := store.LibraryFile{LibraryID: "video", Path: title.Files[0].Path}
	file2 := store.LibraryFile{LibraryID: "video", Path: title.Files[1].Path}
	check := func(one, two string) {
		t.Helper()
		_, err := f.db.SaveSeriesRequest(ctx, record)
		require.NoError(t, err)
		got, err := f.service.householdStatuses(ctx, f.one, []store.Approval{first, second})
		require.NoError(t, err)
		require.Equal(t, map[string]string{first.ID: one, second.ID: two}, got)
	}
	f.compareStatus(t, silo, f.connection, title, file1)
	check("available", "approved")
	f.compareStatus(t, silo, f.connection, title, file1, file2)
	check("available", "available")
	record.Progress.Episodes[2].AirDateUTC = ""
	check("approved", "available")
	record.Progress.Episodes[2].AirDateUTC = aired
	check("approved", "available")
	record.Progress.Total++
	check("approved", "approved")
}

func TestHouseholdStatusesDecisionPrivacy(t *testing.T) {
	approvals := make([]store.Approval, 0, 8)
	for _, state := range []string{"pending", "approving", "reconfirm", "uncertain", "declined", "superseded"} {
		approvals = append(approvals, store.Approval{ID: state, RequesterID: "one", State: state})
	}
	approvals = append(approvals, store.Approval{ID: "other", RequesterID: "two"}, store.Approval{ID: "anonymous"})
	s := &Service{}
	got, err := s.householdStatuses(t.Context(), "one", approvals)
	require.NoError(t, err)
	require.Equal(t, map[string]string{"pending": "pending", "approving": "pending", "reconfirm": "pending", "uncertain": "pending", "declined": "declined", "superseded": "declined"}, got)
	got, err = s.householdStatuses(t.Context(), "", approvals)
	require.NoError(t, err)
	require.Empty(t, got)
}

func TestHouseholdStatusesRespectCurrentRefresh(t *testing.T) {
	ctx := t.Context()
	f := approvalSetup(t, "movie")
	a := f.approvedRequest(t, f.one)
	server := f.statusServer(t, "plex")
	title := store.ArrTitle{ID: 51, Key: "/media/Snow", Path: "/media/Snow", ExternalID: "tmdb:42", Files: []store.ArrFile{{Path: "/media/Snow/movie.mkv", Size: 42}}}
	refresh := func(id int64, state store.ConfirmationState, seen ...store.ArrFile) {
		t.Helper()
		now := f.db.RequestTime()
		event := store.ArrEvent{HistoryID: id, TitleID: title.ID, TitleKey: title.Key, Type: "downloadFolderImported", Date: now, Payload: []byte(`{}`)}
		require.NoError(t, f.db.SaveArrPoll(ctx, f.connection, now, []store.ArrEvent{event}, []store.ArrTitle{title}, false))
		pending, err := f.db.PendingRefreshFolder(ctx, title.Path)
		require.NoError(t, err)
		targets, err := f.db.RefreshTargets(ctx, server, title.Path, pending)
		require.NoError(t, err)
		require.NoError(t, f.db.CompleteRefresh(ctx, pending, []store.Connection{server}))
		require.NoError(t, f.db.RecordRefreshSent(ctx, server, targets, now, false))
		rows, err := f.db.PendingConfirmations(ctx)
		require.NoError(t, err)
		require.Len(t, rows, 1)
		next := rows[0]
		next.State, next.FinishedAt, next.Seen = state, now, seen
		if state == store.ConfirmationConfirmed {
			next.Seen = title.Files
		}
		changed, err := f.db.AdvanceConfirmation(ctx, rows[0], next)
		require.NoError(t, err)
		require.True(t, changed)
	}
	title.Files[0].Size = 0
	refresh(1, store.ConfirmationConfirmed)
	got, err := f.service.householdStatuses(ctx, f.one, []store.Approval{a})
	require.NoError(t, err)
	require.Equal(t, "approved", got[a.ID])
	title.Files[0].Size = 42
	refresh(2, store.ConfirmationConfirmed)
	got, err = f.service.householdStatuses(ctx, f.one, []store.Approval{a})
	require.NoError(t, err)
	require.Equal(t, "available", got[a.ID])
	f.compareStatus(t, server, f.connection, title, store.LibraryFile{LibraryID: "video", Path: title.Files[0].Path, Size: 42})
	refresh(3, store.ConfirmationMismatch)
	got, err = f.service.householdStatuses(ctx, f.one, []store.Approval{a})
	require.NoError(t, err)
	require.Equal(t, "approved", got[a.ID])
	refresh(4, store.ConfirmationMismatch, store.ArrFile{Path: title.Files[0].Path})
	got, err = f.service.householdStatuses(ctx, f.one, []store.Approval{a})
	require.NoError(t, err)
	require.Equal(t, "approved", got[a.ID], "an older catalog cannot replace the inconclusive receipt")
	f.compareStatus(t, server, f.connection, title, store.LibraryFile{LibraryID: "video", Path: title.Files[0].Path, Size: 42})
	got, err = f.service.householdStatuses(ctx, f.one, []store.Approval{a})
	require.NoError(t, err)
	require.Equal(t, "available", got[a.ID], "newer positive evidence replaces the inconclusive receipt")
}

func TestHouseholdLegacyPlexSizeDoesNotConfirmAnotherSeason(t *testing.T) {
	ctx := t.Context()
	f := approvalSetup(t, "tv")
	plex := f.statusServer(t, "plex")
	one := f.approvedRequest(t, f.one, 1)
	two := f.approvedRequest(t, f.two, 2)
	title := store.ArrTitle{ID: 52, Key: "/media/Winter", Path: "/media/Winter", ExternalID: "tvdb:42", Files: []store.ArrFile{{Path: "/media/Winter/S1/one.mkv", Size: 12}, {Path: "/media/Winter/S2/two.mkv", Size: 21}}}
	for i, a := range []store.Approval{one, two} {
		row, err := f.db.SeriesRequest(ctx, a.RequestID, a.RequesterID)
		require.NoError(t, err)
		row.Progress = store.SeriesProgress{Total: 1, Episodes: []store.RequestEpisode{{ID: int64(i + 1), Season: i + 1, AirDateUTC: f.db.RequestTime().Add(-time.Hour).Format(time.RFC3339), File: &title.Files[i]}}}
		_, err = f.db.SaveSeriesRequest(ctx, row)
		require.NoError(t, err)
	}
	first := store.LibraryFile{LibraryID: "video", Path: title.Files[0].Path, Series: true}
	second := store.LibraryFile{LibraryID: "video", Path: title.Files[1].Path, Series: true, Size: 21}
	for _, tc := range []struct {
		size   int64
		status string
	}{{0, "approved"}, {12, "available"}} {
		first.Size = tc.size
		f.compareStatus(t, plex, f.connection, title, second, first)
		for _, a := range []store.Approval{one, two} {
			got, err := f.service.householdStatuses(ctx, a.RequesterID, []store.Approval{two, one})
			require.NoError(t, err)
			want := "available"
			if a.ID == one.ID {
				want = tc.status
			}
			require.Equal(t, map[string]string{a.ID: want}, got)
		}
	}
}
