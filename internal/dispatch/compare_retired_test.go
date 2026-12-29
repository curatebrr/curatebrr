// SPDX-License-Identifier: GPL-2.0-or-later

package dispatch_test

import (
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
	"github.com/curatebrr/curatebrr/internal/store/storetest"
)

func TestCompareReopensPreviouslyConfirmedFile(t *testing.T) {
	for _, kind := range []string{"silo", "plex"} {
		t.Run(kind, func(t *testing.T) {
			f := newAcceptanceFixture(t, kind, time.Hour)
			title := f.title()
			f.save(t, 1, "downloadFolderImported", title, map[string]any{"data": map[string]string{"importedPath": title.Files[0].Path}})
			f.dispatch(t)
			f.files = []store.ArrFile{{Path: "/media/Movies/Old {tmdb-7}/movie.mkv", Size: 123}}
			f.now = f.now.Add(time.Hour)
			require.NoError(t, f.service.Pass(t.Context(), f.now))
			confirmed := f.records(t)[0]
			require.Equal(t, store.ConfirmationConfirmed, confirmed.State)

			server, err := f.db.Connection(t.Context(), confirmed.ServerID)
			require.NoError(t, err)
			source, err := f.db.Connection(t.Context(), f.source.ID)
			require.NoError(t, err)
			missing := store.RefreshConfirmation{
				Origin: "compare", ServerID: server.ID, ServerRevision: server.Revision,
				ConnectionID: source.ID, SourceKind: "radarr", TitleID: title.ID,
				Title: title, Folder: title.Path, Expected: title.Files,
				State: store.ConfirmationMismatch, Difference: "missing on server", TargetRevision: "compare",
			}
			compareMissing := func() {
				t.Helper()
				before, err := f.db.ArrTitles(t.Context(), source.ID)
				require.NoError(t, err)
				require.NoError(t, f.db.SaveLibraryCompare(t.Context(), server,
					[]store.CompareSource{{Connection: source, Before: before, Titles: []store.ArrTitle{title}}},
					nil, []store.RefreshConfirmation{missing}, false, f.now, f.now.Format(time.DateOnly), nil, ""))
			}

			// The desired arr file is unchanged, but tomorrow's server catalog has
			// lost it. Its completed delivery must not suppress the new pass cycle.
			f.files = nil
			f.now = f.now.Add(24 * time.Hour)
			compareMissing()
			f.dispatch(t)
			require.Equal(t, 2, f.refreshCount())
			pending := f.records(t)[0]
			require.Equal(t, store.ConfirmationPending, pending.State, "a new difference needs its own confirmation after the refresh")
			require.Equal(t, f.now, pending.FirstSentAt)
			require.Zero(t, pending.RetryAt)
			require.Zero(t, pending.FinishedAt)

			compareMissing()
			f.dispatch(t)
			require.Equal(t, 2, f.refreshCount(), "the repeated compare must preserve the active delivery")
			require.Equal(t, pending, f.records(t)[0])
			f.now = pending.FirstSentAt.Add(time.Hour)
			require.NoError(t, f.service.Pass(t.Context(), f.now))
			require.Equal(t, store.ConfirmationRetry, f.records(t)[0].State)
			require.Equal(t, 3, f.refreshCount())
			f.now = f.now.Add(time.Hour)
			require.NoError(t, f.service.Pass(t.Context(), f.now))
			require.Equal(t, store.ConfirmationMismatch, f.records(t)[0].State)
			compareMissing()
			f.dispatch(t)
			require.Equal(t, 3, f.refreshCount(), "an open mismatch must stop repeated automatic refreshes")
		})
	}
}

func TestCompareRepairsWithConfirmationOff(t *testing.T) {
	ctx := t.Context()
	f := newAcceptanceFixture(t, "silo", time.Hour)
	settings, err := f.db.GroupSettings(ctx)
	require.NoError(t, err)
	settings.Settings.Groups[groups.Refreshes].Options[groups.Confirmation] = false
	require.NoError(t, f.db.SaveGroupSettings(ctx, settings, settings.Settings))
	title := f.title()
	f.save(t, 1, "downloadFolderImported", title, map[string]any{"data": map[string]string{"importedPath": title.Files[0].Path}})
	f.dispatch(t)
	sent := f.records(t)[0]
	require.Equal(t, store.ConfirmationSent, sent.State)

	f.now = f.now.Add(24 * time.Hour)
	server, err := f.db.Connection(ctx, sent.ServerID)
	require.NoError(t, err)
	before, err := f.db.ArrTitles(ctx, f.source.ID)
	require.NoError(t, err)
	missing := store.RefreshConfirmation{
		Origin: "compare", ServerID: server.ID, ServerRevision: server.Revision,
		ConnectionID: f.source.ID, SourceKind: "radarr", TitleID: title.ID,
		Title: title, Folder: title.Path, Expected: title.Files,
		State: store.ConfirmationMismatch, Difference: store.ProvenMissing, TargetRevision: "compare",
	}
	require.NoError(t, f.db.SaveLibraryCompare(ctx, server,
		[]store.CompareSource{{Connection: f.source, Before: before, Titles: []store.ArrTitle{title}}},
		nil, []store.RefreshConfirmation{missing}, false, f.now, f.now.Format(time.DateOnly), nil, ""))
	for range 2 {
		require.NoError(t, f.db.Close())
		f.db, err = storetest.Open(ctx, f.database, store.WithClock(func() time.Time { return f.now }))
		require.NoError(t, err)
		f.newService()
		f.dispatch(t)
		require.Equal(t, 2, f.refreshCount(), "the import's receipt cannot pay for the repair")
	}
}

func TestCompareMissingFileIsNotCoveredByAnotherTitlesHeldRetry(t *testing.T) {
	f := newAcceptanceFixture(t, "silo", time.Hour)
	remote := &retryRecoveryTransport{readBody: `{"versions":[{"file_path":"/media/Movies/Old {tmdb-7}/movie.mkv","file_size":123}]}`}
	f.service = newRecoveryService(f, f.db, remote)
	previouslyConfirmed := f.title()
	f.save(t, 1, "downloadFolderImported", previouslyConfirmed, map[string]any{"data": map[string]string{"importedPath": previouslyConfirmed.Files[0].Path}})
	f.dispatch(t)
	f.now = f.now.Add(time.Hour)
	require.NoError(t, f.service.Pass(t.Context(), f.now))
	confirmed := f.records(t)[0]
	require.Equal(t, store.ConfirmationConfirmed, confirmed.State)

	other := f.title()
	other.ID, other.Name = 8, "Other title in the shared folder"
	other.Files = []store.ArrFile{{Path: other.Path + "/other.mkv", Size: 456}}
	f.save(t, 2, "downloadFolderImported", other, map[string]any{"data": map[string]string{"importedPath": other.Files[0].Path}})
	f.dispatch(t)
	wrapped := &retryAnchorLossStore{Store: f.db, afterReservation: func() error { return os.Remove(f.anchor) }}
	f.service = newRecoveryService(f, wrapped, remote)
	f.now = f.now.Add(time.Hour)
	require.NoError(t, f.service.Pass(t.Context(), f.now))
	held, err := f.db.HeldRefreshes(t.Context())
	require.NoError(t, err)
	require.Len(t, held, 1)
	require.True(t, held[0].Retry)
	require.Equal(t, 2, remote.accepted, "anchor loss keeps the other title's retry undelivered")

	server, err := f.db.Connection(t.Context(), confirmed.ServerID)
	require.NoError(t, err)
	source, err := f.db.Connection(t.Context(), f.source.ID)
	require.NoError(t, err)
	missing := store.RefreshConfirmation{
		Origin: "compare", ServerID: server.ID, ServerRevision: server.Revision,
		ConnectionID: source.ID, SourceKind: "radarr", TitleID: previouslyConfirmed.ID,
		Title: previouslyConfirmed, Folder: previouslyConfirmed.Path, Expected: previouslyConfirmed.Files,
		State: store.ConfirmationMismatch, Difference: "missing on server", TargetRevision: "compare",
	}
	compareMissing := func() {
		t.Helper()
		before, err := f.db.ArrTitles(t.Context(), source.ID)
		require.NoError(t, err)
		require.NoError(t, f.db.SaveLibraryCompare(t.Context(), server,
			[]store.CompareSource{{Connection: source, Before: before, Titles: []store.ArrTitle{previouslyConfirmed, other}}},
			nil, []store.RefreshConfirmation{missing}, false, f.now, f.now.Format(time.DateOnly), nil, ""))
	}

	// The older target remains useful, but the other title's held retry does
	// not own this newly missing file. Repeated compares must preserve its work.
	remote.readBody = ""
	compareMissing()
	compareMissing()
	require.NoError(t, os.WriteFile(f.anchor, nil, 0o600))
	f.service = newRecoveryService(f, f.db, remote)
	f.dispatch(t)
	require.Equal(t, 3, remote.accepted, "one refresh covers the new difference and the older retry")
	records := f.records(t)
	require.Len(t, records, 2, "the other title's retry must not swallow the new confirmation")
	for _, record := range records {
		switch record.TitleID {
		case previouslyConfirmed.ID:
			require.Equal(t, store.ConfirmationPending, record.State)
			require.Equal(t, f.now, record.FirstSentAt)
		case other.ID:
			require.Equal(t, store.ConfirmationRetry, record.State)
			require.Equal(t, f.now, record.RetryAt, "the recovered retry needs a receipt for the shared refresh")
		default:
			t.Fatalf("unexpected confirmation title %d", record.TitleID)
		}
	}
	held, err = f.db.HeldRefreshes(t.Context())
	require.NoError(t, err)
	require.Empty(t, held)
}
