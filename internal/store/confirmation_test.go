// SPDX-License-Identifier: GPL-2.0-or-later

package store

import (
	"path/filepath"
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
