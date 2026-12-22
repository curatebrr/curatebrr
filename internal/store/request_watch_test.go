// SPDX-License-Identifier: GPL-2.0-or-later

package store

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestSeriesRequestWatchKnownAndUnknownTotals(t *testing.T) {
	s, err := openTestStore(t.Context(), filepath.Join(t.TempDir(), "watch.db"))
	require.NoError(t, err)
	defer func() { require.NoError(t, s.Close()) }()
	recordServer(t, s, "silo", "installation")
	_, err = s.db.ExecContext(t.Context(), `INSERT INTO watch_viewers(id,server_kind,server_id,native_id,name,first_seen_at,last_seen_at) VALUES(1,'silo','installation','viewer','Alex','2026-12-01','2026-12-05')`)
	require.NoError(t, err)
	for _, row := range []struct {
		id              string
		season, episode any
	}{
		{"episode-zero", 0, 0}, {"episode-one", 1, 1}, {"episode-two", 1, 2}, {"episode-three", 1, 3}, {"repeat", 1, 1}, {"outside", 2, 1}, {"unknown-season", nil, 4}, {"unknown-episode", 1, nil},
	} {
		recordServer(t, s, "silo", "installation")
		_, err = s.db.ExecContext(t.Context(), `INSERT INTO watch_plays(server_kind,server_id,native_id,source,viewer_id,tvdb_id,season_number,episode_number,started_at,ended_at,completed) VALUES('silo','installation',?,'silo',1,1234,?,?,'2026-12-01','2026-12-05',TRUE)`, row.id, row.season, row.episode)
		require.NoError(t, err)
	}
	for _, row := range []struct {
		name  string
		total int
		count int
	}{
		{"unknown total retains completed plays", 0, 4},
		{"known total caps distinct completed episodes", 2, 2},
		{"known total above count retains actual count", 5, 4},
	} {
		t.Run(row.name, func(t *testing.T) {
			got, err := s.SeriesRequestWatch(t.Context(), 1234, []int{0, 1}, row.total)
			require.NoError(t, err)
			require.NotNil(t, got)
			require.Equal(t, row.count, got.Watched)
			if row.total == 0 {
				require.Nil(t, got.Total)
			} else {
				require.Equal(t, new(row.total), got.Total)
			}
			require.Equal(t, "Alex", got.ViewerName)
		})
	}
}
