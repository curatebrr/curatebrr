// SPDX-License-Identifier: GPL-2.0-or-later

package compare

import (
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/store"
)

func TestTokenRotationDuringCompareCannotCommit(t *testing.T) {
	f := newCompareFixture(t, nil, nil, nil, nil)
	s := f.service()
	rotated := false
	s.transport = rateLimitTransport(func(r *http.Request) (*http.Response, error) {
		if !rotated && r.URL.Host == "silo.test" {
			rotated = true
			_, err := f.db.UpdateConnection(t.Context(), f.server, new("new-token"))
			require.NoError(t, err)
		}
		return f.RoundTrip(r)
	})
	require.ErrorIs(t, s.Tick(t.Context()), store.ErrConnectionChanged)
	require.True(t, rotated)
	snapshot, err := f.db.LibraryCompare(t.Context(), f.server.ID)
	require.NoError(t, err)
	require.Nil(t, snapshot)
}

func TestTokenRotationInterruptedCompareRetriesOnNextTick(t *testing.T) {
	for _, completed := range []bool{false, true} {
		t.Run(map[bool]string{false: "first compare", true: "completed earlier today"}[completed], func(t *testing.T) {
			f := newCompareFixture(t, nil, nil, nil, nil)
			s := f.service()
			if completed {
				require.NoError(t, s.Tick(t.Context()))
				require.NoError(t, s.RequestNow())
			}
			rotated := false
			s.transport = rateLimitTransport(func(r *http.Request) (*http.Response, error) {
				if !rotated && r.URL.Host == "silo.test" {
					rotated = true
					_, err := f.db.UpdateConnection(t.Context(), f.server, new("silo-key"))
					require.NoError(t, err)
				}
				return f.RoundTrip(r)
			})
			require.ErrorIs(t, s.Tick(t.Context()), store.ErrConnectionChanged)
			require.True(t, rotated)
			gets := f.gets
			s = f.service()
			f.now = f.now.Add(time.Minute)
			require.NoError(t, s.Tick(t.Context()))
			require.Greater(t, f.gets, gets, "rotation must not add an hour of backoff or skip an interrupted compare")
			snapshot, err := f.db.LibraryCompare(t.Context(), f.server.ID)
			require.NoError(t, err)
			require.NotNil(t, snapshot)
		})
	}
}
