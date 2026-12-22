// SPDX-License-Identifier: GPL-2.0-or-later

package requests

import (
	"context"
	"database/sql"
	"fmt"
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
	service := &Service{requestReads: requestReads{db: db}}
	catalog := service.submittedCatalog(ctx, "")
	read := func() string {
		require.NoError(t, db.ReadRequests(ctx, func(snapshot *store.RequestSnapshot) error {
			return catalog.loadVideos(ctx, snapshot, []videoLookup{{source.ID, source.ArrGeneration, title.ExternalID, title.ID, nil}})
		}))
		info := requestInfo{Kind: "movie"}
		evidence, err := libraryInfo(source.ID, source.ArrGeneration, title.ExternalID, title.ID, "", nil, &info, catalog)
		require.NoError(t, err)
		require.NoError(t, videoProgress(evidence, "accepted", "", title.ID, now, nil, &info, catalog))
		return info.ProgressStatus
	}
	compare([]store.LibraryFile{{LibraryID: "video", Path: path, Size: 42}})
	require.Equal(t, "searching", read())
	now = now.Add(time.Second)
	title.Files = []store.ArrFile{{Path: path, Size: 42}}
	compare(nil)
	require.Equal(t, "imported", read())

	now = now.Add(time.Second)
	files := make([]store.LibraryFile, 1, 1001)
	files[0] = store.LibraryFile{LibraryID: "video", Path: path, Size: 42, Identities: []string{title.ExternalID}}
	for i := range 1000 {
		files = append(files, store.LibraryFile{LibraryID: "video", Path: fmt.Sprintf("/movies/other/%d.mkv", i), Size: 42, Identities: []string{fmt.Sprintf("tmdb:%d", i+1)}})
	}
	compare(files)
	require.Equal(t, "confirmed", read())
	result := catalog.servers[0].catalog
	require.Equal(t, map[store.CatalogPath]int64{{LibraryID: "video", Path: path}: 42}, result.Sizes)
	require.Equal(t, []string{"video"}, result.Libraries[store.CatalogIdentity{ExternalID: title.ExternalID}])
	now = now.Add(time.Second)
	title.Files[0].Size = 0
	files[0].Size = 0
	compare(files)
	require.Equal(t, "imported", read())
}

type comparisonDuringRead struct {
	*store.RequestSnapshot
	replace func()
}

func (r comparisonDuringRead) Videos(ctx context.Context, source store.Connection, requested map[string]int64, confirm bool) (map[string]*store.RequestVideo, error) {
	videos, err := r.RequestSnapshot.Videos(ctx, source, requested, confirm)
	if err == nil {
		r.replace()
	}
	return videos, err
}

func TestSavedRequestDuringAtomicComparison(t *testing.T) {
	ctx := t.Context()
	name := filepath.Join(t.TempDir(), "overlap.db")
	wal, err := sql.Open("sqlite", "file:"+name+"?_pragma=journal_mode(WAL)")
	require.NoError(t, err)
	require.NoError(t, wal.PingContext(ctx))
	require.NoError(t, wal.Close())
	db, err := storetest.Open(ctx, name)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	_, err = db.CreateOwner(ctx, "owner", "owner", "fixture")
	require.NoError(t, err)
	uses := &groups.Uses{Requests: true, Refreshes: true}
	source, err := db.CreateConnection(ctx, store.Connection{Uses: uses, Kind: "radarr", Name: "Movies", URL: "http://radarr.invalid"}, "fixture")
	require.NoError(t, err)
	server, err := db.CreateConnection(ctx, store.Connection{Uses: uses, Kind: "plex", Name: "Cinema", URL: "http://plex.invalid", Libraries: []store.Library{{ID: "video", Paths: []string{"/movies"}}}, SelectedLibraries: []string{"video"}}, "fixture")
	require.NoError(t, err)
	saved, _, err := db.BeginMovieRequest(ctx, store.MovieRequest{OwnerID: "owner", ConnectionID: source.ID, ArrGeneration: source.ArrGeneration, TMDBID: 42})
	require.NoError(t, err)
	saved.State = "accepted"
	_, err = db.SaveMovieRequest(ctx, saved)
	require.NoError(t, err)
	writer, err := storetest.Open(ctx, name)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, writer.Close()) })
	title := store.ArrTitle{ID: 42, Key: "/movies/Moon", Path: "/movies/Moon", ExternalID: "tmdb:42"}
	require.NoError(t, writer.SaveArrPoll(ctx, source, time.Now(), nil, []store.ArrTitle{title}, true))
	compare := func(path string) {
		before, err := writer.ArrTitles(ctx, source.ID)
		require.NoError(t, err)
		title.Files = []store.ArrFile{{Path: path, Size: 42}}
		input := store.CompareSource{Connection: source, Before: before, Titles: []store.ArrTitle{title}}
		files := []store.LibraryFile{{LibraryID: "video", Path: path, Size: 42}}
		require.NoError(t, writer.SaveLibraryCompare(ctx, server, []store.CompareSource{input}, files, nil, true, time.Now(), "", nil, ""))
	}
	service := &Service{requestReads: requestReads{db: db}}
	compare("/movies/Moon/a.mkv")
	for i := range 8 {
		old := title.Files[0].Path
		next := fmt.Sprintf("/movies/Moon/%d.mkv", i)
		var catalog *requestCatalog
		var record store.MovieRequest
		require.NoError(t, db.ReadRequests(ctx, func(snapshot *store.RequestSnapshot) error {
			rows, err := snapshot.SavedRequests(ctx, "owner", store.RequestFilter{ID: 42})
			require.NoError(t, err)
			require.Len(t, rows, 1)
			record = *rows[0].Movie
			catalog = service.catalogFor(snapshot, groups.Requests)

			reader := comparisonDuringRead{snapshot, func() { compare(next) }}
			return catalog.loadVideos(ctx, reader, savedVideos(rows))
		}))
		require.Equal(t, next, title.Files[0].Path)
		require.Equal(t, old, catalog.videos[source.ID][title.ExternalID].Title.Files[0].Path)
		row, err := movieRead(record, catalog)
		require.NoError(t, err)
		require.Equal(t, "confirmed", row.ProgressStatus)
	}
}
