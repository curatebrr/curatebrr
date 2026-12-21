// SPDX-License-Identifier: GPL-2.0-or-later

package store_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/store"
)

func TestReviewWebhookDuringAlbumCheck(t *testing.T) {
	f := newAlbumFixture(t)
	old := f.imported(t, "/Music/Artist/Album", f.at)
	require.NoError(t, f.db.SaveLidarrWebhook(t.Context(), f.lidarr, store.ArrEvent{Type: "Download", Date: f.at.Add(time.Minute), Payload: json.RawMessage(`{"album":{"mbId":"` + albumGroup + `","title":"Album"},"artist":{"name":"Artist"}}`)}, []string{"/Music/Artist/Album"}))
	// Old HTTP read completes while the newer import is in its quiet period.
	require.NoError(t, f.db.ConfirmAlbum(t.Context(), old, f.at.Add(2*time.Minute), 2, 2, store.AlbumMatch{}))
	got := f.confirmations(t)
	t.Logf("confirmation after replacement webhook, before replacement refresh: %+v", got)
	require.Empty(t, got, "a check superseded by an accepted import must not write stale evidence")
}

func TestReviewOldFolderRefreshOverwritesNewAlbumImport(t *testing.T) {
	f := newAlbumFixture(t)
	f.plex.Libraries = []store.Library{{ID: "old", Type: "artist", Paths: []string{"/Music/Old"}}, {ID: "new", Type: "artist", Paths: []string{"/Music/New"}}}
	f.plex.SelectedLibraries = []string{"old", "new"}
	var err error
	f.plex, err = f.db.UpdateConnection(t.Context(), f.plex, nil)
	require.NoError(t, err)
	old := f.imported(t, "/Music/Old/Artist/Album", f.at)
	fresh := f.imported(t, "/Music/New/Artist/Album", f.at.Add(time.Second))
	require.NotEqual(t, old.ImportID, fresh.ImportID)
	// A later refresh of the old folder must not restore its obsolete import.
	require.NoError(t, f.db.RecordAlbumRefreshSent(t.Context(), f.plex, old.Folder, old.SentAt, old.DueAt))
	checks, err := f.db.AlbumChecks(t.Context())
	require.NoError(t, err)
	require.Len(t, checks, 1)
	t.Logf("latest check folder=%s import=%s; replacement folder=%s import=%s", checks[0].Folder, checks[0].ImportID, fresh.Folder, fresh.ImportID)
	require.Equal(t, fresh.ImportID, checks[0].ImportID, "late completion of an older folder's refresh cannot replace a new import check")
}

func TestReviewRepeatedRefreshDoesNotOweSameImportAgain(t *testing.T) {
	f := newAlbumFixture(t)
	first := f.imported(t, "/Music/Artist/Album", f.at)
	require.NoError(t, f.db.ConfirmAlbum(t.Context(), first, f.at.Add(2*time.Minute), 2, 2, store.AlbumMatch{}))
	require.NoError(t, f.db.RecordAlbumRefreshSent(t.Context(), f.plex, first.Folder, f.at.Add(time.Hour), f.at.Add(time.Hour)))
	checks, err := f.db.AlbumChecks(t.Context())
	require.NoError(t, err)
	t.Logf("same import after unrelated later refresh: %+v", checks)
	require.Empty(t, checks, "one import already checked must not spend another album read on a later refresh")
}

func TestCheckedImportDoesNotReoweAfterRetirement(t *testing.T) {
	f := newAlbumFixture(t)
	first := f.imported(t, "/Music/Artist/Album", f.at)
	require.NoError(t, f.db.DropAlbumCheck(t.Context(), first))
	require.NoError(t, f.db.RecordAlbumRefreshSent(t.Context(), f.plex, first.Folder, f.at.Add(time.Hour), f.at.Add(time.Hour)))
	checks, err := f.db.AlbumChecks(t.Context())
	require.NoError(t, err)
	require.Empty(t, checks)
}

func TestSharedFolderRefreshAfterConnectionEditDoesNotRearmConfirmedAlbums(t *testing.T) {
	f := newAlbumFixture(t)
	folder := "/Music/Artist"
	groups := []string{albumGroup, "33333333-3333-3333-3333-333333333333"}
	for _, group := range groups {
		payload := json.RawMessage(`{"album":{"mbId":"` + group + `","title":"Album"},"artist":{"name":"Artist"}}`)
		require.NoError(t, f.db.SaveLidarrWebhook(t.Context(), f.lidarr, store.ArrEvent{Type: "Download", Date: f.at.Add(-time.Minute), Payload: payload}, []string{folder}))
	}
	require.NoError(t, f.db.RecordAlbumRefreshSent(t.Context(), f.plex, folder, f.at, f.at))
	checks, err := f.db.AlbumChecks(t.Context())
	require.NoError(t, err)
	require.Len(t, checks, 2)
	for _, check := range checks {
		require.NoError(t, f.db.ConfirmAlbum(t.Context(), check, f.at, 2, 2, store.AlbumMatch{LibraryID: "music"}))
	}
	require.Len(t, f.confirmations(t), 2)
	f.plex.Libraries[0].Paths = []string{"/Music", "/MoreMusic"}
	f.plex, err = f.db.UpdateConnection(t.Context(), f.plex, nil)
	require.NoError(t, err)
	later := f.at.Add(48 * time.Hour)
	payload := json.RawMessage(`{"album":{"mbId":"new-group","title":"New album"},"artist":{"name":"Artist"}}`)
	require.NoError(t, f.db.SaveLidarrWebhook(t.Context(), f.lidarr, store.ArrEvent{Type: "Download", Date: later, Payload: payload}, []string{folder}))
	require.NoError(t, f.db.RecordAlbumRefreshSent(t.Context(), f.plex, folder, later, later))
	checks, err = f.db.AlbumChecks(t.Context())
	require.NoError(t, err)
	require.Len(t, checks, 1, "only the new import owes confirmation after a connection edit")
	require.Equal(t, "new-group", checks[0].ReleaseGroupID)
	require.NoError(t, f.db.ConfirmAlbum(t.Context(), checks[0], later, 2, 2, store.AlbumMatch{LibraryID: "music"}))
	rows := f.confirmations(t)
	require.Len(t, rows, 1, "older imports must not reappear in the digest as newly confirmed")
	require.Equal(t, "new-group", rows[0].ReleaseGroupID)
}

func TestConnectionEditRearmsAnAbandonedUnconfirmedCheck(t *testing.T) {
	f := newAlbumFixture(t)
	folder := "/Music/Artist"
	payload := json.RawMessage(`{"album":{"mbId":"` + albumGroup + `","title":"Album"},"artist":{"name":"Artist"}}`)
	require.NoError(t, f.db.SaveLidarrWebhook(t.Context(), f.lidarr, store.ArrEvent{Type: "Download", Date: f.at.Add(-time.Minute), Payload: payload}, []string{folder}))
	require.NoError(t, f.db.RecordAlbumRefreshSent(t.Context(), f.plex, folder, f.at, f.at))
	checks, err := f.db.AlbumChecks(t.Context())
	require.NoError(t, err)
	require.Len(t, checks, 1)
	checks[0].Attempts, checks[0].UnavailableStreak = 3, 1
	require.NoError(t, f.db.DeferAlbumCheck(t.Context(), checks[0], f.at.Add(time.Hour), store.AlbumScope{Tracks: 2}, 3))
	f.plex.Libraries[0].Paths = []string{"/Music", "/MoreMusic"}
	f.plex, err = f.db.UpdateConnection(t.Context(), f.plex, nil)
	require.NoError(t, err)
	require.NoError(t, f.db.DropAlbumCheck(t.Context(), checks[0]), "the worker drops a check whose server revision changed")
	later := f.at.Add(time.Hour)
	require.NoError(t, f.db.RecordAlbumRefreshSent(t.Context(), f.plex, folder, later, later))
	checks, err = f.db.AlbumChecks(t.Context())
	require.NoError(t, err)
	require.Len(t, checks, 1, "a later refresh must re-arm an import the connection edit abandoned before it confirmed")
	require.Equal(t, f.plex.Revision, checks[0].ServerRevision)
	require.Zero(t, checks[0].Reads)
	require.Zero(t, checks[0].Attempts)
	require.Zero(t, checks[0].UnavailableStreak)
}
