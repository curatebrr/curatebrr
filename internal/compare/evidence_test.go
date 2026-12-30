// SPDX-License-Identifier: GPL-2.0-or-later

package compare

import (
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/connections"
	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
)

func TestComparisonRequiresTwoPositiveSizes(t *testing.T) {
	for _, kind := range []string{"plex", "silo"} {
		t.Run(kind, func(t *testing.T) {
			server := store.Connection{Kind: kind, SelectedLibraries: []string{"movies"}, Libraries: []store.Library{{ID: "movies", Paths: []string{"/media"}}}, Mapping: store.PathMapping{From: "/arr", To: "/media"}}
			source := store.CompareSource{Connection: store.Connection{Kind: "radarr"}, Titles: []store.ArrTitle{
				compareMovie(1, "/arr/Unknown", "both.mkv", 0),
				compareMovie(2, "/arr/Unknown", "arr.mkv", 0),
				compareMovie(3, "/arr/Unknown", "server.mkv", 12),
				compareMovie(4, "/arr/Missing", "gone.mkv", 0),
				compareMovie(5, "/arr/Changed", "movie.mkv", 12),
				compareMovie(6, "/arr/Match", "movie.mkv", 12),
			}}
			files := []store.LibraryFile{
				{LibraryID: "movies", Path: "/media/Unknown/both.mkv"},
				{LibraryID: "movies", Path: "/media/Unknown/arr.mkv", Size: 12},
				{LibraryID: "movies", Path: "/media/Unknown/server.mkv"},
				{LibraryID: "movies", Path: "/media/Changed/movie.mkv", Size: 14},
				{LibraryID: "movies", Path: "/media/Match/movie.mkv", Size: 12},
			}
			rows, summary := reconcile(server, []store.CompareSource{source}, files, time.Now())
			require.Len(t, rows, 2)
			require.ElementsMatch(t, []int64{4, 5}, []int64{rows[0].TitleID, rows[1].TitleID})
			require.Equal(t, 1, summary.Agreeing)
			require.Equal(t, 1, summary.Missing)
			require.Equal(t, 1, summary.SizeDiffers)
			require.Equal(t, 2, summary.Mismatches)
			require.Zero(t, summary.Unknown)
		})
	}
}

func TestInconclusiveCompareKeepsOpenDifference(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		f := newCompareFixture(t, []store.ArrTitle{compareMovie(3, "/arr/Movies/Differs", "movie.mkv", 300), otherMovie}, nil,
			map[string][]string{"movies": {"movie", "other"}},
			map[string]store.ArrFile{"movie": {Path: "/media/Movies/Differs/movie.mkv", Size: 299}, "other": otherFile})
		s := f.service()
		require.NoError(t, s.Tick(ctx))
		original, err := f.db.RefreshConfirmations(ctx)
		require.NoError(t, err)
		require.Len(t, original, 1)
		check := func(size int64) []store.RefreshConfirmation {
			t.Helper()
			file := f.files["movie"]
			file.Size = size
			f.files["movie"] = file
			require.NoError(t, s.RequestNow())
			require.NoError(t, s.Tick(ctx))
			rows, err := f.db.RefreshConfirmations(ctx)
			require.NoError(t, err)
			pending, err := f.db.PendingRefreshes(ctx)
			require.NoError(t, err)
			require.Empty(t, pending)
			require.Zero(t, f.refreshes)
			require.Len(t, f.summaries, 1)
			return rows
		}
		require.Equal(t, original, check(0))
		require.Equal(t, original, check(299))
		f.movies[0].Files[0].Size = 310
		require.Empty(t, check(0), "a replacement supersedes the old size at the same path")
		_, err = f.db.ManualRefreshTarget(ctx, f.server.ID, store.UIRefreshTitleID(original[0]))
		require.ErrorIs(t, err, store.ErrNotMismatch)
		require.Empty(t, check(310), "matching evidence resolves the backlog")
		require.Empty(t, check(0), "inconclusive evidence creates no new work")
		f.cards["movies"] = []string{"other"}
		require.NoError(t, s.RequestNow())
		require.NoError(t, s.Tick(ctx))
		pending, err := f.db.PendingRefreshes(ctx)
		require.NoError(t, err)
		require.Len(t, pending, 1, "a subsequent disappearance is actionable")
		require.Equal(t, "/arr/Movies/Differs", pending[0].Folder)
		require.Len(t, f.summaries, 1)
	})
}

func TestInconclusiveEpisodeSurvivesSiblingDifferences(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		const folder = "/arr/TV/Show/Season 1"
		const mapped = "/media/TV/Show/Season 1"
		first := store.ArrFile{Path: folder + "/1.mkv", Size: 300}
		second := store.ArrFile{Path: folder + "/2.mkv", Size: 200}
		show := store.ArrTitle{ID: 9, Name: "Show", Path: "/arr/TV/Show", Key: "/arr/TV/Show", Files: []store.ArrFile{first, second}}
		f := newCompareFixture(t, nil, []store.ArrTitle{show}, nil, map[string]store.ArrFile{
			"2": {Path: mapped + "/2.mkv", Size: 200},
		})
		service := f.service()
		check := func(size int64, sibling bool, want ...store.ArrFile) {
			t.Helper()
			name := mapped + "/1.mkv"
			if size == 299 {
				name = mapped + "//1.mkv"
			}
			f.files["1"] = store.ArrFile{Path: name, Size: size}
			f.cards = map[string][]string{"tv": {"1"}}
			if sibling {
				f.cards["tv"] = append(f.cards["tv"], "2")
			}
			require.NoError(t, service.RequestNow())
			require.NoError(t, service.Tick(ctx))
			pending, err := f.db.PendingRefreshes(ctx)
			require.NoError(t, err)
			require.Empty(t, pending)
			rows, err := f.db.RefreshConfirmations(ctx)
			require.NoError(t, err)
			if len(want) == 0 {
				require.Empty(t, rows)
				return
			}
			require.Len(t, rows, 1)
			require.ElementsMatch(t, want, rows[0].Expected)
			require.Equal(t, []store.ArrFile{{Path: mapped + "/1.mkv", Size: 299}}, rows[0].Seen)
		}
		check(299, true, first)
		check(0, false, first, second)
		check(0, true, first)
		check(299, true, first)
		check(300, true)
	})
}

func TestLegacyPlexZeroDoesNotHideNewMissingEpisode(t *testing.T) {
	ctx := t.Context()
	const folder = "/arr/TV/Show/Season 1"
	const mapped = "/media/TV/Show/Season 1"
	show := store.ArrTitle{ID: 9, Name: "Show", Path: "/arr/TV/Show", Key: "/arr/TV/Show", Files: []store.ArrFile{
		{Path: folder + "/1.mkv", Size: 300}, {Path: folder + "/2.mkv", Size: 200}, {Path: folder + "/3.mkv", Size: 500},
	}}
	f := newCompareFixture(t, nil, []store.ArrTitle{show}, nil, nil)
	plex, err := f.db.CreateConnection(ctx, store.Connection{Kind: "plex", Uses: &groups.Uses{Refreshes: true}, URL: "http://plex.test",
		Mapping: f.server.Mapping, Libraries: f.server.Libraries, SelectedLibraries: []string{"tv"}}, "plex-key")
	require.NoError(t, err)
	// Legacy comparison stored only differences. Episode 2 matched at the time.
	first := store.ArrFile{Path: mapped + "/1.mkv"}
	third := store.ArrFile{Path: mapped + "/3.mkv", Size: 499}
	old := store.RefreshConfirmation{ServerID: plex.ID, ServerRevision: plex.Revision, LibraryID: "tv", ConnectionID: f.sonarr.ID,
		SourceKind: "sonarr", Title: show, TitleID: show.ID, Folder: folder, Expected: show.Files, Seen: []store.ArrFile{first, third},
		State: store.ConfirmationMismatch, Origin: "compare", TargetRevision: "compare", Difference: "size differs", FinishedAt: f.now}
	source := store.CompareSource{Connection: f.sonarr, Before: []store.ArrTitle{show}, Titles: []store.ArrTitle{show}}
	require.NoError(t, f.db.SaveLibraryCompare(ctx, plex, []store.CompareSource{source}, nil, []store.RefreshConfirmation{old}, true, f.now, "", nil, ""))
	check := func(want store.ConfirmationState, files ...store.LibraryFile) {
		t.Helper()
		sources := []store.CompareSource{source}
		rows, _ := reconcile(plex, sources, files, f.now)
		require.NoError(t, f.db.SaveLibraryCompare(ctx, plex, sources, files, rows, false, f.now, "", nil, ""))
		records, err := f.db.RefreshConfirmations(ctx)
		require.NoError(t, err)
		require.Len(t, records, 1)
		require.Equal(t, want, connections.DisplayState(plex, records[0]))
		pending, err := f.db.PendingRefreshes(ctx)
		require.NoError(t, err)
		require.Empty(t, pending)
	}
	one := store.LibraryFile{LibraryID: "tv", Path: first.Path}
	two := store.LibraryFile{LibraryID: "tv", Path: mapped + "/2.mkv"}
	three := store.LibraryFile{LibraryID: "tv", Path: third.Path, Size: 500}
	check(store.ConfirmationMismatch, one, two)
	check("unknown", one, two, three)
	one.Size = 300
	check("unknown", one, two, three)
	check(store.ConfirmationMismatch, one, three)
}

func TestHistoricalPlexCatalogRequiresSameFileAndSource(t *testing.T) {
	ctx := t.Context()
	title := compareMovie(9, "/arr/Movies/Film", "film.mkv", 300)
	titles := []store.ArrTitle{title}
	f := newCompareFixture(t, titles, nil, nil, nil)
	server, err := f.db.CreateConnection(ctx, store.Connection{Kind: "plex", URL: "http://plex.invalid", Uses: &groups.Uses{Refreshes: true}, Mapping: f.server.Mapping, Libraries: f.server.Libraries, SelectedLibraries: []string{"movies", "tv"}}, "fixture")
	require.NoError(t, err)
	before, err := f.db.ArrTitles(ctx, f.radarr.ID)
	require.NoError(t, err)
	src := store.CompareSource{Connection: f.radarr, Before: before, Titles: titles}
	file := store.LibraryFile{LibraryID: "movies", Path: "/media/Movies/Film/film.mkv", Size: 300}
	at := f.db.RequestTime()
	require.NoError(t, f.db.SaveLibraryCompare(ctx, server, []store.CompareSource{src}, []store.LibraryFile{
		file,
		{LibraryID: "movies", Path: "/media/Movies/Film/old.mkv", Size: 5},
		{LibraryID: "movies", Path: "/media/Movies/Film/discs/cd1.mkv", Size: 12},
		{LibraryID: "movies", Path: "/media/Movies/Film/similar.mkv2", Size: 13},
	}, nil, true, at, "", nil, ""))
	for _, tc := range []struct {
		name, library string
		size          int64
		replaced      bool
		want          store.ConfirmationState
	}{
		{"current", "movies", 300, false, store.ConfirmationConfirmed},
		{"both sizes refreshed", "movies", 0, false, store.ConfirmationConfirmed},
		{"changed desired file", "movies", 299, false, "unknown"},
		{"other selected library", "tv", 300, false, "unknown"},
		{"replacement source", "movies", 300, true, "unknown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			source := f.radarr
			if tc.replaced {
				source.ArrGeneration++
			}
			rows := []store.RefreshConfirmation{{ServerID: server.ID, ServerRevision: server.Revision, ConnectionID: source.ID, LibraryID: tc.library, TitleID: title.ID, State: "unknown", FinishedAt: at.Add(-time.Minute), Expected: []store.ArrFile{{Path: title.Files[0].Path, Size: tc.size}}}}
			require.NoError(t, connections.CurrentConfirmations(ctx, f.db, map[string]store.Connection{source.ID: source, server.ID: server}, rows))
			require.Equal(t, tc.want, rows[0].State)
		})
	}
	for _, tc := range []struct {
		old  string
		want store.ConfirmationState
	}{
		{"old.mkv", store.ConfirmationMismatch},
		{"discs", store.ConfirmationMismatch},
		{"similar.mkv", store.ConfirmationConfirmed},
		{"gone.mkv", store.ConfirmationConfirmed},
	} {
		t.Run("renamed from "+tc.old, func(t *testing.T) {
			rows := []store.RefreshConfirmation{{ServerID: server.ID, ServerRevision: server.Revision, ConnectionID: f.radarr.ID, TitleID: title.ID, State: "unknown", FinishedAt: at.Add(-time.Minute), Expected: title.Files, Absent: []string{title.Path + "/" + tc.old}}}
			require.NoError(t, connections.CurrentConfirmations(ctx, f.db, map[string]store.Connection{server.ID: server, f.radarr.ID: f.radarr}, rows))
			require.Equal(t, tc.want, rows[0].State)
		})
	}
}
