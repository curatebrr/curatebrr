// SPDX-License-Identifier: GPL-2.0-or-later

package store

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/groups"
)

func TestCatalogIdentityUpgradeAndRemoval(t *testing.T) {
	ctx := t.Context()
	name := filepath.Join(t.TempDir(), "catalog.db")
	db, err := openTestStore(ctx, name)
	require.NoError(t, err)
	server, err := db.CreateConnection(ctx, Connection{Kind: "plex", Name: "Cinema", URL: "http://plex.invalid", Uses: &groups.Uses{Refreshes: true, Requests: true},
		Libraries: []Library{{ID: "one", Paths: []string{"/media"}}, {ID: "two", Paths: []string{"/media"}}, {ID: "tv", Paths: []string{"/tv"}}}, SelectedLibraries: []string{"one", "two", "tv"}}, "fixture")
	require.NoError(t, err)
	_, err = db.CreateConnection(ctx, Connection{Kind: "radarr", URL: "http://radarr.invalid", Uses: &groups.Uses{Refreshes: true}}, "fixture")
	require.NoError(t, err)
	files := []LibraryFile{
		{LibraryID: "one", Path: "/media/./Moon.mkv", Size: 42, Identities: []string{"tmdb:1", "imdb:tt1", "tmdb:1"}},
		{LibraryID: "one", Path: "/media/Moon2.mkv", Size: 41, Identities: []string{"tmdb:1"}},
		{LibraryID: "two", Path: "/media/Moon.mkv", Size: 0, Identities: []string{"tmdb:1"}},
		{LibraryID: "tv", Path: "/tv/Episode.mkv", Series: true, Identities: []string{"tmdb:1"}},
		{LibraryID: "one", Path: "/media/Nil.mkv"},
		{LibraryID: "one", Path: "/media/Empty.mkv", Identities: []string{}},
	}
	at := time.Now().UTC()
	require.NoError(t, db.SaveLibraryCompare(ctx, server, nil, files, nil, true, at, "", nil, ""))
	before, err := db.LibraryFiles(ctx, server.ID)
	require.NoError(t, err)
	_, err = db.db.ExecContext(ctx, `DROP TABLE library_file_identities;
 DELETE FROM schema_migrations WHERE version=55;
 CREATE TRIGGER interrupt_upgrade BEFORE INSERT ON schema_migrations WHEN NEW.version=55
 BEGIN SELECT RAISE(ABORT,'interrupted'); END;`)
	require.NoError(t, err)
	require.ErrorContains(t, db.migrate(ctx, migrations), "interrupted")
	require.Empty(t, tableRows(t, db, "SELECT version FROM schema_migrations WHERE version=55"))
	require.Empty(t, tableRows(t, db, "SELECT name FROM sqlite_master WHERE name='library_file_identities'"))
	_, err = db.db.ExecContext(ctx, "DROP TRIGGER interrupt_upgrade")
	require.NoError(t, err)
	require.NoError(t, db.Close())

	db, err = openTestStore(ctx, name)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	after, err := db.LibraryFiles(ctx, server.ID)
	require.NoError(t, err)
	require.Equal(t, before, after)
	_, err = db.db.ExecContext(ctx, "ANALYZE")
	require.NoError(t, err)
	for _, n := range []int{1, 400} {
		query := strings.ReplaceAll(catalogSizeQuery(n), "?", "'key'")
		plan := tableRows(t, db, "EXPLAIN QUERY PLAN "+query)
		require.Contains(t, plan, "(server_id=? AND library_id=? AND path=?)")
	}
	paths := []CatalogPath{{LibraryID: "one", Path: "/media/Moon.mkv"}, {LibraryID: "two", Path: "/media/Moon.mkv"}}
	for _, tc := range []struct {
		identity CatalogIdentity
		want     []string
	}{
		{CatalogIdentity{ExternalID: "tmdb:1"}, []string{"one", "two"}},
		{CatalogIdentity{ExternalID: "imdb:tt1"}, []string{"one"}},
		{CatalogIdentity{ExternalID: "tmdb:1", Series: true}, []string{"tv"}},
		{CatalogIdentity{ExternalID: "tmdb:10"}, nil},
	} {
		result, err := db.ReadRequestCatalog(ctx, server, paths, tc.identity)
		require.NoError(t, err)
		require.Equal(t, tc.want, result.Libraries)
		require.Equal(t, map[CatalogPath]int64{paths[0]: 42, paths[1]: 0}, result.Sizes)
	}
	server.SelectedLibraries = []string{"one"}
	server.Libraries = server.Libraries[:2]
	server, err = db.UpdateConnection(ctx, server, nil)
	require.NoError(t, err)
	var count int
	require.NoError(t, db.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM library_file_identities WHERE library_id IN ('two','tv')").Scan(&count))
	require.Zero(t, count)
	files[0].Identities = []string{"tmdb:2"}
	files[0].Size = 50
	require.NoError(t, db.SaveLibraryCompare(ctx, server, nil, files[:1], nil, true, at.Add(time.Hour), "", nil, ""))
	result, err := db.ReadRequestCatalog(ctx, server, paths, CatalogIdentity{ExternalID: "tmdb:1"})
	require.NoError(t, err)
	require.Empty(t, result.Libraries)
	require.Equal(t, map[CatalogPath]int64{paths[0]: 50}, result.Sizes)
	result, err = db.ReadRequestCatalog(ctx, server, nil, CatalogIdentity{ExternalID: "tmdb:2"})
	require.NoError(t, err)
	require.Equal(t, []string{"one"}, result.Libraries)
}
