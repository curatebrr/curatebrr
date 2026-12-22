// SPDX-License-Identifier: GPL-2.0-or-later

package store_test

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
	"github.com/curatebrr/curatebrr/internal/store/storetest"
)

func TestPlexGUIDObservations(t *testing.T) {
	db, err := storetest.Open(t.Context(), filepath.Join(t.TempDir(), "guids.db"))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	server, err := db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Playback: true}, Kind: "plex", URL: "http://plex.invalid", Libraries: []store.Library{{ID: "movies", Type: "movie"}}, SelectedLibraries: []string{"movies"}}, "token")
	require.NoError(t, err)
	at := time.Now()
	write := func(guids ...string) {
		t.Helper()
		seen := make([]store.PlexGUID, 0, len(guids))
		for _, guid := range guids {
			seen = append(seen, store.PlexGUID{LibraryID: "movies", Identity: "tmdb:603", GUID: guid})
		}
		require.NoError(t, db.RecordPlexGUIDs(t.Context(), server.ID, seen, at))
	}
	read := func(want string) {
		t.Helper()
		guid, err := db.PlexGUID(t.Context(), server.ID, "movies", "tmdb:603")
		require.NoError(t, err)
		require.Equal(t, want, guid)
	}
	read("")
	write("plex://movie/first", "plex://movie/first")
	read("plex://movie/first")
	write("ratingKey-123")
	read("plex://movie/first")
	write("plex://movie/fixed")
	read("plex://movie/fixed")
	write("plex://movie/a", "plex://movie/b", "plex://movie/a")
	read("")
	write("plex://movie/first")
	write("")
	read("")
	write("plex://movie/first")
	server, err = db.UpdateConnection(t.Context(), server, new("rotated-token"))
	require.NoError(t, err)
	read("plex://movie/first")
	server.URL = "http://replacement.invalid"
	server, err = db.UpdateConnection(t.Context(), server, nil)
	require.NoError(t, err)
	read("")
	write("plex://movie/first")
	require.NoError(t, db.DeleteConnection(t.Context(), server.ID))
	read("")
}
