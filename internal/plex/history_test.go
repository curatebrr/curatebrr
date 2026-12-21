// SPDX-License-Identifier: GPL-2.0-or-later

package plex

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/store"
)

func TestViewerHistoryWindowAndPaging(t *testing.T) {
	start := time.Unix(1000, 0)
	end := start.Add(time.Minute)
	for _, tc := range []struct {
		name, items string
		status      int
		want        bool
		failure     bool
	}{
		{"in window", `[{"ratingKey":"12","accountID":42,"viewedAt":1030}]`, 200, true, false},
		{"inclusive start", `[{"ratingKey":"12","accountID":"42","viewedAt":1000}]`, 200, true, false},
		{"inclusive grace", `[{"ratingKey":"12","accountID":42,"viewedAt":1180}]`, 200, true, false},
		{"outside", `[{"ratingKey":"12","accountID":42,"viewedAt":999},{"ratingKey":"12","accountID":42,"viewedAt":1181}]`, 200, false, false},
		{"owner only", `[{"ratingKey":"12","accountID":1,"viewedAt":1030}]`, 200, false, false},
		{"other item", `[{"ratingKey":"13","accountID":42,"viewedAt":1030}]`, 200, false, false},
		{"none", `[]`, 200, false, false},
		{"error", `[]`, 503, false, true},
		{"malformed", `[{"ratingKey":"12"}]`, 200, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, "/status/sessions/history/all", r.URL.Path)
				assert.Equal(t, "12", r.URL.Query().Get("metadataItemID"))
				assert.Equal(t, "42", r.URL.Query().Get("accountID"))
				assert.Equal(t, "999", r.URL.Query().Get("viewedAt>"))
				assert.Equal(t, "1181", r.URL.Query().Get("viewedAt<"))
				assert.Equal(t, "owner-token", r.Header.Get("X-Plex-Token"))
				w.WriteHeader(tc.status)
				_, _ = fmt.Fprintf(w, `{"MediaContainer":{"Metadata":%s}}`, tc.items)
			}))
			defer srv.Close()
			c, err := New(store.Connection{URL: srv.URL}, "owner-token", time.Second, zerolog.Nop(), nil)
			require.NoError(t, err)
			got, err := c.Viewed(t.Context(), "12", "42", start, end)
			if tc.failure {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
				require.Equal(t, tc.want, got)
			}
		})
	}
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		offset, err := strconv.Atoi(r.URL.Query().Get("X-Plex-Container-Start"))
		assert.NoError(t, err)
		if offset == 0 {
			_, _ = fmt.Fprint(w, `{"MediaContainer":{"totalSize":2,"offset":0,"Metadata":[{"ratingKey":"12","accountID":1,"viewedAt":1030}]}}`)
		} else {
			assert.Equal(t, 1, offset)
			_, _ = fmt.Fprint(w, `{"MediaContainer":{"totalSize":2,"offset":1,"Metadata":[{"ratingKey":"12","accountID":42,"viewedAt":1030}]}}`)
		}
	}))
	defer srv.Close()
	c, err := New(store.Connection{URL: srv.URL}, "owner-token", time.Second, zerolog.Nop(), nil)
	require.NoError(t, err)
	got, err := c.Viewed(t.Context(), "12", "42", start, end)
	require.NoError(t, err)
	require.True(t, got)
	require.Equal(t, 2, calls)
}
