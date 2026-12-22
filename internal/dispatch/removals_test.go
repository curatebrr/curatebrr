// SPDX-License-Identifier: GPL-2.0-or-later

package dispatch_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/silo"
	"github.com/curatebrr/curatebrr/internal/store"
	"github.com/curatebrr/curatebrr/internal/store/storetest"
)

func TestRenamesAndRemovalsUseTheSameQuietPeriod(t *testing.T) {
	for _, test := range []struct {
		name, kind, payload, titleFolder string
		missing, attempted, accepted     []string
		webhook                          bool
	}{
		{
			name: "episode renamed in place", kind: "episodeFileRenamed",
			payload:   `{"data":{"sourcePath":"/arr/library/TV/Show/Season 01/old.mkv","path":"/arr/library/TV/Show/Season 01/new.mkv"}}`,
			attempted: []string{"/server/library/TV/Show/Season 01"}, accepted: []string{"/server/library/TV/Show/Season 01"},
		},
		{
			name: "series folder renamed after old folder vanished", kind: "episodeFileRenamed",
			payload: `{"data":{"sourcePath":"/arr/library/TV/Before/episode.mkv","path":"/arr/library/TV/Renamed/episode.mkv"}}`,
			missing: []string{"/server/library/TV/Before"}, attempted: []string{"/server/library/TV/Before", "/server/library/TV/Renamed"}, accepted: []string{"/server/library/TV/Renamed"},
		},
		{
			name: "deleted series folder gets no fallback", kind: "SeriesDelete", webhook: true,
			payload: `{"eventType":"SeriesDelete","series":{"id":7,"path":"/arr/library/TV/Deleted"}}`, titleFolder: "/arr/library/TV/Deleted",
			missing: []string{"/server/library/TV/Deleted"}, attempted: []string{"/server/library/TV/Deleted"},
		},
		{
			name: "episode file removal refreshes its season", kind: "episodeFileDeleted",
			payload:   `{"sourceTitle":"/arr/library/TV/Show/Season 01/deleted.mkv","data":{"reason":"Manual"}}`,
			attempted: []string{"/server/library/TV/Show/Season 01"}, accepted: []string{"/server/library/TV/Show/Season 01"},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			fixture := newDispatchFixture(t, test.missing)
			event := store.ArrEvent{HistoryID: 1, TitleID: 7, TitleKey: test.titleFolder, Type: test.kind, Date: fixture.now, Payload: json.RawMessage(test.payload)}
			if test.webhook {
				title := store.ArrTitle{ID: 7, Key: test.titleFolder, Path: test.titleFolder, Removed: true}
				require.NoError(t, fixture.db.SaveArrWebhook(t.Context(), fixture.source, event, title))
			} else {
				require.NoError(t, fixture.db.SaveArrPoll(t.Context(), fixture.source, fixture.now, []store.ArrEvent{event}, nil, false))
			}
			service := newDispatcher(t, fixture.db, 2*time.Minute, zerolog.Nop(), nil)
			require.NoError(t, service.Dispatch(t.Context(), fixture.now.Add(2*time.Minute-time.Nanosecond)))
			attempted, accepted := fixture.calls()
			require.Empty(t, attempted, "renames and removals receive the full quiet period")
			require.Empty(t, accepted)
			err := service.Dispatch(t.Context(), fixture.now.Add(2*time.Minute))
			if len(test.missing) != 0 {
				require.ErrorIs(t, err, silo.ErrPathNotFound)
			} else {
				require.NoError(t, err)
			}
			attempted, accepted = fixture.calls()
			require.ElementsMatch(t, test.attempted, attempted)
			require.ElementsMatch(t, test.accepted, accepted)
			require.NoError(t, service.Dispatch(t.Context(), fixture.now.Add(24*time.Hour)))
			laterAttempts, laterAccepted := fixture.calls()
			require.Equal(t, attempted, laterAttempts, "fire-and-forget dispatch never invents a retry or fallback for a vanished folder")
			require.Equal(t, accepted, laterAccepted)
		})
	}
}

func TestPendingFolderSurvivesRestartAndFiresOnce(t *testing.T) {
	fixture := newDispatchFixture(t, nil)
	fixture.importEpisode(t, 1, "/arr/library/TV/Show/Season 01/episode.mkv")
	require.NoError(t, fixture.db.Close())
	var err error
	fixture.db, err = storetest.Open(t.Context(), fixture.database, store.WithClock(func() time.Time { return fixture.now }))
	require.NoError(t, err)
	service := newDispatcher(t, fixture.db, 2*time.Minute, zerolog.Nop(), nil)
	require.NoError(t, service.Dispatch(t.Context(), fixture.now.Add(time.Minute)))
	attempted, _ := fixture.calls()
	require.Empty(t, attempted)
	require.NoError(t, service.Dispatch(t.Context(), fixture.now.Add(2*time.Minute)))
	require.NoError(t, service.Dispatch(t.Context(), fixture.now.Add(3*time.Minute)))
	attempted, accepted := fixture.calls()
	require.Equal(t, []string{"/server/library/TV/Show/Season 01"}, attempted)
	require.Equal(t, attempted, accepted)
}

func TestDispatchNeverRefreshesAnyKnownLibraryRoot(t *testing.T) {
	fixture := newDispatchFixture(t, nil)
	fixture.importEpisode(t, 1, "/arr/library/TV/file.mkv")
	fixture.importEpisode(t, 2, "/arr/library/TV/Nested/file.mkv")
	service := newDispatcher(t, fixture.db, 2*time.Minute, zerolog.Nop(), nil)
	err := service.Dispatch(t.Context(), fixture.now.Add(2*time.Minute))
	require.ErrorIs(t, err, silo.ErrLibraryRoot, "the existing client must still refuse an unselected nested library root")
	attempted, accepted := fixture.calls()
	require.Empty(t, attempted)
	require.Empty(t, accepted)
	require.NoError(t, service.Dispatch(t.Context(), fixture.now.Add(3*time.Minute)))
}

func TestBackfillOperationNeverSchedulesRefreshes(t *testing.T) {
	fixture := newDispatchFixture(t, nil)
	event := store.ArrEvent{HistoryID: 1, TitleID: 7, Type: "downloadFolderImported", Date: fixture.now,
		Payload: json.RawMessage(`{"data":{"importedPath":"/arr/library/TV/Show/Season 01/episode.mkv"}}`)}
	// The operation is authoritative even if a caller omitted the event flag.
	require.False(t, event.Backfill)
	require.NoError(t, fixture.db.SaveArrPoll(t.Context(), fixture.source, fixture.now, []store.ArrEvent{event}, nil, true))
	service := newDispatcher(t, fixture.db, 2*time.Minute, zerolog.Nop(), nil)
	require.NoError(t, service.Dispatch(t.Context(), fixture.now.Add(24*time.Hour)))
	attempted, accepted := fixture.calls()
	require.Empty(t, attempted)
	require.Empty(t, accepted)
}

type dispatchFixture struct {
	db               *store.Store
	source           store.Connection
	database         string
	now              time.Time
	mu               sync.Mutex
	attemptedFolders []string
	acceptedFolders  []string
}

func newDispatchFixture(t *testing.T, missing []string) *dispatchFixture {
	t.Helper()
	f := &dispatchFixture{now: time.Date(2026, time.November, 4, 12, 0, 0, 0, time.UTC), database: filepath.Join(t.TempDir(), "dispatch.db")}
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodPost, r.Method)
		assert.Equal(t, "/api/v2/scan", r.URL.Path)
		var body struct {
			Path string `json:"path"`
		}
		assert.NoError(t, json.NewDecoder(r.Body).Decode(&body))
		assert.NotContains(t, []string{"/server/library/TV", "/server/library/TV/Nested"}, body.Path, "library roots must never reach HTTP")
		f.mu.Lock()
		defer f.mu.Unlock()
		f.attemptedFolders = append(f.attemptedFolders, body.Path)
		for _, folder := range missing {
			if folder == body.Path {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"detail":"Path does not exist"}`))
				return
			}
		}
		f.acceptedFolders = append(f.acceptedFolders, body.Path)
		w.WriteHeader(http.StatusAccepted)
	}))
	t.Cleanup(remote.Close)
	var err error
	f.db, err = storetest.Open(t.Context(), f.database, store.WithClock(func() time.Time { return f.now }))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, f.db.Close()) })
	_, err = f.db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Refreshes: true}, Kind: "silo", URL: remote.URL, ProfileID: "admin",
		Mapping:   store.PathMapping{From: "/arr/library", To: "/server/library"},
		Libraries: []store.Library{{ID: "tv", Paths: []string{"/server/library/TV"}}, {ID: "nested", Paths: []string{"/server/library/TV/Nested"}}}, SelectedLibraries: []string{"tv"},
	}, "silo-token")
	require.NoError(t, err)
	f.source, err = f.db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Refreshes: true}, Kind: "sonarr", URL: "http://sonarr.invalid"}, "arr-token")
	require.NoError(t, err)
	return f
}

func (f *dispatchFixture) importEpisode(t *testing.T, id int64, name string) {
	t.Helper()
	payload, err := json.Marshal(map[string]any{"data": map[string]string{"importedPath": name}})
	require.NoError(t, err)
	event := store.ArrEvent{HistoryID: id, TitleID: 7, Type: "downloadFolderImported", Date: f.now, Payload: payload}
	require.NoError(t, f.db.SaveArrPoll(t.Context(), f.source, f.now, []store.ArrEvent{event}, nil, false))
}

func (f *dispatchFixture) calls() ([]string, []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.attemptedFolders...), append([]string(nil), f.acceptedFolders...)
}
