// SPDX-License-Identifier: GPL-2.0-or-later

package health_test

import (
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/health"
	"github.com/curatebrr/curatebrr/internal/store"
	"github.com/curatebrr/curatebrr/internal/store/storetest"
)

func TestTokenRotationDuringProbeCannotCommit(t *testing.T) {
	db, err := storetest.Open(t.Context(), filepath.Join(t.TempDir(), "health.db"))
	require.NoError(t, err)
	defer func() { require.NoError(t, db.Close()) }()
	c, err := db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Playback: true}, Kind: "silo", URL: "http://silo.invalid"}, "old")
	require.NoError(t, err)
	require.NoError(t, db.SaveServerHealth(t.Context(), c, store.ServerHealth{Build: "before", Unhealthy: true, Failures: 3, OutageID: "same-outage"}))
	before, err := db.ServerHealth(t.Context(), c.ID)
	require.NoError(t, err)
	service := health.New(db, "/anchor", zerolog.Nop(), transport(func(_ *http.Request) (*http.Response, error) {
		_, err := db.UpdateConnection(t.Context(), c, new("new"))
		require.NoError(t, err)
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"server_version":"after"}`))}, nil
	}))
	require.ErrorIs(t, service.Probe(t.Context(), c, "old"), store.ErrConnectionChanged)
	after, err := db.ServerHealth(t.Context(), c.ID)
	require.NoError(t, err)
	require.Equal(t, before, after)
}
