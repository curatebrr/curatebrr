// SPDX-License-Identifier: GPL-2.0-or-later

package dispatch_test

import (
	"context"
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/dispatch"
	"github.com/curatebrr/curatebrr/internal/health"
	"github.com/curatebrr/curatebrr/internal/store"
)

// The token edit commits after refreshServer's post-HTTP check and before
// refreshFolder's CompleteRefresh. gate.RecordRefresh runs in that window.
type rotateBeforeCompletion struct {
	dispatch.Availability
	rotate func()
}

func (g rotateBeforeCompletion) RecordRefresh(ctx context.Context, c store.Connection, err error) error {
	g.rotate()
	return g.Availability.RecordRefresh(ctx, c, err)
}

func TestRotationAfterPostHTTPCheckRetainsPendingRefresh(t *testing.T) {
	db, source := runnerStore(t)
	all, err := db.Connections(t.Context())
	require.NoError(t, err)
	var server store.Connection
	for _, c := range all {
		if c.Kind == "silo" {
			server = c
		}
	}
	transport := dispatchTransport(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusUnauthorized, Body: http.NoBody}, nil
	})
	rotated := false
	gate := rotateBeforeCompletion{
		Availability: health.New(db, "/anchor", zerolog.Nop(), transport, health.WithStat(func(string) (os.FileInfo, error) { return nil, nil })),
		rotate: func() {
			if rotated {
				return
			}
			rotated = true
			_, err := db.UpdateConnection(t.Context(), server, new("rotated"))
			require.NoError(t, err)
		},
	}
	service := dispatch.New(db, time.Second, zerolog.Nop(), transport, dispatch.WithAvailability(gate))
	queueRunnerEpisode(t, db, source, 1)
	err = service.Dispatch(t.Context(), time.Now().Add(2*time.Second))
	require.ErrorIs(t, err, store.ErrConnectionChanged)
	require.True(t, rotated)
	pending, err := db.PendingRefreshes(t.Context())
	require.NoError(t, err)

	require.NotEmpty(t, pending, "a response under the old credential cannot consume pending work")
}
