// SPDX-License-Identifier: GPL-2.0-or-later

package store

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/groups"
)

func TestConnectionSaveReturnsItsOwnCommit(t *testing.T) {
	ctx := t.Context()
	db, err := openTestStore(ctx, filepath.Join(t.TempDir(), "connections.db"))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	c, err := db.CreateConnection(ctx, Connection{Uses: &groups.Uses{Requests: true, Playback: true, Refreshes: true}, Kind: "jellyfin", URL: "http://example.invalid"}, "initial")
	require.NoError(t, err)
	type result struct {
		saved Connection
		err   error
	}
	save := func(name string) <-chan result {
		done := make(chan result, 1)
		go func() {
			change := c
			change.Name = name
			saved, err := db.UpdateConnection(ctx, change, &name)
			done <- result{saved, err}
		}()
		return done
	}
	commits := func() []<-chan result {
		db.uiMu.Lock()
		defer db.uiMu.Unlock()
		saves := make([]<-chan result, 0, 2)
		for _, name := range []string{"first", "second"} {
			saves = append(saves, save(name))
			require.Eventually(t, func() bool {
				current, err := db.Connection(ctx, c.ID)
				return err == nil && current.Name == name
			}, time.Second, time.Millisecond)
		}
		return saves
	}()
	for i, name := range []string{"first", "second"} {
		got := <-commits[i]
		require.NoError(t, got.err)
		require.Equal(t, name, got.saved.Name)
	}
}
