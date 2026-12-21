// SPDX-License-Identifier: GPL-2.0-or-later

package e2e_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
)

func TestSourceFixture(t *testing.T) {
	dir := os.Getenv("CURATEBRR_SOURCE_FIXTURE")
	if dir == "" {
		t.Skip("requires the isolated verify-curatebrr seed")
	}
	ctx := t.Context()
	db, err := store.Open(ctx, filepath.Join(dir, "curatebrr.db"))
	require.NoError(t, err)
	defer func() { require.NoError(t, db.Close()) }()
	snap, err := db.GroupSettings(ctx, groups.Providers{TMDB: true, Fanart: true})
	require.NoError(t, err)
	next := snap.Settings
	next.Groups[groups.Requests].Options[groups.Availability] = false
	for source := range next.Sources {
		next.Sources[source] = false
	}
	mode := os.Getenv("CURATEBRR_SOURCE_MODE")
	switch mode {
	case "off":
	case "direct":
		next.Groups[groups.Requests].Options[groups.Discover] = false
		playback := next.Groups[groups.Playback]
		playback.Enabled = false
		next.Groups[groups.Playback] = playback
	case "tmdbApi", "tmdbImages", "tvdbImages", "fanart", "coverArtArchive", "musicBrainz", "remotePosters":
		next.Sources[groups.Source(mode)] = true
	default:
		t.Fatal("unknown source selection")
	}
	require.NoError(t, db.SaveGroupSettings(ctx, snap, next))
}
