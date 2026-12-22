// SPDX-License-Identifier: GPL-2.0-or-later

package store_test

import (
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
	"github.com/curatebrr/curatebrr/internal/store/storetest"
)

const albumGroup = "22222222-2222-2222-2222-222222222222"

type albumFixture struct {
	db     *store.Store
	lidarr store.Connection
	plex   store.Connection
	at     time.Time
}

func newAlbumFixture(t *testing.T) albumFixture {
	t.Helper()
	db, err := storetest.Open(t.Context(), filepath.Join(t.TempDir(), "albums.db"), storetest.BeforeHistory())
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	lidarr, err := db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Refreshes: true}, Kind: "lidarr", Webhook: &store.WebhookCredentials{Username: "test", PasswordHash: "fixture"}, URL: "http://lidarr.invalid"}, "key")
	require.NoError(t, err)
	plex, err := db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Refreshes: true}, Kind: "plex", URL: "http://plex.invalid",
		Libraries: []store.Library{{ID: "music", Type: "artist", Paths: []string{"/Music"}}}, SelectedLibraries: []string{"music"}}, "token")
	require.NoError(t, err)
	return albumFixture{db: db, lidarr: lidarr, plex: plex, at: time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)}
}

// imported stores a Lidarr Download for folder and records its accepted Plex
// refresh, returning the one album check that refresh owes.
func (f albumFixture) imported(t *testing.T, folder string, sentAt time.Time) store.AlbumCheck {
	t.Helper()
	payload := json.RawMessage(`{"eventType":"Download","artist":{"mbId":"11111111-1111-1111-1111-111111111111","name":"Artist"},
		"album":{"mbId":"` + albumGroup + `","title":"Album"},"trackFiles":[{"path":"` + folder + `/01.flac"}]}`)
	require.NoError(t, f.db.SaveLidarrWebhook(t.Context(), f.lidarr, store.ArrEvent{Type: "Download", Date: sentAt.Add(-3 * time.Minute), Payload: payload}, []string{folder}))
	require.NoError(t, f.db.RecordAlbumRefreshSent(t.Context(), f.plex, folder, sentAt, sentAt.Add(2*time.Minute)))
	checks, err := f.db.AlbumChecks(t.Context())
	require.NoError(t, err)
	require.Len(t, checks, 1)
	return checks[0]
}

func (f albumFixture) confirmations(t *testing.T) []store.AlbumConfirmation {
	t.Helper()
	rows, err := f.db.AlbumConfirmations(t.Context(), time.Time{})
	require.NoError(t, err)
	return rows
}

func TestAlbumRefreshOwesOneReadWithTheImportIdentity(t *testing.T) {
	f := newAlbumFixture(t)
	check := f.imported(t, "/Music/Artist/Album", f.at)
	require.Equal(t, store.AlbumCheck{ServerCredentialRevision: f.plex.CredentialRevision, SourceCredentialRevision: f.lidarr.CredentialRevision, ServerID: f.plex.ID, ConnectionID: f.lidarr.ID, ReleaseGroupID: albumGroup,
		ArrGeneration: f.lidarr.ArrGeneration, ServerRevision: f.plex.Revision, ArtistID: "11111111-1111-1111-1111-111111111111",
		ArtistName: "Artist", Title: "Album", Folder: "/Music/Artist/Album", ImportID: check.ImportID, SentAt: f.at, DueAt: f.at.Add(2 * time.Minute), Revision: check.Revision}, check)
	require.Empty(t, f.confirmations(t), "an owed read is not evidence")

	// Activity after the send waits for its own refresh.
	require.NoError(t, f.db.SaveLidarrWebhook(t.Context(), f.lidarr, store.ArrEvent{Type: "Download", Date: f.at.Add(time.Hour),
		Payload: json.RawMessage(`{"album":{"mbId":"33333333-3333-3333-3333-333333333333","title":"Later"}}`)}, []string{"/Music/Artist/Later"}))
	require.NoError(t, f.db.RecordAlbumRefreshSent(t.Context(), f.plex, "/Music/Artist/Later", f.at, f.at))
	checks, err := f.db.AlbumChecks(t.Context())
	require.NoError(t, err)
	require.Len(t, checks, 1)
}

func TestAlbumConfirmationWritesOnceAndKeepsTheFirstTime(t *testing.T) {
	f := newAlbumFixture(t)
	check := f.imported(t, "/Music/Artist/Album", f.at)
	firstScope := store.AlbumScope{Tracks: 10, ReleaseIDs: []string{"first-edition"}}
	require.NoError(t, f.db.SaveAlbumScope(t.Context(), check, firstScope))
	require.NoError(t, f.db.ConfirmAlbum(t.Context(), check, f.at.Add(2*time.Minute), 10, 10, store.AlbumMatch{}))
	want := store.AlbumConfirmation{ConnectionID: f.lidarr.ID, ReleaseGroupID: albumGroup, ServerID: f.plex.ID,
		ArrGeneration: f.lidarr.ArrGeneration, ServerRevision: f.plex.Revision, ArtistID: "11111111-1111-1111-1111-111111111111",
		ArtistName: "Artist", Title: "Album", ConfirmedAt: f.at.Add(2 * time.Minute), ObservedTracks: 10, ExpectedTracks: 10}
	require.Equal(t, []store.AlbumConfirmation{want}, f.confirmations(t))
	checks, err := f.db.AlbumChecks(t.Context())
	require.NoError(t, err)
	require.Empty(t, checks, "a confirmed read retires")

	// A repeated write, here a replay of the same read, keeps the arrival time.
	require.NoError(t, f.db.ConfirmAlbum(t.Context(), check, f.at.Add(3*time.Hour), 12, 12, store.AlbumMatch{}))
	require.Equal(t, []store.AlbumConfirmation{want}, f.confirmations(t))

	// An upgrade import of a confirmed album owes its own read.
	require.NoError(t, f.db.SaveLidarrWebhook(t.Context(), f.lidarr, store.ArrEvent{Type: "Download", Date: f.at.Add(time.Hour),
		Payload: json.RawMessage(`{"album":{"mbId":"` + albumGroup + `","title":"Album"}}`)}, []string{"/Music/Artist/Album"}))
	require.NoError(t, f.db.RecordAlbumRefreshSent(t.Context(), f.plex, "/Music/Artist/Album", f.at.Add(2*time.Hour), f.at.Add(2*time.Hour)))
	checks, err = f.db.AlbumChecks(t.Context())
	require.NoError(t, err)
	require.Len(t, checks, 1)
	require.NoError(t, f.db.SaveAlbumScope(t.Context(), checks[0], store.AlbumScope{Tracks: 12, ReleaseIDs: []string{"later-edition"}}))
	require.NoError(t, f.db.ConfirmAlbum(t.Context(), checks[0], f.at.Add(3*time.Hour), 12, 12, store.AlbumMatch{}))
	require.Equal(t, []store.AlbumConfirmation{want}, f.confirmations(t))
	_, scope, err := f.db.AlbumLink(t.Context(), f.plex.ID, f.lidarr.ID, albumGroup)
	require.NoError(t, err)
	require.Equal(t, []string{"later-edition"}, scope.ReleaseIDs, "edition aliases follow the newest confirmation, so the link finds the album Plex holds now")
}

func TestAlbumEvidenceFollowsTheLidarrGeneration(t *testing.T) {
	f := newAlbumFixture(t)
	check := f.imported(t, "/Music/Artist/Album", f.at)
	require.NoError(t, f.db.ConfirmAlbum(t.Context(), check, f.at.Add(2*time.Minute), 10, 10, store.AlbumMatch{}))
	require.Len(t, f.confirmations(t), 1)

	replaced := f.lidarr
	replaced.URL = "http://replacement.invalid"
	replaced, err := f.db.UpdateConnection(t.Context(), replaced, nil)
	require.NoError(t, err)
	require.Greater(t, replaced.ArrGeneration, f.lidarr.ArrGeneration)
	require.Empty(t, f.confirmations(t), "a replaced Lidarr's evidence does not stand")

	// A read that started before the replacement retires without writing.
	require.NoError(t, f.db.ConfirmAlbum(t.Context(), check, f.at.Add(4*time.Minute), 10, 10, store.AlbumMatch{}))
	require.Empty(t, f.confirmations(t))

	// The new generation's own import confirms with its own time.
	f.lidarr = replaced
	fresh := f.imported(t, "/Music/Artist/Album", f.at.Add(2*time.Hour))
	require.Equal(t, replaced.ArrGeneration, fresh.ArrGeneration)
	require.NoError(t, f.db.ConfirmAlbum(t.Context(), fresh, f.at.Add(2*time.Hour+2*time.Minute), 10, 10, store.AlbumMatch{}))
	rows := f.confirmations(t)
	require.Len(t, rows, 1)
	require.Equal(t, f.at.Add(2*time.Hour+2*time.Minute), rows[0].ConfirmedAt)
}

func TestAlbumEvidenceFollowsTheMediaServerRevision(t *testing.T) {
	f := newAlbumFixture(t)
	check := f.imported(t, "/Music/Artist/Album", f.at)
	edited := f.plex
	edited.URL = "http://other-plex.invalid"
	edited, err := f.db.UpdateConnection(t.Context(), edited, nil)
	require.NoError(t, err)
	require.NotEqual(t, f.plex.Revision, edited.Revision)
	require.NoError(t, f.db.ConfirmAlbum(t.Context(), check, f.at.Add(2*time.Minute), 10, 10, store.AlbumMatch{}))
	require.Empty(t, f.confirmations(t), "a read of the old server revision writes nothing")
}

func TestDeferredAlbumCheckKeepsScopeAndYieldsToANewerImport(t *testing.T) {
	f := newAlbumFixture(t)
	check := f.imported(t, "/Music/Artist/Album", f.at)
	check.Attempts = 1
	check.UnavailableStreak = 1
	scope := store.AlbumScope{ReleaseIDs: []string{"44444444-4444-4444-4444-444444444444"}, Tracks: 10}
	require.NoError(t, f.db.DeferAlbumCheck(t.Context(), check, f.at.Add(time.Hour), scope, 1))
	checks, err := f.db.AlbumChecks(t.Context())
	require.NoError(t, err)
	require.Equal(t, checks[0].Expected, scope)
	require.Equal(t, 1, checks[0].Reads)
	require.Equal(t, 1, checks[0].Attempts)
	require.Equal(t, 1, checks[0].UnavailableStreak)
	require.Equal(t, f.at.Add(time.Hour), checks[0].DueAt)

	newer := f.imported(t, "/Music/Artist/Album", f.at.Add(30*time.Minute))
	require.Zero(t, newer.Expected.Tracks, "a new import reads Lidarr's scope again")
	require.Zero(t, newer.Reads)
	require.Zero(t, newer.Attempts)
	require.Zero(t, newer.UnavailableStreak)
	require.NoError(t, f.db.DropAlbumCheck(t.Context(), check))
	require.NoError(t, f.db.DeferAlbumCheck(t.Context(), check, f.at.Add(5*time.Hour), scope, 2))
	checks, err = f.db.AlbumChecks(t.Context())
	require.NoError(t, err)
	require.Equal(t, []store.AlbumCheck{newer}, checks, "an older read cannot retire or move the newer one")
}

func TestStaleAlbumImportCannotConfirm(t *testing.T) {
	f := newAlbumFixture(t)
	old := f.imported(t, "/Music/Artist/Album", f.at)
	newer := f.imported(t, "/Music/Artist/Album", f.at.Add(30*time.Minute))
	require.NotEqual(t, old.Revision, newer.Revision)
	require.NoError(t, f.db.DeferAlbumCheck(t.Context(), newer, f.at.Add(time.Hour), store.AlbumScope{Tracks: 3}, 0))
	require.NoError(t, f.db.ConfirmAlbum(t.Context(), old, f.at.Add(time.Hour), 2, 2, store.AlbumMatch{}))
	rows := f.confirmations(t)
	t.Logf("stale read after newer import: confirmations=%+v", rows)
	require.Empty(t, rows, "an old import cannot confirm while a newer import awaits its own completeness check")
}

func TestDeferredAlbumCheckPreservesItsSharedScope(t *testing.T) {
	f := newAlbumFixture(t)
	check := f.imported(t, "/Music/Artist/Album", f.at)
	scope := store.AlbumScope{Tracks: 2}
	require.NoError(t, f.db.SaveAlbumScope(t.Context(), check, scope))
	require.NoError(t, f.db.DeferAlbumCheck(t.Context(), check, f.at.Add(time.Hour), check.Expected, check.Reads))
	checks, err := f.db.AlbumChecks(t.Context())
	require.NoError(t, err)
	require.Len(t, checks, 1)
	require.Equal(t, 2, checks[0].Expected.Tracks, "an unavailable server's stale snapshot cannot erase the shared Lidarr scope")
}

func TestAlbumEventsCoalescePerNormalizedMBIDAndKeepNewestPayload(t *testing.T) {
	f := newAlbumFixture(t)
	folder := "/Music/Artist"
	latest := json.RawMessage(`{"album":{"mbId":" \tGROUP\n ","title":"Newest"}}`)
	older := json.RawMessage(`{"album":{"mbId":"group","title":"Older"}}`)
	for _, event := range []store.ArrEvent{
		{Type: "Download", Date: f.at, Payload: latest},
		{Type: "Download", Date: f.at.Add(-time.Minute), Payload: older},
	} {
		require.NoError(t, f.db.SaveLidarrWebhook(t.Context(), f.lidarr, event, []string{folder}))
	}
	events, err := f.db.ArrEvents(t.Context(), f.lidarr.ID)
	require.NoError(t, err)
	require.Len(t, events, 1)
	require.Equal(t, latest, events[0].Payload)
	require.Equal(t, f.at, events[0].Date)
	require.NoError(t, f.db.RecordAlbumRefreshSent(t.Context(), f.plex, folder, f.at, f.at))
	checks, err := f.db.AlbumChecks(t.Context())
	require.NoError(t, err)
	require.Len(t, checks, 1)
	require.Equal(t, "Newest", checks[0].Title)
}
