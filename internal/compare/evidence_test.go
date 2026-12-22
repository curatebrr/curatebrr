// SPDX-License-Identifier: GPL-2.0-or-later

package compare

import (
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"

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
		f := newCompareFixture(t, []store.ArrTitle{compareMovie(3, "/arr/Movies/Differs", "movie.mkv", 300)}, nil,
			map[string][]string{"movies": {"movie"}},
			map[string]store.ArrFile{"movie": {Path: "/media/Movies/Differs/movie.mkv", Size: 299}})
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
		require.Empty(t, check(300), "matching evidence resolves the backlog")
		require.Empty(t, check(0), "inconclusive evidence creates no new work")
		f.cards["movies"] = nil
		require.NoError(t, s.RequestNow())
		require.NoError(t, s.Tick(ctx))
		pending, err := f.db.PendingRefreshes(ctx)
		require.NoError(t, err)
		require.Len(t, pending, 1, "a subsequent disappearance is actionable")
		require.Equal(t, "/arr/Movies/Differs", pending[0].Folder)
		require.Len(t, f.summaries, 1)
	})
}
