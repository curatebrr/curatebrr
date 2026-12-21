// SPDX-License-Identifier: GPL-2.0-or-later

package plex

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/store"
)

func TestRepairRejectSessionSizeMismatch(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"MediaContainer":{"size":2,"Metadata":[]}}`))
	}))
	defer srv.Close()
	c, err := New(store.Connection{URL: srv.URL}, "fake", time.Second, zerolog.Nop(), nil)
	require.NoError(t, err)
	_, err = c.Sessions(t.Context())
	require.ErrorIs(t, err, ErrResponse)
}
