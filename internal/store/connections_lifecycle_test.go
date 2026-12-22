// SPDX-License-Identifier: GPL-2.0-or-later

package store

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/groups"
)

func TestDeletingMediaServerDropsOwnedLibrariesAndPreservesOtherServer(t *testing.T) {
	db, err := openTestStore(t.Context(), filepath.Join(t.TempDir(), "connections.db"))
	require.NoError(t, err)
	defer func() { require.NoError(t, db.Close()) }()
	at := time.Date(2026, 11, 5, 12, 0, 0, 0, time.UTC)
	files := []LibraryFile{{LibraryID: "shared-id", Path: "/media/movies/One/one.mkv", Size: 1}}
	_, err = db.CreateConnection(t.Context(), Connection{Kind: "radarr", Uses: &groups.Uses{Refreshes: true}}, "key")
	require.NoError(t, err)
	servers := make([]Connection, 0, 2)
	for _, kind := range []string{"silo", "plex"} {
		c, err := db.CreateConnection(t.Context(), Connection{Uses: &groups.Uses{Refreshes: true}, Kind: kind,
			Libraries: []Library{{ID: "shared-id", Name: "Movies", Paths: []string{"/media/movies"}}}, SelectedLibraries: []string{"shared-id"}}, "token")
		require.NoError(t, err)
		require.NoError(t, db.SaveLibraryCompare(t.Context(), c, nil, files, nil, true, at, at.Format(time.DateOnly), nil, ""))
		servers = append(servers, c)
	}
	// Exercise a fresh physical connection, where foreign keys must still apply.
	db.db.SetMaxIdleConns(0)
	require.NoError(t, db.DeleteConnection(t.Context(), servers[0].ID))
	gone, err := db.LibraryFiles(t.Context(), servers[0].ID)
	require.NoError(t, err)
	require.Empty(t, gone, "deleted media server must leave no library state")
	other, err := db.Connection(t.Context(), servers[1].ID)
	require.NoError(t, err)
	require.Equal(t, servers[1], other)
	kept, err := db.LibraryFiles(t.Context(), servers[1].ID)
	require.NoError(t, err)
	require.Len(t, kept, 1)
	require.ErrorIs(t, db.DeleteConnection(t.Context(), servers[0].ID), ErrConnectionNotFound)
}

func TestConnectionWithCredentialReadsOneCommittedVersion(t *testing.T) {
	db, err := openTestStore(t.Context(), filepath.Join(t.TempDir(), "connections.db"))
	require.NoError(t, err)
	defer func() { require.NoError(t, db.Close()) }()
	c, err := db.CreateConnection(t.Context(), Connection{Uses: &groups.Uses{Requests: true, Refreshes: true}, Kind: "radarr", URL: "http://old.invalid"}, "old-token")
	require.NoError(t, err)
	results := make(chan error, 2)
	start := make(chan struct{})
	go func() {
		<-start
		for i := range 100 {
			credential := "old-token"
			c.URL = "http://old.invalid"
			if i%2 == 0 {
				c.URL = "http://new.invalid"
				credential = "new-token"
			}
			if _, err := db.UpdateConnection(t.Context(), c, &credential); err != nil {
				results <- err
				return
			}
		}
		results <- nil
	}()
	go func(id string) {
		<-start
		for range 100 {
			read, credential, err := db.ConnectionWithCredential(t.Context(), id)
			if err != nil {
				results <- err
				return
			}
			if (read.URL == "http://old.invalid" && credential != "old-token") || (read.URL == "http://new.invalid" && credential != "new-token") {
				results <- errors.New("connection endpoint and credential came from different versions")
				return
			}
		}
		results <- nil
	}(c.ID)
	close(start)
	require.NoError(t, <-results)
	require.NoError(t, <-results)
}

func TestMissingKeyDoesNotReplaceSavedConnectionCredentials(t *testing.T) {
	path := filepath.Join(t.TempDir(), "connections.db")
	db, err := openTestStore(t.Context(), path)
	require.NoError(t, err)
	saved, err := db.CreateConnection(t.Context(), Connection{Uses: &groups.Uses{Requests: true, Playback: true, Refreshes: true}, Kind: "plex"}, "saved-token")
	require.NoError(t, err)
	require.NoError(t, db.Close())
	info, err := os.Stat(path + ".key")
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o600), info.Mode().Perm())
	require.NoError(t, os.Rename(path+".key", path+".original-key"))
	_, err = openTestStore(t.Context(), path)
	require.Error(t, err)
	_, err = os.Stat(path + ".key")
	require.ErrorIs(t, err, os.ErrNotExist)
	require.NoError(t, os.Rename(path+".original-key", path+".key"))
	db, err = openTestStore(t.Context(), path)
	require.NoError(t, err)
	defer func() { require.NoError(t, db.Close()) }()
	_, credential, err := db.ConnectionWithCredential(t.Context(), saved.ID)
	require.NoError(t, err)
	require.Equal(t, "saved-token", credential)
}

func TestReplacingArrClearsSavedRequestDefaults(t *testing.T) {
	db, err := openTestStore(t.Context(), filepath.Join(t.TempDir(), "connections.db"))
	require.NoError(t, err)
	defer func() { require.NoError(t, db.Close()) }()
	c, err := db.CreateConnection(t.Context(), Connection{Uses: &groups.Uses{Requests: true, Refreshes: true}, Kind: "sonarr", Name: "Sonarr", URL: "http://old.invalid"}, "token")
	require.NoError(t, err)
	saved := RequestDefaults{RequestTarget: RequestTarget{QualityProfileID: 4, RootFolderPath: "/tv"}, Anime: &RequestTarget{QualityProfileID: 7}}
	require.NoError(t, db.SaveSeriesDefaults(t.Context(), c.ID, saved))

	c.Name = "Renamed"
	_, err = db.UpdateConnection(t.Context(), c, nil)
	require.NoError(t, err)
	kept, err := db.SeriesDefaults(t.Context(), c.ID)
	require.NoError(t, err)
	require.Equal(t, saved, kept, "a rename keeps the same arr and its defaults")

	c.URL = "http://new.invalid"
	_, err = db.UpdateConnection(t.Context(), c, nil)
	require.NoError(t, err)
	cleared, err := db.SeriesDefaults(t.Context(), c.ID)
	require.NoError(t, err)
	require.Equal(t, RequestDefaults{}, cleared, "a new URL is a replaced arr whose profiles and folders differ")
}
