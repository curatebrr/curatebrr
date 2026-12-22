// SPDX-License-Identifier: GPL-2.0-or-later

package store

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/groups"
)

func TestObservationLinksAreScopedToProviderAndInstallation(t *testing.T) {
	ctx := t.Context()
	db, err := openTestStore(ctx, filepath.Join(t.TempDir(), "profiles.db"))
	require.NoError(t, err)
	defer func() { require.NoError(t, db.Close()) }()
	owner, err := db.CreateOwner(ctx, "owner", "Casey", "hash")
	require.NoError(t, err)
	server, other, profile := strings.Repeat("a", 32), strings.Repeat("b", 32), strings.Repeat("c", 32)
	now := time.Now().UTC().Format(WatchTimeFormat)
	connections := map[string]Connection{}
	for _, c := range []struct{ kind, name, server string }{
		{"jellyfin", "Jellyfin", server},
		{"emby", "Emby", server},
		{"jellyfin", "Other", other},
	} {
		connection, err := db.CreateConnection(ctx, Connection{Uses: &groups.Uses{Playback: true}, Libraries: []Library{{ID: "library"}}, SelectedLibraries: []string{"library"}, Kind: c.kind, Name: c.name, URL: "https://example.invalid/" + c.name}, "fixture")
		require.NoError(t, err)
		connections[connection.ID] = connection
		require.NoError(t, db.EnableProfileProvider(ctx, connection, c.server, c.name, false))
	}
	providers, err := db.ProfileProviders(ctx)
	require.NoError(t, err)
	require.Len(t, providers, 3)
	var later ProfileProvider
	for _, p := range providers {
		if p.ServerID == other {
			later = p
		} else {
			require.NoError(t, db.LinkProfile(ctx, owner, p, profile, "Pat"))
		}
		obs := Observation{Device: "tv"}
		obs.Viewer = Viewer{NativeID: profile, Name: "Pat"}
		obs.Play = Play{
			ServerKind: p.Kind, ServerID: p.ServerID, NativeID: "one", Source: p.Kind,
			NativeItemID: new("item"), LibraryID: new("library"), StartedAt: now, EndedAt: now,
			Completed: new(true), TMDBID: new(int64(42)),
		}
		require.NoError(t, db.RecordObservations(ctx, connections[p.ConnectionID], p.ServerID, profile, []Observation{obs}, nil))
	}
	jellyfin := ViewerKey{ServerKind: "jellyfin", ServerID: server, NativeID: profile}
	emby := ViewerKey{ServerKind: "emby", ServerID: server, NativeID: profile}
	third := ViewerKey{ServerKind: "jellyfin", ServerID: other, NativeID: profile}
	check := func(keys ...ViewerKey) {
		t.Helper()
		people, err := db.People(ctx)
		require.NoError(t, err)
		require.Len(t, people, 1)
		require.Len(t, people[0].Viewers, len(keys))
		plays, err := db.FilteredPlays(ctx, PlayFilter{PersonID: people[0].ID}, 5, nil)
		require.NoError(t, err)
		want := make([]int64, 0, len(keys))
		got := make([]int64, 0, len(plays))
		for _, key := range []ViewerKey{jellyfin, emby, third} {
			viewer, err := db.ResolveStreamViewer(ctx, key)
			require.NoError(t, err)
			require.NotNil(t, viewer.ID)
			if !slices.Contains(keys, key) {
				require.Empty(t, viewer.Username)
				continue
			}
			require.Equal(t, "Casey", viewer.Username)
			want = append(want, *viewer.ID)
		}
		for _, p := range plays {
			got = append(got, p.ViewerID)
		}
		require.ElementsMatch(t, want, got)
		summary, err := db.MovieRequestWatch(ctx, 42)
		require.NoError(t, err)
		require.NotNil(t, summary)
		require.Equal(t, 3, summary.Viewers, "RequestWatch counts distinct native viewers")
		stats, err := db.WatchStats(ctx, StatsQuery{Period: "all", Show: "plays", Location: time.UTC})
		require.NoError(t, err)
		require.Len(t, stats.TopViewers, 1+len(providers)-len(keys), "stats count a linked person once")
		all, err := db.Plays(ctx, 5, nil)
		require.NoError(t, err)
		require.Len(t, all, 3)
		for _, play := range all {
			name := "Pat"
			if slices.Contains(want, play.ViewerID) {
				name = "Casey"
			}
			require.Equal(t, name, play.ViewerName)
		}
		require.Equal(t, all[0].ViewerName, summary.ViewerName)
	}
	check(jellyfin, emby)
	require.NoError(t, db.LinkProfile(ctx, owner, later, profile, "Pat"))
	check(jellyfin, emby, third)
	links, err := db.ProfileLinks(ctx, owner.ID)
	require.NoError(t, err)
	require.Len(t, links, 3)
	for _, link := range links {
		if link.ServerID == other {
			require.NoError(t, db.UnlinkProfile(ctx, owner, link.ID))
		}
	}
	check(jellyfin, emby)
}
