// SPDX-License-Identifier: GPL-2.0-or-later

package store

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestDailyScanAfterUsesConfiguredTimeZone(t *testing.T) {
	location, err := time.LoadLocation("America/New_York")
	require.NoError(t, err)
	s, err := openTestStore(t.Context(), filepath.Join(t.TempDir(), "daily.db"), WithLocation(location))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, s.Close()) })
	// The daily read lands just after 05:00 New York time.
	for _, tc := range []struct{ name, now, want string }{
		{"winter before five", "2026-11-06T04:00:00Z", "2026-11-06T10:00:00.000000001Z"},
		{"summer before five", "2026-07-06T08:59:59Z", "2026-07-06T09:00:00.000000001Z"},
		{"exactly five", "2026-11-06T10:00:00Z", "2026-11-07T10:00:00.000000001Z"},
		{"spring DST transition", "2027-03-14T04:00:00Z", "2027-03-14T09:00:00.000000001Z"},
		{"fall DST transition", "2026-11-01T03:00:00Z", "2026-11-01T10:00:00.000000001Z"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now, err := time.Parse(time.RFC3339, tc.now)
			require.NoError(t, err)
			want, err := time.Parse(time.RFC3339Nano, tc.want)
			require.NoError(t, err)
			got := s.AlbumDailyCheckAfter(now)
			require.Equal(t, want, got)
			require.Equal(t, time.UTC, got.Location())
		})
	}
}

// A single folder lookup must stay bounded even before SQLite collects
// statistics. Only the list of configured connections can be enumerated.
func TestRefreshTargetsLookUpOneFolder(t *testing.T) {
	ctx := t.Context()
	db, err := openTestStore(ctx, filepath.Join(t.TempDir(), "targets.db"))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	for _, tc := range []struct {
		name, query string
		args        []any
	}{
		{"arr", arrRefreshTargetsQuery, []any{"plex", "plex", "revision", "/movies/one"}},
		{"server", serverRefreshTargetsQuery, []any{"plex", "revision", "plex", "/movies/one"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rows, err := db.db.QueryContext(ctx, "EXPLAIN QUERY PLAN "+tc.query, tc.args...)
			require.NoError(t, err)
			var plan []string
			for rows.Next() {
				var id, parent, unused int
				var detail string
				require.NoError(t, rows.Scan(&id, &parent, &unused, &detail))
				plan = append(plan, detail)
			}
			require.NoError(t, rows.Err())
			require.NoError(t, rows.Close())
			paths := strings.Join(plan, "\n")
			require.Contains(t, paths, "SEARCH t ")
			require.Contains(t, paths, "(connection_id=? AND folder=?")
			require.Contains(t, paths, "SEARCH f ")
			if tc.name == "arr" {
				require.Contains(t, paths, "(connection_id=? AND arr_id=?)")
			}
		})
	}
}
