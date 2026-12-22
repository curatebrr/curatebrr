// SPDX-License-Identifier: GPL-2.0-or-later

package dispatch_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/dispatch"
	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/requests"
	"github.com/curatebrr/curatebrr/internal/store"
	"github.com/curatebrr/curatebrr/internal/store/storetest"
)

// The source-derived import fixture names album 22222222-... "Album" by
// "Artist", with two track files in /Music/Artist/Album.
const importedGroup = "22222222-2222-2222-2222-222222222222"

// albumPlex is a Plex music server whose catalog the test changes between
// passes. It records every request so tests can count them.
type albumPlex struct {
	mu         sync.Mutex
	present    bool
	guid       string
	secondGUID string
	tracks     int
	requests   []string
}

func (p *albumPlex) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.requests = append(p.requests, r.URL.Path+"?"+r.URL.RawQuery)
	write := func(items []map[string]any) {
		_ = json.NewEncoder(w).Encode(map[string]any{"MediaContainer": map[string]any{"size": len(items), "Metadata": items}})
	}
	switch r.URL.Path {
	case "/library/sections/music/refresh":
		w.WriteHeader(http.StatusOK)
	case "/library/sections/music/all":
		items := []map[string]any{
			// The title filter also matches other artists' albums of that name.
			{"ratingKey": "other", "type": "album", "title": "Album", "parentTitle": "Someone Else"},
		}
		if p.present {
			items = append(items, map[string]any{"ratingKey": "album", "guid": p.guid, "type": "album", "title": "Album", "parentTitle": "Artist",
				"Guid": []map[string]string{{"id": "mbid://44444444-4444-4444-4444-444444444444"}}})
		}
		if p.secondGUID != "" {
			items = append(items, map[string]any{"ratingKey": "second-album", "guid": p.secondGUID, "type": "album", "title": "Album", "parentTitle": "Artist", "Guid": []map[string]string{{"id": "mbid://44444444-4444-4444-4444-444444444444"}}})
		}
		write(items)
	case "/library/metadata/album/children":
		items := make([]map[string]any, 0, p.tracks)
		for i := range p.tracks {
			items = append(items, map[string]any{"ratingKey": "track" + strconv.Itoa(i), "type": "track", "index": i + 1, "parentIndex": 1})
		}
		write(items)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func (p *albumPlex) seen() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.requests...)
}

type albumFixture struct {
	db      *store.Store
	plex    *albumPlex
	service *dispatch.Service
	now     time.Time
	lidarr  atomic.Int32
}

// newAlbumFixture stores the source-derived Lidarr import, as the webhook route
// does (internal/api/lidarr_test.go), and sends its quiet folder refresh to Plex.
func newAlbumFixture(t *testing.T, present bool, tracks int, options ...store.Option) *albumFixture {
	t.Helper()
	f := &albumFixture{plex: &albumPlex{present: present, tracks: tracks}}
	plex := httptest.NewServer(f.plex)
	t.Cleanup(plex.Close)
	lidarr := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/api/v1/album", r.URL.Path)
		assert.Equal(t, importedGroup, r.URL.Query().Get("foreignAlbumId"))
		f.lidarr.Add(1)
		_ = json.NewEncoder(w).Encode([]map[string]any{{"id": 8, "title": "Album", "foreignAlbumId": importedGroup,
			"statistics": map[string]int{"totalTrackCount": 2},
			"releases":   []map[string]any{{"foreignReleaseId": "44444444-4444-4444-4444-444444444444", "trackCount": 2, "monitored": true}}}})
	}))
	t.Cleanup(lidarr.Close)
	db, err := storetest.Open(t.Context(), filepath.Join(t.TempDir(), "albums.db"), options...)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	f.db = db
	_, err = db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Refreshes: true}, Kind: "plex", URL: plex.URL,
		Libraries: []store.Library{{ID: "music", Type: "artist", Paths: []string{"/Music"}}}, SelectedLibraries: []string{"music"}}, "plex-token")
	require.NoError(t, err)
	source, err := db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Refreshes: true}, Kind: "lidarr", Webhook: &store.WebhookCredentials{Username: "test", PasswordHash: "fixture"}, URL: lidarr.URL}, "lidarr-token")
	require.NoError(t, err)
	payload, err := os.ReadFile(filepath.Join("..", "api", "testdata", "lidarr", "import.source-derived.json"))
	require.NoError(t, err)
	event := store.ArrEvent{Type: "Download", Date: time.Now().UTC(), Payload: payload}
	require.NoError(t, db.SaveLidarrWebhook(t.Context(), source, event, []string{"/Music/Artist/Album"}))

	anchor := filepath.Join(t.TempDir(), "mounted.bin")
	require.NoError(t, os.WriteFile(anchor, nil, 0o600))
	f.now = time.Now().UTC().Add(2 * time.Minute)
	f.service = dispatch.New(db, 2*time.Minute, zerolog.Nop(), nil, dispatch.WithAnchorPath(anchor),
		dispatch.WithClock(func() time.Time { return f.now }), dispatch.WithAlbumReader(requests.NewMusicLookup(db, zerolog.Nop(), nil, time.Now)))
	require.NoError(t, f.service.Dispatch(t.Context(), f.now))
	require.Equal(t, []string{"/library/sections/music/refresh?path=%2FMusic%2FArtist%2FAlbum"}, f.plex.seen())
	return f
}

func (f *albumFixture) confirmations(t *testing.T) []store.AlbumConfirmation {
	t.Helper()
	rows, err := f.db.AlbumConfirmations(t.Context(), time.Time{})
	require.NoError(t, err)
	return rows
}

func TestImportedAlbumConfirmsAfterOneQuietPeriod(t *testing.T) {
	f := newAlbumFixture(t, true, 2)
	next, err := f.service.CheckAlbums(t.Context(), f.now.Add(time.Minute))
	require.NoError(t, err)
	require.Equal(t, f.now.Add(2*time.Minute), next, "Plex gets one quiet period to scan the folder")
	require.Len(t, f.plex.seen(), 1)

	read := f.now.Add(2 * time.Minute)
	next, err = f.service.CheckAlbums(t.Context(), read)
	require.NoError(t, err)
	require.True(t, next.IsZero(), "nothing more is owed")
	require.Len(t, f.confirmations(t), 1)
	row := f.confirmations(t)[0]
	require.Equal(t, importedGroup, row.ReleaseGroupID)
	require.Equal(t, "Artist", row.ArtistName)
	require.Equal(t, "Album", row.Title)
	require.Equal(t, "music", row.LibraryID)
	require.Equal(t, read, row.ConfirmedAt)
	require.Equal(t, 2, row.ObservedTracks)
	require.Equal(t, 2, row.ExpectedTracks)
	require.Equal(t, []string{
		"/library/sections/music/refresh?path=%2FMusic%2FArtist%2FAlbum",
		"/library/sections/music/all?X-Plex-Container-Size=500&includeGuids=1&title=Album&type=9",
		"/library/metadata/album/children?X-Plex-Container-Size=500&includeGuids=1",
	}, f.plex.seen(), "one album read and its track read follow the refresh")
	require.EqualValues(t, 1, f.lidarr.Load())

	_, err = f.service.CheckAlbums(t.Context(), read.Add(2*time.Hour))
	require.NoError(t, err)
	require.Len(t, f.plex.seen(), 3, "a confirmed album is not read again")
}

func TestImportedAlbumMissingFromPlexConfirmsOnALaterPass(t *testing.T) {
	f := newAlbumFixture(t, false, 2)
	first := f.now.Add(2 * time.Minute)
	next, err := f.service.CheckAlbums(t.Context(), first)
	require.NoError(t, err)
	require.Empty(t, f.confirmations(t), "an album Plex has not listed yet writes nothing")
	require.Equal(t, first.Add(time.Hour), next, "the next pass reads it again")

	f.plex.mu.Lock()
	f.plex.present = true
	f.plex.mu.Unlock()
	_, err = f.service.CheckAlbums(t.Context(), next)
	require.NoError(t, err)
	rows := f.confirmations(t)
	require.Len(t, rows, 1)
	require.Equal(t, next, rows[0].ConfirmedAt, "the first pass that finds it complete dates it")
	require.EqualValues(t, 1, f.lidarr.Load(), "Lidarr's scope is read once per import")
}

func albumCheck(t *testing.T, f *albumFixture) store.AlbumCheck {
	t.Helper()
	checks, err := f.db.AlbumChecks(t.Context())
	require.NoError(t, err)
	require.Len(t, checks, 1)
	return checks[0]
}

func TestAlbumReadStopsAtAnExactMBIDBeforeTheNextPage(t *testing.T) {
	f := newAlbumFixture(t, true, 2)
	var count atomic.Int32
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		count.Add(1)
		if r.URL.Path == "/library/sections/music/all" {
			offset, key, id := 0, "album", importedGroup
			if r.URL.Query().Get("X-Plex-Container-Start") == "1" {
				offset, key, id = 1, "other", "other"
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"MediaContainer": map[string]any{"size": 1, "offset": offset, "totalSize": 2, "Metadata": []map[string]any{{"ratingKey": key, "type": "album", "title": "Album", "guid": "mbid://" + id}}}})
		} else {
			_ = json.NewEncoder(w).Encode(map[string]any{"MediaContainer": map[string]any{"size": 2, "Metadata": []map[string]any{{"ratingKey": "t1", "type": "track", "index": 1}, {"ratingKey": "t2", "type": "track", "index": 2}}}})
		}
	}))
	t.Cleanup(remote.Close)
	c, err := f.db.CreateConnection(t.Context(), store.Connection{Kind: "plex", Uses: &groups.Uses{Refreshes: true}, URL: remote.URL, Libraries: []store.Library{{ID: "music", Type: "artist", Paths: []string{"/Music"}}}, SelectedLibraries: []string{"music"}}, "token")
	require.NoError(t, err)
	observed, complete, _, err := requests.NewMusicLookup(f.db, zerolog.Nop(), nil, time.Now).AlbumTracks(t.Context(), c, "token", albumCheck(t, f), store.AlbumScope{Tracks: 2})
	require.NoError(t, err)
	require.True(t, complete)
	require.Equal(t, 2, observed)
	require.EqualValues(t, 2, count.Load(), "the refresh plus two reads stays within baseline + 2")
}

func TestAlbumReadFailsClosedWhenPagingWouldExceedBudget(t *testing.T) {
	f := newAlbumFixture(t, true, 2)
	var count atomic.Int32
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		count.Add(1)
		offset := 0
		if r.URL.Query().Get("X-Plex-Container-Start") == "1" {
			offset = 1
		}
		items := []map[string]any{{"ratingKey": "album", "type": "album", "title": "Album", "parentTitle": "Artist"}}
		_ = json.NewEncoder(w).Encode(map[string]any{"MediaContainer": map[string]any{"size": 1, "offset": offset, "totalSize": 3, "Metadata": items}})
	}))
	t.Cleanup(remote.Close)
	c, err := f.db.CreateConnection(t.Context(), store.Connection{Kind: "plex", Uses: &groups.Uses{Refreshes: true}, URL: remote.URL, Libraries: []store.Library{{ID: "music", Type: "artist", Paths: []string{"/Music"}}}, SelectedLibraries: []string{"music"}}, "token")
	require.NoError(t, err)
	_, complete, _, err := requests.NewMusicLookup(f.db, zerolog.Nop(), nil, time.Now).AlbumTracks(t.Context(), c, "token", albumCheck(t, f), store.AlbumScope{Tracks: 2})
	require.Error(t, err)
	require.False(t, complete)
	require.LessOrEqual(t, count.Load(), int32(2))
}

func TestAlbumReadChoosesTheLongestMappedRoot(t *testing.T) {
	f := newAlbumFixture(t, true, 2)
	var paths []string
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		items := []map[string]any{{"ratingKey": "album", "type": "album", "title": "Album", "guid": "mbid://" + importedGroup}}
		if r.URL.Path == "/library/metadata/album/children" {
			items = []map[string]any{{"ratingKey": "t1", "type": "track", "index": 1}, {"ratingKey": "t2", "type": "track", "index": 2}}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"MediaContainer": map[string]any{"size": len(items), "Metadata": items}})
	}))
	t.Cleanup(remote.Close)
	c, err := f.db.CreateConnection(t.Context(), store.Connection{Kind: "plex", Uses: &groups.Uses{Refreshes: true}, URL: remote.URL, Mapping: store.PathMapping{From: "/Music", To: "/mapped/Music"}, Libraries: []store.Library{{ID: "outer", Type: "artist", Paths: []string{"/mapped"}}, {ID: "inner", Type: "artist", Paths: []string{"/mapped/Music"}}}, SelectedLibraries: []string{"outer", "inner"}}, "token")
	require.NoError(t, err)
	observed, complete, _, err := requests.NewMusicLookup(f.db, zerolog.Nop(), nil, time.Now).AlbumTracks(t.Context(), c, "token", albumCheck(t, f), store.AlbumScope{Tracks: 2})
	require.NoError(t, err)
	require.True(t, complete)
	require.Equal(t, 2, observed)
	require.Equal(t, []string{"/library/sections/inner/all", "/library/metadata/album/children"}, paths)
}
