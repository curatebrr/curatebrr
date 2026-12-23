// SPDX-License-Identifier: GPL-2.0-or-later

package shutdown_test

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/store"
)

func TestShutdownFixture(t *testing.T) {
	dir := os.Getenv("CURATEBRR_SHUTDOWN_FIXTURE")
	if dir == "" {
		t.Skip("run through the shutdown journey")
	}
	ctx := t.Context()
	db, err := store.Open(ctx, filepath.Join(dir, "curatebrr.db"))
	require.NoError(t, err)
	defer func() { require.NoError(t, db.Close()) }()

	const retry = "/server/library/TV Shows/Andor/Season 01"
	rows, err := db.PendingConfirmations(ctx)
	require.NoError(t, err)
	for _, row := range rows {
		if row.Folder == retry {
			next := row
			next.State, next.RetryAt = store.ConfirmationRetry, time.Now().UTC()
			ok, err := db.AdvanceConfirmation(ctx, row, next)
			require.NoError(t, err)
			require.True(t, ok)
			return
		}
	}
	t.Fatal("missing seeded Andor confirmation")
}
