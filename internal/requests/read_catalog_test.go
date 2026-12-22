// SPDX-License-Identifier: GPL-2.0-or-later

package requests

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
	"github.com/curatebrr/curatebrr/internal/store/storetest"
)

func TestRequestListDoesNotCombineCatalogAndTitleFromDifferentComparisons(t *testing.T) {
	ctx := t.Context()
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	db, err := storetest.Open(ctx, filepath.Join(t.TempDir(), "catalog.db"), store.WithLocation(time.UTC), store.WithClock(func() time.Time { return now }))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	source, err := db.CreateConnection(ctx, store.Connection{Uses: &groups.Uses{Requests: true, Refreshes: true}, Kind: "radarr", Name: "Movies", URL: "http://radarr.invalid"}, "secret")
	require.NoError(t, err)
	server, err := db.CreateConnection(ctx, store.Connection{Uses: &groups.Uses{Requests: true, Refreshes: true},
		Kind: "plex", Name: "Cinema", URL: "http://plex.invalid",
		Libraries: []store.Library{{ID: "video", Paths: []string{"/movies"}}}, SelectedLibraries: []string{"video"},
	}, "secret")
	require.NoError(t, err)
	const path = "/movies/Arrival/movie.mkv"
	title := store.ArrTitle{ID: 31, Key: "/movies/Arrival", Path: "/movies/Arrival", ExternalID: "tmdb:329865"}
	require.NoError(t, db.SaveArrPoll(ctx, source, now, nil, []store.ArrTitle{title}, true))
	compare := func(files []store.LibraryFile) {
		before, err := db.ArrTitles(ctx, source.ID)
		require.NoError(t, err)
		input := store.CompareSource{Connection: source, Before: before, Titles: []store.ArrTitle{title}}
		require.NoError(t, db.SaveLibraryCompare(ctx, server, []store.CompareSource{input}, files, nil, true, now, "", nil, ""))
	}
	service := &Service{db: db}
	catalog := service.newRequestCatalog(ctx)
	read := func() string {
		info := requestInfo{Kind: "movie"}
		evidence, err := service.libraryInfo(ctx, source.ID, source.ArrGeneration, title.ExternalID, title.ID, "", nil, &info, catalog)
		require.NoError(t, err)
		require.NoError(t, service.videoProgress(ctx, evidence, "accepted", "", title.ID, now, nil, &info, catalog))
		return info.ProgressStatus
	}
	compare([]store.LibraryFile{{LibraryID: "video", Path: path, Size: 42}})
	require.Equal(t, "searching", read())
	now = now.Add(time.Second)
	title.Files = []store.ArrFile{{Path: path, Size: 42}}
	compare(nil)
	require.Equal(t, "imported", read())
}
