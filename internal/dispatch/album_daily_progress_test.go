// SPDX-License-Identifier: GPL-2.0-or-later

package dispatch_test

import (
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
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

type intermittentAlbumCatalog struct {
	inner      *confirmationCatalog
	hide, down atomic.Bool
}

func (f *intermittentAlbumCatalog) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if f.down.Load() && r.URL.Path != "/identity" {
		f.inner.mu.Lock()
		f.inner.calls = append(f.inner.calls, "503 "+r.URL.RequestURI())
		f.inner.mu.Unlock()
		w.WriteHeader(503)
		return
	}
	if f.hide.Load() && r.URL.Path == "/library/sections/music/all" {
		f.inner.mu.Lock()
		f.inner.calls = append(f.inner.calls, "empty "+r.URL.RequestURI())
		f.inner.mu.Unlock()
		_, _ = w.Write([]byte(`{"MediaContainer":{"size":0,"Metadata":[]}}`))
		return
	}
	f.inner.ServeHTTP(w, r)
}

func newIntermittentAlbumFixture(t *testing.T, catalog *confirmationCatalog, handler http.Handler) (reachabilityFixture, string) {
	t.Helper()
	plex := httptest.NewServer(handler)
	t.Cleanup(plex.Close)
	lidarr := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		group := r.URL.Query().Get("foreignAlbumId")
		data, err := json.Marshal([]map[string]any{{"foreignAlbumId": group, "statistics": map[string]int{"totalTrackCount": 2}}})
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
	return reachabilityFixture{db, service, catalog, source, server, time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)}, anchor
}

func TestDailyUnavailableAnswerDoesNotStallRetitledAlbumConfirmation(t *testing.T) {
	for _, test := range []struct {
		outages int
		routes  []string // Each day's readable query route; the last day confirms.
	}{
		{1, []string{"artist"}},
		{2, []string{"title", "artist"}},
	} {
		t.Run(strconv.Itoa(test.outages)+" unavailable answers each day", func(t *testing.T) {
			catalog := &confirmationCatalog{groups: []string{importedGroup}, retitled: true}
			flaky := &intermittentAlbumCatalog{inner: catalog}
			f, _ := newIntermittentAlbumFixture(t, catalog, flaky)
			f.importAlbums(t)
			flaky.hide.Store(true)
			at := f.at
			for range 3 {
				next, err := f.service.CheckAlbums(t.Context(), at)
				require.NoError(t, err)
				at = next
			}
			flaky.hide.Store(false)
			routes := make([]string, 0, len(test.routes))
			for day := range test.routes {
				flaky.down.Store(true)
				for range test.outages {
					next, err := f.service.CheckAlbums(t.Context(), at)
					require.Error(t, err)
					require.Equal(t, at.Add(time.Hour), next, "unavailable answers retry hourly")
					at = next
				}
				flaky.down.Store(false)
				before := len(catalog.seen())
				next, err := f.service.CheckAlbums(t.Context(), at)
				require.NoError(t, err)
				calls := catalog.seen()[before:]
				require.NotEmpty(t, calls)
				route := "title"
				if strings.Contains(calls[0], "artist.title") {
					route = "artist"
				}
				routes = append(routes, route)
				rows, err := f.db.AlbumConfirmations(t.Context(), time.Time{})
				require.NoError(t, err)
				require.Equal(t, day == len(test.routes)-1, len(rows) > 0, "day %d", day+1)
				at = next
			}
			require.Equal(t, test.routes, routes, "a daily read after unavailable answers rotates its query route")
		})
	}
}

func TestPersistentUnavailableArtistQuerySwitchesAfterTwoHourlyRetries(t *testing.T) {
	f := newReachabilityFixture(t, &confirmationCatalog{groups: []string{importedGroup}, titleMisses: 1, artistUnavailable: true})
	f.importAlbums(t)
	at := f.attempt(t, f.at, 1)
	for retry := range 2 {
		before := len(f.catalog.seen())
		next, err := f.service.CheckAlbums(t.Context(), at)
		require.Error(t, err, "artist route remains unavailable on retry %d", retry+1)
		require.Equal(t, at.Add(time.Hour), next)
		calls := f.catalog.seen()[before:]
		require.Len(t, calls, 1)
		require.Contains(t, calls[0], "artist.title==Artist")
		rows, err := f.db.AlbumConfirmations(t.Context(), time.Time{})
		require.NoError(t, err)
		require.Empty(t, rows)
		at = next
	}
	before := len(f.catalog.seen())
	f.attempt(t, at, 1)
	calls := f.catalog.seen()[before:]
	require.Len(t, calls, 2)
	require.Contains(t, calls[0], "title=Album+0")
	rows, err := f.db.AlbumConfirmations(t.Context(), time.Time{})
	require.NoError(t, err)
	require.Len(t, rows, 1)
}

func TestAlbumUnavailableStreakSurvivesGateMissAndResetsOnReadableAnswer(t *testing.T) {
	catalog := &confirmationCatalog{groups: []string{importedGroup}, retitled: true}
	upstream := &intermittentAlbumCatalog{inner: catalog}
	f, anchor := newIntermittentAlbumFixture(t, catalog, upstream)
	f.importAlbums(t)
	upstream.hide.Store(true)
	at := f.attempt(t, f.at, 1)
	upstream.down.Store(true)
	next, err := f.service.CheckAlbums(t.Context(), at)
	require.Error(t, err)
	require.Equal(t, at.Add(time.Hour), next)
	checks, err := f.db.AlbumChecks(t.Context())
	require.NoError(t, err)
	require.Len(t, checks, 1)
	require.Equal(t, 1, checks[0].Attempts)
	require.Equal(t, 1, checks[0].UnavailableStreak)
	require.Equal(t, 1, checks[0].Reads)

	require.NoError(t, os.Remove(anchor))
	before := len(catalog.seen())
	at, err = f.service.CheckAlbums(t.Context(), next)
	require.NoError(t, err)
	require.Len(t, catalog.seen(), before)
	checks, err = f.db.AlbumChecks(t.Context())
	require.NoError(t, err)
	require.Len(t, checks, 1)
	require.Equal(t, 1, checks[0].Attempts)
	require.Equal(t, 1, checks[0].UnavailableStreak)
	require.Equal(t, 1, checks[0].Reads)
	require.NoError(t, os.WriteFile(anchor, nil, 0o600))

	upstream.down.Store(false)
	at = f.attempt(t, at, 1)
	checks, err = f.db.AlbumChecks(t.Context())
	require.NoError(t, err)
	require.Len(t, checks, 1)
	require.Equal(t, 2, checks[0].Attempts)
	require.Zero(t, checks[0].UnavailableStreak)
	require.Equal(t, 2, checks[0].Reads)

	upstream.down.Store(true)
	for retry := range 2 {
		next, err = f.service.CheckAlbums(t.Context(), at)
		require.Error(t, err)
		require.Equal(t, at.Add(time.Hour), next)
		checks, err = f.db.AlbumChecks(t.Context())
		require.NoError(t, err)
		require.Len(t, checks, 1)
		require.Equal(t, 2, checks[0].Attempts, "unavailable answers detour without keeping progress")
		require.Equal(t, 1+retry, checks[0].UnavailableStreak)
		require.Equal(t, 2, checks[0].Reads)
		at = next
	}
	upstream.down.Store(false)
	upstream.hide.Store(false)
	f.attempt(t, at, 1)
	rows, err := f.db.AlbumConfirmations(t.Context(), time.Time{})
	require.NoError(t, err)
	require.Len(t, rows, 1)
}
