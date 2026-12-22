// SPDX-License-Identifier: GPL-2.0-or-later

package dispatch_test

import (
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/dispatch"
	"github.com/curatebrr/curatebrr/internal/requests"

	"github.com/curatebrr/curatebrr/internal/store"
)

func albumDailyCheck(t *testing.T, f *albumFixture, at, want time.Time) store.AlbumCheck {
	t.Helper()
	for pass := range 3 {
		next, err := f.service.CheckAlbums(t.Context(), at)
		require.NoError(t, err)
		checks, err := f.db.AlbumChecks(t.Context())
		require.NoError(t, err)
		require.Len(t, checks, 1, "a readable miss remains owed")
		require.Equal(t, pass+1, checks[0].Reads)
		if pass < 2 {
			require.Equal(t, at.Add(time.Hour), next)
		} else {
			require.Equal(t, want, next)
		}
		at = next
	}
	return albumCheck(t, f)
}

func TestAlbumDailyReadConfirmsAfterThreeMisses(t *testing.T) {
	for _, zone := range []string{"UTC", "America/New_York"} {
		t.Run(zone, func(t *testing.T) {
			location, err := time.LoadLocation(zone)
			require.NoError(t, err)
			for _, present := range []bool{false, true} {
				t.Run(map[bool]string{false: "missing", true: "partial"}[present], func(t *testing.T) {
					f := newAlbumFixture(t, present, 1, store.WithLocation(location))
					year, month, day := f.now.UTC().Date()
					at := time.Date(year, month, day+1, 6, 0, 0, 0, time.UTC)
					boundary := time.Date(year, month, day+2, 5, 0, 0, 0, time.UTC)
					if zone == "America/New_York" {
						boundary = time.Date(year, month, day+1, 5, 0, 0, 0, location).UTC()
					}
					check := albumDailyCheck(t, f, at, boundary.Add(time.Nanosecond))
					before := len(f.plex.seen())
					next, err := f.service.CheckAlbums(t.Context(), boundary)
					require.NoError(t, err)
					require.Equal(t, check.DueAt, next)
					require.Len(t, f.plex.seen(), before, "no read before the daily boundary has passed")
					f.plex.mu.Lock()
					f.plex.present = true
					f.plex.tracks = 2
					f.plex.mu.Unlock()
					readAt := check.DueAt.Add(7 * time.Minute)
					next, err = f.service.CheckAlbums(t.Context(), readAt)
					require.NoError(t, err)
					require.True(t, next.IsZero())
					rows := f.confirmations(t)
					require.Len(t, rows, 1)
					require.Equal(t, readAt, rows[0].ConfirmedAt)
					require.Equal(t, 2, len(f.plex.seen())-before, "each daily attempt keeps its catalog budget")
					require.EqualValues(t, 1, f.lidarr.Load())
				})
			}
		})
	}
}

func TestReplacementImportRetiresDailyAlbumCheck(t *testing.T) {
	f := newAlbumFixture(t, false, 2, store.WithLocation(time.UTC))
	year, month, day := f.now.UTC().Date()
	at := time.Date(year, month, day+1, 6, 0, 0, 0, time.UTC)
	old := albumDailyCheck(t, f, at, time.Date(year, month, day+2, 5, 0, 0, 1, time.UTC))
	source, _, err := f.db.ConnectionWithCredential(t.Context(), old.ConnectionID)
	require.NoError(t, err)
	importedAt := at.Add(3 * time.Hour)
	payload := []byte(`{"album":{"mbId":"` + importedGroup + `","title":"Album"},"artist":{"name":"Artist"}}`)
	require.NoError(t, f.db.SaveLidarrWebhook(t.Context(), source, store.ArrEvent{Type: "Download", Date: importedAt, Payload: payload}, []string{old.Folder}))
	checks, err := f.db.AlbumChecks(t.Context())
	require.NoError(t, err)
	require.Empty(t, checks, "the daily obligation belongs to the superseded import")
	server, _, err := f.db.ConnectionWithCredential(t.Context(), old.ServerID)
	require.NoError(t, err)
	require.NoError(t, f.db.RecordAlbumRefreshSent(t.Context(), server, old.Folder, importedAt.Add(time.Minute), importedAt.Add(3*time.Minute)))
	fresh := albumCheck(t, f)
	require.NotEqual(t, old.ImportID, fresh.ImportID)
	require.Zero(t, fresh.Reads)
	require.NoError(t, f.db.ConfirmAlbum(t.Context(), old, old.DueAt, 2, 2, store.AlbumMatch{}))
	require.Empty(t, f.confirmations(t))
	require.Equal(t, fresh, albumCheck(t, f))
}

func TestUnreachableDailyAlbumReadRetriesHourly(t *testing.T) {
	f := newAlbumFixture(t, false, 2, store.WithLocation(time.UTC))
	year, month, day := f.now.UTC().Date()
	at := time.Date(year, month, day+1, 6, 0, 0, 0, time.UTC)
	check := albumDailyCheck(t, f, at, time.Date(year, month, day+2, 5, 0, 0, 1, time.UTC))
	service := reviewService(t, f, reviewTransport(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 503, Body: http.NoBody, Header: http.Header{}, Request: r}, nil
	}))
	next, err := service.CheckAlbums(t.Context(), check.DueAt)
	require.Error(t, err)
	require.Equal(t, check.DueAt.Add(time.Hour), next)
	check = albumCheck(t, f)
	require.Equal(t, 3, check.Reads)
	require.Equal(t, next, check.DueAt)

	readableAt := next
	next, err = f.service.CheckAlbums(t.Context(), readableAt)
	require.NoError(t, err)
	require.Equal(t, time.Date(year, month, day+3, 5, 0, 0, 1, time.UTC), next)
	require.Equal(t, 3, albumCheck(t, f).Reads)
}

func TestUnreachableDailyLidarrReadAndGateRetryHourly(t *testing.T) {
	for _, blocked := range []string{"lidarr", "gate"} {
		t.Run(blocked, func(t *testing.T) {
			f := newAlbumFixture(t, false, 2, store.WithLocation(time.UTC))
			check := albumCheck(t, f)
			due := time.Date(2026, 12, 2, 5, 0, 0, 1, time.UTC)
			require.NoError(t, f.db.DeferAlbumCheck(t.Context(), check, due, store.AlbumScope{}, 3))
			service := reviewService(t, f, reviewTransport(func(r *http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: 503, Body: http.NoBody, Header: http.Header{}, Request: r}, nil
			}))
			if blocked == "gate" {
				anchor := filepath.Join(t.TempDir(), "mounted.bin")
				require.NoError(t, os.WriteFile(anchor, nil, 0600))
				service = dispatch.New(f.db, 2*time.Minute, zerolog.Nop(), nil, dispatch.WithAnchorPath(anchor), dispatch.WithAvailability(noPathGate{available: false}), dispatch.WithAlbumReader(requests.NewMusicLookup(f.db, zerolog.Nop(), nil, time.Now)))
			}
			next, err := service.CheckAlbums(t.Context(), due)
			if blocked == "lidarr" {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
			require.Equal(t, due.Add(time.Hour), next)
			got := albumCheck(t, f)
			require.Equal(t, 3, got.Reads)
			require.Equal(t, next, got.DueAt)
		})
	}
}
