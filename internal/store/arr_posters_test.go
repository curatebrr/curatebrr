// SPDX-License-Identifier: GPL-2.0-or-later

package store_test

import (
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
	"github.com/curatebrr/curatebrr/internal/store/storetest"
)

func TestTitlePosters(t *testing.T) {
	const arrival = "https://image.tmdb.org/t/p/w342/arrival.jpg"
	at := time.Date(2026, 12, 11, 6, 0, 0, 0, time.UTC)
	movie := func(id int64, poster string) store.ArrTitle {
		folder := "/media/Movies/" + strconv.FormatInt(id, 10)
		return store.ArrTitle{ID: id, Key: folder, Name: "Movie", Path: folder, ExternalID: "tmdb:" + strconv.FormatInt(id, 10), PosterURL: poster, Files: []store.ArrFile{}}
	}
	for _, tc := range []struct {
		name  string
		later []store.ArrTitle // saved by an incremental poll after the library read
		want  map[string]string
	}{
		{name: "the library read fills the poster", want: map[string]string{"tmdb:1": arrival}},
		{name: "a read without images keeps the poster", later: []store.ArrTitle{movie(1, "")}, want: map[string]string{"tmdb:1": arrival}},
		{name: "a newer poster replaces the old one", later: []store.ArrTitle{movie(1, "https://image.tmdb.org/t/p/w342/new.jpg")},
			want: map[string]string{"tmdb:1": "https://image.tmdb.org/t/p/w342/new.jpg"}},
		{name: "an unreadable title keeps its poster", later: []store.ArrTitle{{ID: 1, FilesUnavailable: true}}, want: map[string]string{"tmdb:1": arrival}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, err := storetest.Open(t.Context(), filepath.Join(t.TempDir(), "posters.db"))
			require.NoError(t, err)
			t.Cleanup(func() { require.NoError(t, db.Close()) })
			source, err := db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Requests: true, Refreshes: true}, Kind: "radarr", URL: "http://radarr"}, "arr-token")
			require.NoError(t, err)
			// Title 2 had no poster image in the arr, so it has no stored poster.
			require.NoError(t, db.SaveArrPoll(t.Context(), source, at, nil, []store.ArrTitle{movie(1, arrival), movie(2, "")}, true))
			if tc.later != nil {
				require.NoError(t, db.SaveArrPoll(t.Context(), source, at.Add(time.Minute), nil, tc.later, false))
			}
			got, err := db.TitlePosters(t.Context(), []string{"tmdb:1", "tmdb:2", "tvdb:9"})
			require.NoError(t, err)
			require.Equal(t, tc.want, got)
		})
	}
}

func TestTitlePostersWithoutIdentities(t *testing.T) {
	db, err := storetest.Open(t.Context(), filepath.Join(t.TempDir(), "posters.db"))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	got, err := db.TitlePosters(t.Context(), nil)
	require.NoError(t, err)
	require.Empty(t, got)
}
