// SPDX-License-Identifier: GPL-2.0-or-later

package store

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/groups"
)

func TestTautulliGUIDsAcrossPlexConnections(t *testing.T) {
	db, err := openTestStore(t.Context(), filepath.Join(t.TempDir(), "watch.db"))
	require.NoError(t, err)
	defer func() { require.NoError(t, db.Close()) }()
	music, err := db.CreateConnection(t.Context(), Connection{Uses: &groups.Uses{Playback: true}, Kind: "plex", URL: "http://plex.invalid"}, "token")
	require.NoError(t, err)
	video, err := db.CreateConnection(t.Context(), Connection{Uses: &groups.Uses{Playback: true}, Kind: "plex", URL: "http://plex.invalid", Libraries: []Library{{ID: "movies"}}}, "token")
	require.NoError(t, err)
	require.NoError(t, db.SavePlexPoll(t.Context(), video, "machine", video.ID, nil, nil))
	require.NoError(t, db.RecordPlexGUIDs(t.Context(), video.ID, []PlexGUID{{LibraryID: "movies", Identity: "tmdb:19", GUID: "plex://movie/stable"}}, time.Now()))
	guids, err := db.PlexImportGUIDs(t.Context(), music.ID, "machine")
	require.NoError(t, err)
	require.Equal(t, "tmdb:19", guids["plex://movie/stable"])
	video.URL = "http://replacement.invalid"
	_, err = db.UpdateConnection(t.Context(), video, nil)
	require.NoError(t, err)
	guids, err = db.PlexImportGUIDs(t.Context(), music.ID, "machine")
	require.NoError(t, err)
	require.Empty(t, guids)
}

func TestRepairImportDoesNotDelayViewerRename(t *testing.T) {
	db, err := openTestStore(t.Context(), filepath.Join(t.TempDir(), "watch.db"))
	require.NoError(t, err)
	defer func() { require.NoError(t, db.Close()) }()
	c, err := db.CreateConnection(t.Context(), Connection{Uses: &groups.Uses{Playback: true}, Kind: "plex", URL: "http://plex.invalid"}, "key")
	require.NoError(t, err)
	require.NoError(t, db.BeginWatchSync(t.Context(), c, "server"))
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	save := func(id, source, name string, start, end time.Time) {
		t.Helper()
		p := Play{ServerKind: "plex", ServerID: "server", NativeID: id, Source: source, StartedAt: start.Format(WatchTimeFormat), EndedAt: end.Format(WatchTimeFormat)}
		require.NoError(t, db.SaveWatchPage(t.Context(), c, "server", []ViewerPlay{{Viewer: Viewer{NativeID: "42", Name: name}, Play: p}}, nil, true))
	}
	save("r1", "recorder", "Current", base, base.Add(time.Minute))
	save("tautulli:1", "tautulli", "Old alias", base.Add(-time.Hour), base.Add(time.Hour))
	save("r2", "recorder", "Renamed", base.Add(2*time.Minute), base.Add(3*time.Minute))
	plays, err := db.Plays(t.Context(), 20, nil)
	require.NoError(t, err)
	for _, p := range plays {
		require.Equal(t, "Renamed", p.ViewerName)
	}
}

func TestTautulliDatasetBinding(t *testing.T) {
	for _, tc := range []struct {
		name, url string
		rowsRead  int
		serverID  string
	}{
		{"same dataset resumes", "http://tautulli.invalid", 1, "machine"},
		{"new dataset starts over", "http://tautulli.invalid/other", 0, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, err := openTestStore(t.Context(), filepath.Join(t.TempDir(), "watch.db"))
			require.NoError(t, err)
			defer func() { require.NoError(t, db.Close()) }()
			recordServer(t, db, "plex", "machine")
			source, err := db.CreateConnection(t.Context(), Connection{Uses: &groups.Uses{Playback: true}, Kind: "tautulli", URL: "http://tautulli.invalid"}, "key")
			require.NoError(t, err)
			require.NoError(t, db.StartTautulli(t.Context(), source))
			state, err := db.TautulliImport(t.Context(), source.ID)
			require.NoError(t, err)
			state.ServerID, state.RowsRead = "machine", 1
			require.NoError(t, db.SaveTautulli(t.Context(), source, Connection{}, state, nil))
			source.URL = tc.url
			source, err = db.UpdateConnection(t.Context(), source, nil)
			require.NoError(t, err)
			require.NoError(t, db.StartTautulli(t.Context(), source))
			state, err = db.TautulliImport(t.Context(), source.ID)
			require.NoError(t, err)
			require.Equal(t, tc.rowsRead, state.RowsRead)
			require.Equal(t, tc.serverID, state.ServerID)
		})
	}
}
