// SPDX-License-Identifier: GPL-2.0-or-later

package store_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/store"
)

func TestTokenRotationKeepsCatalogAndHealth(t *testing.T) {
	f := newCompareFixture(t)
	server := f.server
	require.NoError(t, f.db.SaveServerHealth(t.Context(), server, store.ServerHealth{Unhealthy: true, OutageID: "outage", Failures: 3, Build: "known"}))
	before, err := f.db.LibraryCompare(t.Context(), server.ID)
	require.NoError(t, err)
	health, err := f.db.ServerHealth(t.Context(), server.ID)
	require.NoError(t, err)
	rotated, err := f.db.UpdateConnection(t.Context(), server, new("new-token"))
	require.NoError(t, err)
	require.Equal(t, server.Revision, rotated.Revision, "token rotation keeps evidence identity")
	after, err := f.db.LibraryCompare(t.Context(), rotated.ID)
	require.NoError(t, err)
	require.Equal(t, before, after)
	afterHealth, err := f.db.ServerHealth(t.Context(), rotated.ID)
	require.NoError(t, err)
	require.Equal(t, health, afterHealth)
	require.ErrorIs(t, f.db.SaveServerHealth(t.Context(), server, store.ServerHealth{}), store.ErrConnectionChanged)
	require.ErrorIs(t, f.save(t, server, []store.ArrTitle{f.title}, nil, nil, false, f.at.Add(time.Hour), nil, ""), store.ErrConnectionChanged)
	require.ErrorIs(t, f.db.RecordRefreshSent(t.Context(), server, nil, f.at, false), store.ErrConnectionChanged)
	require.ErrorIs(t, f.db.SaveRetryReceipt(t.Context(), server, f.title.Path, f.at), store.ErrConnectionChanged)
	require.ErrorIs(t, f.db.RecordUIRefreshSent(t.Context(), server, f.title.Path, f.at, false), store.ErrConnectionChanged)
	_, err = f.db.OutageDeliveries(t.Context(), server, "outage")
	require.ErrorIs(t, err, store.ErrConnectionChanged)
}

func TestTokenRotationKeepsAlbumEvidenceAndReceipts(t *testing.T) {
	f := newAlbumFixture(t)
	check := f.imported(t, "/Music/Artist/Album", f.at)
	require.NoError(t, f.db.RecordUIRefreshSent(t.Context(), f.plex, check.Folder, f.at, false))
	require.NoError(t, f.db.ConfirmAlbum(t.Context(), check, f.at, 2, 2, store.AlbumMatch{LibraryID: "music"}))
	evidence := f.confirmations(t)
	receipts, err := f.db.LidarrSent(t.Context())
	require.NoError(t, err)
	require.NotEmpty(t, receipts)
	_, err = f.db.UpdateConnection(t.Context(), f.plex, new("new-token"))
	require.NoError(t, err)
	require.Equal(t, evidence, f.confirmations(t))
	after, err := f.db.LidarrSent(t.Context())
	require.NoError(t, err)
	require.Equal(t, receipts, after)
}

func TestTokenRotationFencesAlbumRead(t *testing.T) {
	for _, source := range []bool{false, true} {
		t.Run(map[bool]string{false: "Plex", true: "Lidarr"}[source], func(t *testing.T) {
			f := newAlbumFixture(t)
			check := f.imported(t, "/Music/Artist/Album", f.at)
			c := f.plex
			if source {
				c = f.lidarr
			}
			_, err := f.db.UpdateConnection(t.Context(), c, new("new-token"))
			require.NoError(t, err)
			require.ErrorIs(t, f.db.SaveAlbumScope(t.Context(), check, store.AlbumScope{Tracks: 2}), store.ErrConnectionChanged)
			require.ErrorIs(t, f.db.DeferAlbumCheck(t.Context(), check, f.at.Add(time.Hour), store.AlbumScope{Tracks: 2}, 1), store.ErrConnectionChanged)
			require.ErrorIs(t, f.db.ConfirmAlbum(t.Context(), check, f.at, 2, 2, store.AlbumMatch{LibraryID: "music", GUID: "plex://album/current"}), store.ErrConnectionChanged)
			require.Empty(t, f.confirmations(t))
			guid, err := f.db.PlexGUID(t.Context(), f.plex.ID, "music", "mbid:"+check.ReleaseGroupID)
			require.NoError(t, err)
			require.Empty(t, guid)
			checks, err := f.db.AlbumChecks(t.Context())
			require.NoError(t, err)
			require.Len(t, checks, 1)
			require.NoError(t, f.db.ConfirmAlbum(t.Context(), checks[0], f.at, 2, 2, store.AlbumMatch{LibraryID: "music", GUID: "plex://album/current"}))
			require.Len(t, f.confirmations(t), 1)
			guid, err = f.db.PlexGUID(t.Context(), f.plex.ID, "music", "mbid:"+check.ReleaseGroupID)
			require.NoError(t, err)
			require.Equal(t, "plex://album/current", guid)
		})
	}
}

func TestTokenRotationFencesArrPoll(t *testing.T) {
	f := newCompareFixture(t)
	_, err := f.db.UpdateConnection(t.Context(), f.source, new("rotated"))
	require.NoError(t, err)
	require.ErrorIs(t, f.db.SaveArrPoll(t.Context(), f.source, f.at, nil, nil, true), store.ErrArrPollStale)
	titles, err := f.db.ArrTitles(t.Context(), f.source.ID)
	require.NoError(t, err)
	require.Equal(t, []store.ArrTitle{f.title}, titles)
}

func TestTokenRotationFencesRefreshBookkeeping(t *testing.T) {
	f := newCompareFixture(t)
	ctx := t.Context()
	folder := f.title.Path
	require.NoError(t, f.db.SaveArrPoll(ctx, f.source, f.at, []store.ArrEvent{{HistoryID: 77, TitleID: f.title.ID, TitleKey: folder, Type: "downloadFolderImported", Date: f.at, Payload: []byte(`{"data":{"importedPath":"/media/Movies/One/one.mkv"}}`)}}, []store.ArrTitle{f.title}, false))
	pending, err := f.db.PendingRefreshFolder(ctx, folder)
	require.NoError(t, err)
	require.NotEmpty(t, pending)
	require.NoError(t, f.db.HoldRefresh(ctx, f.server, folder, f.at))
	held, err := f.db.HeldRefresh(ctx, f.server.ID, folder)
	require.NoError(t, err)
	require.NotNil(t, held)
	require.NoError(t, f.db.RecordLibraryCompareAttempt(ctx, f.server, f.at))
	_, err = f.db.UpdateConnection(ctx, f.server, new("rotated"))
	require.NoError(t, err)
	require.ErrorIs(t, f.db.HoldRefresh(ctx, f.server, folder, f.at.Add(time.Hour)), store.ErrConnectionChanged)
	require.ErrorIs(t, f.db.HoldPendingRefresh(ctx, f.server, pending), store.ErrConnectionChanged)
	require.ErrorIs(t, f.db.RecordRetrySent(ctx, f.server, *held, f.at, false, nil), store.ErrConnectionChanged)
	require.ErrorIs(t, f.db.RecordAlbumRefreshSent(ctx, f.server, folder, f.at, f.at), store.ErrConnectionChanged)
	_, err = f.db.RefreshTargets(ctx, f.server, folder, pending)
	require.ErrorIs(t, err, store.ErrConnectionChanged)
	_, err = f.db.RestoreManualMismatch(ctx, f.server, *held)
	require.ErrorIs(t, err, store.ErrConnectionChanged)
	require.ErrorIs(t, f.db.RecordLibraryCompareAttempt(ctx, f.server, f.at.Add(time.Hour)), store.ErrConnectionChanged)
	current, err := f.db.Connection(ctx, f.server.ID)
	require.NoError(t, err)
	attempt, interrupted, err := f.db.LibraryCompareAttempt(ctx, current)
	require.NoError(t, err)
	require.True(t, interrupted, "credential edits retry interrupted comparisons promptly")
	require.True(t, f.at.Equal(attempt))
	require.NoError(t, f.db.RecordLibraryCompareAttempt(ctx, current, f.at))
	require.NoError(t, f.db.CompleteLibraryCompareAttempt(ctx, f.server, f.at))
	attempt, interrupted, err = f.db.LibraryCompareAttempt(ctx, current)
	require.NoError(t, err)
	require.False(t, interrupted)
	require.True(t, f.at.Equal(attempt))
	afterHeld, err := f.db.HeldRefresh(ctx, f.server.ID, folder)
	require.NoError(t, err)
	require.Equal(t, held, afterHeld)
	afterPending, err := f.db.PendingRefreshFolder(ctx, folder)
	require.NoError(t, err)
	require.Equal(t, pending, afterPending)
}
