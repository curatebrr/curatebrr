// SPDX-License-Identifier: GPL-2.0-or-later

package dispatch_test

import (
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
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

type confirmationCatalog struct {
	mu                sync.Mutex
	groups            []string
	retitled          bool
	editions          int
	calls             []string
	artistUnavailable bool
	trackUnavailable  bool
	titleMisses       int
	editionAliases    bool
}

func (p *confirmationCatalog) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.calls = append(p.calls, r.URL.RequestURI())
	items := []map[string]any{}
	switch r.URL.Path {
	case "/identity":
		_, _ = w.Write([]byte(`{"MediaContainer":{"machineIdentifier":"music-server"}}`))
		return
	case "/library/sections/music/all":
		if p.artistUnavailable && r.URL.Query().Get("artist.title") != "" {
			w.WriteHeader(503)
			return
		}
		if r.URL.Query().Get("title") != "" && p.titleMisses > 0 {
			p.titleMisses--
			break
		}
		q := r.URL.Query()
		if q.Get("type") != "9" || q.Get("includeGuids") != "1" || (q.Get("title") == "" && q.Get("artist.title") != "=Artist") {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if !p.retitled || q.Get("artist.title") == "=Artist" {
			for i, group := range p.groups {
				title := "Album " + strconv.Itoa(i)
				if q.Get("title") != "" && q.Get("title") != title {
					continue
				}
				if p.retitled {
					title = "Different Plex title"
				}
				keys := []string{group}
				if p.editions > 0 {
					keys = nil
					for edition := range p.editions {
						keys = append(keys, strconv.Itoa((edition+1)*10))
					}
				}
				if !p.editionAliases {
					slices.Reverse(keys)
				}
				for _, key := range keys {
					item := map[string]any{"ratingKey": key, "type": "album", "title": title, "parentTitle": "Artist", "guid": "mbid://" + group}
					if p.editionAliases {
						alias := "44444444-4444-4444-4444-444444444444"
						if key == "20" {
							alias = "55555555-5555-5555-5555-555555555555"
						}
						item["Guid"] = []map[string]string{{"id": "mbid://" + alias}}
					}
					items = append(items, item)
				}
			}
		}
	default:
		if !strings.HasPrefix(r.URL.Path, "/library/metadata/") || !strings.HasSuffix(r.URL.Path, "/children") {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if p.trackUnavailable && strings.Contains(r.URL.Path, "/10/") {
			w.WriteHeader(503)
			return
		}
		count := 2
		if p.editions > 0 && !strings.Contains(r.URL.Path, "/"+strconv.Itoa(p.editions*10)+"/") {
			count = 1
		}
		for i := range count {
			items = append(items, map[string]any{"ratingKey": "track" + strconv.Itoa(i), "type": "track", "index": i + 1})
		}
	}
	data, err := json.Marshal(map[string]any{"MediaContainer": map[string]any{"size": len(items), "Metadata": items}})
	if err != nil {
		panic(err)
	}
	_, _ = w.Write(data)
}

type reachabilityFixture struct {
	db             *store.Store
	service        *dispatch.Service
	catalog        *confirmationCatalog
	source, server store.Connection
	at             time.Time
}

func newReachabilityFixture(t *testing.T, catalog *confirmationCatalog) reachabilityFixture {
	t.Helper()
	plex := httptest.NewServer(catalog)
	t.Cleanup(plex.Close)
	lidarr := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/api/v1/album", r.URL.Path)
		group := r.URL.Query().Get("foreignAlbumId")
		data, err := json.Marshal([]map[string]any{{"foreignAlbumId": group, "statistics": map[string]int{"totalTrackCount": 2}, "releases": []map[string]string{{"foreignReleaseId": "44444444-4444-4444-4444-444444444444"}, {"foreignReleaseId": "55555555-5555-5555-5555-555555555555"}}}})
		if !assert.NoError(t, err) {
			return
		}
		_, _ = w.Write(data)
	}))
	t.Cleanup(lidarr.Close)
	db, err := storetest.Open(t.Context(), filepath.Join(t.TempDir(), "albums.db"), storetest.BeforeHistory())
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	source, err := db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Refreshes: true}, Kind: "lidarr", Webhook: &store.WebhookCredentials{Username: "test", PasswordHash: "fixture"}, URL: lidarr.URL}, "key")
	require.NoError(t, err)
	server, err := db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Refreshes: true}, Kind: "plex", URL: plex.URL, Libraries: []store.Library{{ID: "music", Type: "artist", Paths: []string{"/Music"}}}, SelectedLibraries: []string{"music"}}, "token")
	require.NoError(t, err)
	anchor := filepath.Join(t.TempDir(), "mounted.bin")
	require.NoError(t, os.WriteFile(anchor, nil, 0o600))
	service := dispatch.New(db, time.Minute, zerolog.Nop(), nil, dispatch.WithAnchorPath(anchor), dispatch.WithAlbumReader(requests.NewMusicLookup(db, zerolog.Nop(), nil, time.Now)))
	return reachabilityFixture{db, service, catalog, source, server, time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)}
}

func (f reachabilityFixture) importAlbums(t *testing.T) {
	t.Helper()
	for i, group := range f.catalog.groups {
		data, err := json.Marshal(map[string]any{"album": map[string]string{"mbId": group, "title": "Album " + strconv.Itoa(i)}, "artist": map[string]string{"name": "Artist", "mbId": "artist"}})
		require.NoError(t, err)
		require.NoError(t, f.db.SaveLidarrWebhook(t.Context(), f.source, store.ArrEvent{Type: "Download", Date: f.at.Add(time.Duration(i-10) * time.Second), Payload: data}, []string{"/Music/Artist"}))
	}
	require.NoError(t, f.db.RecordAlbumRefreshSent(t.Context(), f.server, "/Music/Artist", f.at, f.at))
}

func (f reachabilityFixture) attempt(t *testing.T, at time.Time, albums int) time.Time {
	t.Helper()
	before := len(f.catalog.seen())
	next, err := f.service.CheckAlbums(t.Context(), at)
	require.NoError(t, err)
	calls := f.catalog.seen()[before:]
	require.LessOrEqual(t, len(calls), albums*2, "baseline MusicLibrary uses cached selection; at most two catalog requests per album: %v", calls)
	t.Logf("attempt Plex requests=%d for %d album(s): %v", len(calls), albums, calls)
	return next
}

func TestSharedFolderImportsBothReachAlbumConfirmation(t *testing.T) {
	f := newReachabilityFixture(t, &confirmationCatalog{groups: []string{importedGroup, "33333333-3333-3333-3333-333333333333"}})
	f.importAlbums(t)
	checks, err := f.db.AlbumChecks(t.Context())
	require.NoError(t, err)
	require.Len(t, checks, 2, "each album in the shared folder must owe a check")
	f.attempt(t, f.at, 2)
	rows, err := f.db.AlbumConfirmations(t.Context(), time.Time{})
	require.NoError(t, err)
	require.Len(t, rows, 2)
	require.ElementsMatch(t, f.catalog.groups, []string{rows[0].ReleaseGroupID, rows[1].ReleaseGroupID})
	require.Len(t, f.catalog.seen(), 4)
}

func TestRetitledImportedAlbumConfirmsViaArtistQuery(t *testing.T) {
	f := newReachabilityFixture(t, &confirmationCatalog{groups: []string{importedGroup}, retitled: true})
	f.importAlbums(t)
	next := f.attempt(t, f.at, 1)
	rows, err := f.db.AlbumConfirmations(t.Context(), time.Time{})
	require.NoError(t, err)
	require.Empty(t, rows)
	f.attempt(t, next, 1)
	rows, err = f.db.AlbumConfirmations(t.Context(), time.Time{})
	require.NoError(t, err)
	require.Len(t, rows, 1, "the second readable attempt must find the retitled MBID match")
	require.Contains(t, f.catalog.seen()[1], "artist.title==Artist")
}

func TestAlbumEditionRotationContinuesAfterDailyCadence(t *testing.T) {
	f := newReachabilityFixture(t, &confirmationCatalog{groups: []string{importedGroup}, retitled: true, editions: 3})
	f.importAlbums(t)
	at := f.at
	for attempt := range 6 {
		at = f.attempt(t, at, 1)
		rows, err := f.db.AlbumConfirmations(t.Context(), time.Time{})
		require.NoError(t, err)
		if attempt < 5 {
			require.Empty(t, rows)
		} else {
			require.Len(t, rows, 1)
		}
	}
}

func (p *confirmationCatalog) seen() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.calls...)
}

func TestArtistScopedAlbumQueryDoesNotConfirmConflictingMBID(t *testing.T) {
	f := newReachabilityFixture(t, &confirmationCatalog{groups: []string{importedGroup}})
	f.importAlbums(t)
	f.catalog.mu.Lock()
	f.catalog.groups = []string{"33333333-3333-3333-3333-333333333333"}
	f.catalog.mu.Unlock()
	at := f.at
	for range 2 {
		before := len(f.catalog.seen())
		next, err := f.service.CheckAlbums(t.Context(), at)
		require.Error(t, err)
		require.LessOrEqual(t, len(f.catalog.seen())-before, 2)
		at = next
	}
	rows, err := f.db.AlbumConfirmations(t.Context(), time.Time{})
	require.NoError(t, err)
	require.Empty(t, rows)
}

func TestAlbumReadWithoutArtistUsesTitleOnOddAttempt(t *testing.T) {
	f := newReachabilityFixture(t, &confirmationCatalog{groups: []string{importedGroup}})
	f.importAlbums(t)
	checks, err := f.db.AlbumChecks(t.Context())
	require.NoError(t, err)
	check := checks[0]
	check.ArtistName, check.Attempts = "", 1
	observed, complete, _, err := requests.NewMusicLookup(f.db, zerolog.Nop(), nil, time.Now).AlbumTracks(t.Context(), f.server, "token", check, store.AlbumScope{Tracks: 2})
	require.NoError(t, err)
	require.True(t, complete)
	require.Equal(t, 2, observed)
	calls := f.catalog.seen()
	require.Len(t, calls, 2)
	require.Contains(t, calls[0], "title=Album+0")
	require.NotContains(t, calls[0], "artist.title")
}

func TestUnavailableEditionDoesNotStallAlbumRotation(t *testing.T) {
	f := newReachabilityFixture(t, &confirmationCatalog{groups: []string{importedGroup}, editions: 2, trackUnavailable: true})
	f.importAlbums(t)
	at := f.at
	for attempt := range 5 {
		before := len(f.catalog.seen())
		next, err := f.service.CheckAlbums(t.Context(), at)
		if attempt < 4 {
			require.Error(t, err)
			require.Equal(t, at.Add(time.Hour), next)
		} else {
			require.NoError(t, err)
		}
		require.Equal(t, 2, len(f.catalog.seen())-before)
		rows, readErr := f.db.AlbumConfirmations(t.Context(), time.Time{})
		require.NoError(t, readErr)
		if attempt < 4 {
			require.Empty(t, rows)
		} else {
			require.Len(t, rows, 1, "complete edition must be reached after unavailable track reads")
		}
		at = next
	}
}

func TestConfirmedAlbumLinkUsesAcceptedQueryAndEdition(t *testing.T) {
	for _, retitled := range []bool{true, false} {
		t.Run(strconv.FormatBool(retitled), func(t *testing.T) {
			f := newReachabilityFixture(t, &confirmationCatalog{groups: []string{importedGroup}, retitled: retitled, editions: 2, editionAliases: true})
			f.importAlbums(t)
			at := f.at
			for range 4 {
				at = f.attempt(t, at, 1)
			}
			rows, err := f.db.AlbumConfirmations(t.Context(), time.Time{})
			require.NoError(t, err)
			require.Len(t, rows, 1)
			before := len(f.catalog.seen())
			query := url.Values{"connectionId": {f.server.ID}, "lidarrId": {f.source.ID}, "identity": {importedGroup}}
			w := httptest.NewRecorder()
			requests.New(f.db, zerolog.Nop(), nil).OpenActivity(w, httptest.NewRequestWithContext(t.Context(), "GET", "/api/activity/open?"+query.Encode(), nil))
			require.LessOrEqual(t, len(f.catalog.seen())-before, 2, "one catalog read plus server identity")
			require.Equal(t, http.StatusFound, w.Code, w.Body.String())
			require.Contains(t, w.Header().Get("Location"), "%2Flibrary%2Fmetadata%2F20", "link must open the complete edition")
		})
	}
}
