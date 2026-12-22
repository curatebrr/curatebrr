// SPDX-License-Identifier: GPL-2.0-or-later

package dispatch_test

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/dispatch"
	"github.com/curatebrr/curatebrr/internal/store"
	"github.com/curatebrr/curatebrr/internal/store/storetest"
)

func TestNoPathConfirmationIsDroppedOnceAcrossPassesAndRestart(t *testing.T) {
	for _, tc := range []struct {
		name          string
		eventType     string
		hasFile       bool
		gateAvailable bool
	}{
		{name: "no current or removed path", eventType: "downloadFolderImported", gateAvailable: true},
		{name: "removal without removed path", eventType: "movieFileDeleted", hasFile: true, gateAvailable: true},
		{name: "unavailable server", eventType: "downloadFolderImported"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newAcceptanceFixture(t, "silo", time.Hour)
			title := f.title()
			if !tc.hasFile {
				title.Files = nil
			}
			f.save(t, 1, tc.eventType, title, map[string]any{})
			f.dispatch(t)
			rows, err := f.db.PendingConfirmations(t.Context())
			require.NoError(t, err)
			require.Len(t, rows, 1, "exercise an already-persisted invalid confirmation")
			require.Empty(t, rows[0].Absent)
			require.Equal(t, tc.hasFile, len(rows[0].Expected) > 0)

			apiCalls := 0
			newService := func() {
				f.service = dispatch.New(f.db, 2*time.Minute, zerolog.Nop(), dispatchTransport(func(*http.Request) (*http.Response, error) {
					apiCalls++
					return nil, errors.New("an uncheckable confirmation needs no media-server request")
				}), dispatch.WithAvailability(noPathGate{available: tc.gateAvailable}))
			}
			newService()
			f.now = f.now.Add(time.Hour)
			require.NoError(t, f.service.Pass(t.Context(), f.now))
			rows, err = f.db.RefreshConfirmations(t.Context())
			require.NoError(t, err)
			require.Empty(t, rows, "drop the invalid observation without claiming confirmation or mismatch")
			require.NoError(t, f.service.Pass(t.Context(), f.now.Add(time.Hour)))

			require.NoError(t, f.db.Close())
			f.db, err = storetest.Open(t.Context(), f.database, store.WithClock(func() time.Time { return f.now }))
			require.NoError(t, err)
			newService()
			require.NoError(t, f.service.Pass(t.Context(), f.now.Add(2*time.Hour)))
			pending, err := f.db.PendingConfirmations(t.Context())
			require.NoError(t, err)
			require.Empty(t, pending)
			require.Zero(t, apiCalls)
			require.Equal(t, 1, f.refreshCount(), "no retry or mismatch follows an uncheckable observation")
		})
	}
}

// Cleanup of structurally invalid observations does not depend on reachability
// or the anchor. It cannot produce evidence about the media server's files.
type noPathGate struct{ available bool }

func (g noPathGate) Available(context.Context, store.Connection) (bool, error) {
	return g.available, nil
}

func (noPathGate) RecordRefresh(context.Context, store.Connection, error) error {
	return nil
}
