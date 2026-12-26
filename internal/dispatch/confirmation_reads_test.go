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

func seasonFolders(t *testing.T, kind string) (*acceptanceFixture, string) {
	f := newAcceptanceFixture(t, kind, time.Hour)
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
	f, _ := seasonFolders(t, "plex")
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

func TestSiloConfirmationSharesTitle(t *testing.T) {
	f, _ := seasonFolders(t, "silo")
	f.files[0].Size++
	require.NoError(t, f.service.Pass(t.Context(), f.now))
	require.Equal(t, 1, f.reads)
	for _, row := range f.records(t) {
		require.Equal(t, store.ConfirmationConfirmed, row.State)
	}
}

func TestConfirmationTimeout(t *testing.T) {
	for _, kind := range []string{"plex", "silo"} {
		for _, tc := range []struct {
			name     string
			offline  bool
			failures int
		}{
			{"slow listing", false, 0}, {"server down", true, 1},
		} {
			t.Run(kind+"/"+tc.name, func(t *testing.T) {
				f, id := seasonFolders(t, kind)
				var reads, probes atomic.Int32
				transport := dispatchTransport(func(r *http.Request) (*http.Response, error) {
					if r.URL.Path == "/library/sections" || r.URL.Path == "/api/v2/system/identity" {
						probes.Add(1)
						if !tc.offline {
							if kind == "silo" {
								return recoveryResponse(http.StatusOK, `{"server_id":"test"}`), nil
							}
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
}

func TestFileConfirmationSharesOnlyCatalogPages(t *testing.T) {
	for _, kind := range []string{"jellyfin", "emby"} {
		for _, mode := range []string{"success", "slow listing", "server down", "denied"} {
			t.Run(kind+"/"+mode, func(t *testing.T) {
				f := newFileFixture(t, kind)
				ctx := t.Context()
				var views, pages, identities, details int
				confirming := false
				tr := dispatchTransport(func(r *http.Request) (*http.Response, error) {
					f.mu.Lock()
					defer f.mu.Unlock()
					if confirming {
						switch {
						case r.URL.Path == "/System/Info":
							identities++
							if mode == "server down" {
								return nil, context.DeadlineExceeded
							}
						case strings.HasSuffix(r.URL.Path, "Views"):
							views++
							if mode == "denied" && views == 2 {
								return recoveryResponse(http.StatusForbidden, ""), nil
							}
						case strings.HasSuffix(r.URL.Path, "/Items"):
							pages++
							if mode == "slow listing" {
								return nil, context.DeadlineExceeded
							}
						case strings.Contains(r.URL.Path, "/Items/"):
							details++
						}
					}
					return f.remote(r)
				})
				f.service = newRecoveryService(f.acceptanceFixture, f.db, tr)
				for id := int64(1); id <= 2; id++ {
					title := f.title()
					title.ID = id
					title.Path = fmt.Sprintf("/arr/Movies/Title %d", id)
					title.Key = title.Path
					title.ExternalID = fmt.Sprintf("tmdb:%d", id)
					title.Files[0].Path = title.Path + "/movie.mkv"
					f.files = append(f.files, store.ArrFile{Path: fmt.Sprintf("/media/Movies/Title %d/movie.mkv", id), Size: 123})
					f.imported(t, id, title, 0)
				}
				f.dispatch(t)
				require.Len(t, f.records(t), 2)
				confirming = true
				f.now = f.now.Add(time.Hour)
				err := f.service.Pass(ctx, f.now)
				if mode == "success" {
					require.NoError(t, err)
				} else {
					require.Error(t, err)
				}
				h, err := f.db.ServerHealth(ctx, f.server.ID)
				require.NoError(t, err)
				require.False(t, h.Unhealthy)
				pending, err := f.db.PendingConfirmations(ctx)
				require.NoError(t, err)
				if mode == "server down" {
					require.Equal(t, 1, h.Failures)
					require.Equal(t, 3, identities)
					require.Len(t, pending, 2)
					monitor := health.New(f.db, "", zerolog.Nop(), tr)
					for range 2 {
						require.Error(t, monitor.Check(ctx))
					}
					h, err = f.db.ServerHealth(ctx, f.server.ID)
					require.NoError(t, err)
					require.True(t, h.Unhealthy)
					return
				}
				require.Zero(t, h.Failures)
				require.Equal(t, 2, views)
				require.Equal(t, 1, pages)
				switch mode {
				case "slow listing":
					require.Equal(t, 3, identities)
					require.Len(t, pending, 2)
				case "denied":
					require.Equal(t, 2, identities)
					require.Len(t, pending, 1)
					require.Equal(t, 1, details)
				case "success":
					require.Equal(t, 2, identities)
					require.Equal(t, 2, details)
					require.Empty(t, pending)
					for _, row := range f.records(t) {
						require.Equal(t, store.ConfirmationConfirmed, row.State)
					}
				}
				require.Len(t, f.writes, 2)
			})
		}
	}
}

func TestEmbyPausedReachabilityDoesNotOpenOutage(t *testing.T) {
	f := newFileFixture(t, "emby")
	ctx := t.Context()
	rt, err := f.db.Runtime(ctx)
	require.NoError(t, err)
	require.NoError(t, f.db.SaveServerHealth(ctx, f.server, store.ServerHealth{Failures: 2}))
	var calls []string
	s := health.New(f.db, "", zerolog.Nop(), dispatchTransport(func(r *http.Request) (*http.Response, error) {
		calls = append(calls, r.URL.Path)
		settings, err := f.db.GroupSettings(ctx)
		require.NoError(t, err)
		settings.Settings.Groups[groups.Refreshes].Options[groups.Retries] = false
		require.NoError(t, f.db.SaveGroupSettings(ctx, settings, settings.Settings))
		return f.remote(r)
	}))
	checkErr := s.CheckReachability(rt.PinRefresh(ctx), f.server)
	h, err := f.db.ServerHealth(ctx, f.server.ID)
	require.NoError(t, err)
	require.Equal(t, []string{"/System/Info"}, calls)
	require.ErrorIs(t, checkErr, store.ErrPaused)
	require.Equal(t, 2, h.Failures)
	require.False(t, h.Unhealthy)
	require.Empty(t, h.OutageID)
}
