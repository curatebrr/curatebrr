// SPDX-License-Identifier: GPL-2.0-or-later

package compare

import (
	"testing"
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
