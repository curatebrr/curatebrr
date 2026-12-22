// SPDX-License-Identifier: GPL-2.0-or-later

package storetest

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
)

// Open completes the chooser on first use. Reopening preserves saved settings and pauses.
func Open(ctx context.Context, path string, options ...store.Option) (*store.Store, error) {
	providers := groups.Providers{Anchor: true, TMDB: true, Fanart: true}
	db, err := store.Open(ctx, path, append([]store.Option{store.WithGroupActivation(providers)}, options...)...)
	if err != nil || !db.FreshSchema() {
		return db, err
	}
	snap, err := db.GroupSettings(ctx, providers)
	if err == nil {
		err = db.SaveGroupSettings(ctx, snap, groups.Existing(providers))
	}
	if err != nil {
		return nil, errors.Join(err, db.Close())
	}
	return db, nil
}

// RefreshTarget pairs an Arr source with a selected Plex library.
func RefreshTarget(t testing.TB, db *store.Store) {
	t.Helper()
	_, err := db.CreateConnection(t.Context(), store.Connection{Kind: "plex", URL: "http://plex.invalid", Uses: &groups.Uses{Refreshes: true}, Libraries: []store.Library{{ID: "music", Type: "artist", Paths: []string{"/Music"}}}, SelectedLibraries: []string{"music"}}, "fixture")
	require.NoError(t, err)
}

// BeforeHistory places connection setup before the fixture's recorded imports.
func BeforeHistory() store.Option {
	return store.WithClock(func() time.Time { return time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC) })
}
