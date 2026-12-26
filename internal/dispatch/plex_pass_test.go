// SPDX-License-Identifier: GPL-2.0-or-later

package dispatch_test

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/health"
	"github.com/curatebrr/curatebrr/internal/store"
)

func plexSeasonFolders(t *testing.T) (*acceptanceFixture, string) {
	f := newAcceptanceFixture(t, "plex", time.Hour)
	ctx := t.Context()
	var err error
	f.source, err = f.db.CreateConnection(ctx, store.Connection{Uses: &groups.Uses{Refreshes: true}, Kind: "sonarr", URL: "http://sonarr.invalid"}, "test")
	require.NoError(t, err)
	title := f.title()
	title.ExternalID = "tvdb:7"
	title.Files = nil
	for season := 1; season <= 6; season++ {
		for episode := 1; episode <= 10; episode++ {
			title.Files = append(title.Files, store.ArrFile{Path: fmt.Sprintf("%s/Season %02d/E%02d.mkv", title.Path, season, episode), Size: 123})
		}
	}
	for i := 0; i < 6; i++ {
		f.save(t, int64(i+1), "downloadFolderImported", title, map[string]any{"data": map[string]string{"importedPath": title.Files[i*10].Path}})
	}
	f.dispatch(t)
	rows := f.records(t)
	require.Len(t, rows, 6)
	for _, row := range rows {
		require.Len(t, row.Expected, 10)
	}
	for _, file := range title.Files {
		file.Path = strings.Replace(file.Path, "/arr/", "/media/", 1)
		f.files = append(f.files, file)
	}
	f.now = f.now.Add(time.Hour)
	return f, rows[0].ServerID
}

func TestPlexConfirmationSharesListingButChecksEachFolder(t *testing.T) {
	f, _ := plexSeasonFolders(t)
	f.files[0].Size++
	require.NoError(t, f.service.Pass(t.Context(), f.now))
	require.Equal(t, 1, f.reads)
	require.Equal(t, 7, f.refreshCount())
	for _, row := range f.records(t) {
		want := store.ConfirmationConfirmed
		if strings.HasSuffix(row.Folder, "Season 01") {
			want = store.ConfirmationRetry
		}
		require.Equal(t, want, row.State)
	}
	f.files[0].Size--
	f.now = f.now.Add(time.Hour)
	require.NoError(t, f.service.Pass(t.Context(), f.now))
	require.Equal(t, 2, f.reads)
	for _, row := range f.records(t) {
		require.Equal(t, store.ConfirmationConfirmed, row.State)
	}
}

func TestPlexConfirmationTimeout(t *testing.T) {
	for _, tc := range []struct {
		name     string
		offline  bool
		failures int
	}{
		{"slow listing", false, 0}, {"server down", true, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, id := plexSeasonFolders(t)
			var reads, probes atomic.Int32
			transport := dispatchTransport(func(r *http.Request) (*http.Response, error) {
				if r.URL.Path == "/library/sections" {
					probes.Add(1)
					if !tc.offline {
						return recoveryResponse(http.StatusOK, `{"MediaContainer":{"Directory":[]}}`), nil
					}
				} else {
					reads.Add(1)
				}
				return nil, context.DeadlineExceeded
			})
			ctx := t.Context()
			service := newRecoveryService(f, f.db, transport)
			require.Error(t, service.Pass(ctx, f.now))
			h, err := f.db.ServerHealth(ctx, id)
			require.NoError(t, err)
			require.False(t, h.Unhealthy)
			require.Empty(t, h.OutageID)
			require.Equal(t, tc.failures, h.Failures)
			require.EqualValues(t, 1, reads.Load())
			require.EqualValues(t, 1, probes.Load())
			pending, err := f.db.PendingConfirmations(ctx)
			require.NoError(t, err)
			require.Len(t, pending, 6)
			if tc.offline {
				monitor := health.New(f.db, f.anchor, zerolog.Nop(), transport)
				for range 2 {
					require.Error(t, monitor.Check(ctx))
				}
				h, err = f.db.ServerHealth(ctx, id)
				require.NoError(t, err)
				require.True(t, h.Unhealthy)
				require.NotEmpty(t, h.OutageID)
				require.EqualValues(t, 3, probes.Load())
			}
		})
	}
}
