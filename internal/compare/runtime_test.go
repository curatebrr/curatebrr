// SPDX-License-Identifier: GPL-2.0-or-later

package compare

import (
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
)

func TestReportOnlyReconcilesWithoutSchedulingOrNotifying(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		f := newCompareFixture(t, []store.ArrTitle{otherMovie}, nil, map[string][]string{"movies": {"other"}}, map[string]store.ArrFile{"other": otherFile})
		settings, err := f.db.GroupSettings(ctx)
		require.NoError(t, err)
		opts := settings.Settings.Groups[groups.Refreshes].Options
		opts[groups.ReportOnly] = true
		opts[groups.Discord] = false
		opts[groups.Mapping] = true
		settings.Settings.Connections[f.sonarr.ID] = groups.Uses{Requests: true}
		require.NoError(t, f.db.SaveGroupSettings(ctx, settings, settings.Settings))
		service := f.service()
		require.NoError(t, service.Tick(ctx))
		require.Empty(t, f.summaries)
		unsent, err := f.db.PendingCompareSummaries(ctx, "new-destination")
		require.NoError(t, err)
		require.Empty(t, unsent)
		previous, err := f.db.LibraryCompare(ctx, f.server.ID)
		require.NoError(t, err)
		require.NotNil(t, previous)
		require.NotContains(t, previous.Sources, f.sonarr.ID)
		f.now = f.now.Add(24 * time.Hour)
		f.movies = append(f.movies, compareMovie(1, "/arr/Movies/Missing", "missing.mkv", 123))
		require.NoError(t, service.Tick(ctx))
		rows, err := f.db.RefreshConfirmations(ctx)
		require.NoError(t, err)
		require.Len(t, rows, 1)
		require.Equal(t, store.ConfirmationMismatch, rows[0].State)
		pending, err := f.db.PendingRefreshes(ctx)
		require.NoError(t, err)
		require.Empty(t, pending)
		held, err := f.db.HeldRefreshes(ctx)
		require.NoError(t, err)
		require.Empty(t, held)
		settings, err = f.db.GroupSettings(ctx)
		require.NoError(t, err)
		settings.Settings.Groups[groups.Refreshes].Options[groups.Comparison] = false
		require.NoError(t, f.db.SaveGroupSettings(ctx, settings, settings.Settings))
		before := f.gets
		f.now = f.now.Add(24 * time.Hour)
		require.NoError(t, service.Tick(ctx))
		require.NoError(t, service.Server(ctx, f.server.ID))
		require.Equal(t, before, f.gets)
	})
}
