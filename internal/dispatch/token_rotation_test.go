// SPDX-License-Identifier: GPL-2.0-or-later

package dispatch_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/store"
)

func TestTokenRotationDuringRefreshOrReadCannotCommit(t *testing.T) {
	for _, kind := range []string{"plex", "silo"} {
		for _, read := range []bool{false, true} {
			t.Run(kind+map[bool]string{false: "/refresh", true: "/read"}[read], func(t *testing.T) {
				f := newAcceptanceFixture(t, kind, time.Hour)
				f.save(t, 1, "downloadFolderImported", f.title(), map[string]any{"data": map[string]string{"importedPath": f.title().Files[0].Path}})
				all, err := f.db.Connections(t.Context())
				require.NoError(t, err)
				var server store.Connection
				for _, c := range all {
					if c.Kind == kind {
						server = c
					}
				}
				rotate := func() { _, err := f.db.UpdateConnection(t.Context(), server, new("rotated")); require.NoError(t, err) }
				if !read {
					f.beforeRefresh = rotate
					require.ErrorIs(t, f.service.Dispatch(t.Context(), f.now.Add(2*time.Minute)), store.ErrConnectionChanged)
					rows, err := f.db.RefreshConfirmations(t.Context())
					require.NoError(t, err)
					require.Empty(t, rows)
					pending, err := f.db.PendingRefreshes(t.Context())
					require.NoError(t, err)
					require.NotEmpty(t, pending)
					return
				}
				f.dispatch(t)
				f.files = []store.ArrFile{{Path: "/media/Movies/Old {tmdb-7}/movie.mkv", Size: 123}}
				f.beforeRead = rotate
				require.ErrorIs(t, f.service.Pass(t.Context(), f.now.Add(time.Hour)), store.ErrConnectionChanged)
				require.Equal(t, store.ConfirmationPending, f.records(t)[0].State)
				f.beforeRead = nil
				require.NoError(t, f.service.Pass(t.Context(), f.now.Add(time.Hour)))
				require.Equal(t, store.ConfirmationConfirmed, f.records(t)[0].State)
			})
		}
	}
}

func TestTokenRotationRejectedRefreshRemainsQueued(t *testing.T) {
	f := newDispatchFixture(t, nil)
	f.importEpisode(t, 1, "/arr/library/TV/Show/Season 01/first.mkv")
	all, err := f.db.Connections(t.Context())
	require.NoError(t, err)
	var server store.Connection
	for _, c := range all {
		if c.Kind == "silo" {
			server = c
		}
	}
	service := newDispatcher(t, f.db, 2*time.Minute, zerolog.Nop(), dispatchTransport(func(*http.Request) (*http.Response, error) {
		_, err := f.db.UpdateConnection(t.Context(), server, new("rotated"))
		require.NoError(t, err)
		return &http.Response{StatusCode: http.StatusForbidden, Body: http.NoBody}, nil
	}))
	require.ErrorIs(t, service.Dispatch(t.Context(), f.now.Add(2*time.Minute)), store.ErrConnectionChanged)
	pending, err := f.db.PendingRefreshes(t.Context())
	require.NoError(t, err)
	require.NotEmpty(t, pending, "a response under the old credential cannot consume pending work")
}
