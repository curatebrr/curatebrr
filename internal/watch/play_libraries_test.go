// SPDX-License-Identifier: GPL-2.0-or-later

package watch

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/store"
)

func TestPlayLibraryBackfill(t *testing.T) {
	for _, kind := range []string{"plex", "silo"} {
		t.Run(kind, func(t *testing.T) {
			ctx := t.Context()
			var offline, renamed atomic.Bool
			var reads atomic.Int32
			s, id := recentService(t, func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, http.MethodGet, r.Method)
				name := "Films"
				if renamed.Load() {
					name = "Cinema"
				}
				switch r.URL.Path {
				case "/identity":
					_, _ = fmt.Fprint(w, `{"MediaContainer":{"machineIdentifier":"installation"}}`)
				case "/api/v2/system/identity":
					_, _ = fmt.Fprint(w, `{"server_id":"installation"}`)
				case "/library/sections":
					_, _ = fmt.Fprintf(w, `{"MediaContainer":{"Directory":[{"key":"7","title":%q}]}}`, name)
				case "/api/v2/libraries":
					_, _ = fmt.Fprintf(w, `{"items":[{"id":"7","name":%q}]}`, name)
				case "/library/metadata/10,99", "/library/metadata/99":
					reads.Add(1)
					w.WriteHeader(http.StatusNotFound)
				case "/library/metadata/10":
					if offline.Load() {
						w.WriteHeader(http.StatusServiceUnavailable)
						return
					}
					reads.Add(1)
					_, _ = fmt.Fprint(w, `{"MediaContainer":{"Metadata":[{"ratingKey":"10","librarySectionID":7,"librarySectionTitle":"Old"}]}}`)
				case "/api/v2/catalog/items/10":
					if offline.Load() {
						w.WriteHeader(http.StatusServiceUnavailable)
						return
					}
					reads.Add(1)
					_, _ = fmt.Fprint(w, `{"folder_paths":["/media/films/Title"]}`)
				case "/api/v2/catalog/items/99":
					reads.Add(1)
					w.WriteHeader(http.StatusNotFound)
				default:
					t.Errorf("unexpected request %s", r.URL.Path)
					w.WriteHeader(http.StatusBadRequest)
				}
			}, "movie")
			s.siloInterval = 0
			if kind == "silo" {
				id = siloConnection(t, s).ID
			}
			c, err := s.db.Connection(ctx, id)
			require.NoError(t, err)
			c.Libraries = append(c.Libraries, store.Library{ID: "7", Name: "Old", Paths: []string{"/media/films"}})
			c, err = s.db.UpdateConnection(ctx, c, nil)
			require.NoError(t, err)
			seed := func(server, native string, item *string, known bool) {
				p := store.Play{ServerKind: kind, ServerID: server, NativeID: native, NativeItemID: item, Source: "silo", StartedAt: "2026-12-10T10:00:00.000000000Z", EndedAt: "2026-12-10T11:00:00.000000000Z"}
				if kind == "plex" {
					p.Source = "recorder"
				}
				if known {
					p.LibraryID, p.LibraryName = new("8"), new("Original")
				}
				require.NoError(t, s.db.SaveWatchPage(ctx, c, server, []store.ViewerPlay{{Play: p, Viewer: store.Viewer{NativeID: "u", Name: "Viewer"}}}, nil, true))
			}
			require.NoError(t, s.db.BeginWatchSync(ctx, c, "installation"))
			seed("old-installation", "other", new("10"), false)
			seed("installation", "existing", new("10"), true)
			seed("installation", "gone", new("99"), false)
			seed("installation", "first", new("10"), false)
			item := new("10")
			if kind == "plex" {
				item = nil
			}
			seed("installation", "session:with:colon:10:1796896800", item, false)
			before, err := s.db.Plays(ctx, 10, nil)
			require.NoError(t, err)
			pass := &libraryPass{}
			offline.Store(true)
			require.Error(t, s.fillPlayLibraries(ctx, id, pass))
			offline.Store(false)
			reads.Store(0)
			require.NoError(t, s.fillPlayLibraries(ctx, id, pass))
			for i, p := range before {
				if p.NativeID == "first" || p.NativeID == "session:with:colon:10:1796896800" {
					before[i].LibraryID, before[i].LibraryName = new("7"), new("Films")
				}
			}
			renamed.Store(true)
			require.NoError(t, s.fillPlayLibraries(ctx, id, pass))
			after, err := s.db.Plays(ctx, 10, nil)
			require.NoError(t, err)
			assert.Equal(t, before, after)
			want := int32(3)
			if kind == "silo" {
				want = 2
			}
			assert.Equal(t, want, reads.Load())
			seed("installation", "later", new("10"), false)
			require.NoError(t, s.fillPlayLibraries(ctx, id, pass))
			assert.Equal(t, want+1, reads.Load())
			stats, err := s.db.WatchStats(ctx, store.StatsQuery{Period: "all", Show: "plays", Location: time.UTC})
			require.NoError(t, err)
			require.Len(t, stats.Leaderboards.Libraries, 3, "the old installation is outside the selected playback history")
			assert.Equal(t, new("Cinema"), stats.Leaderboards.Libraries[0].Name)
			assert.Equal(t, 3, stats.Leaderboards.Libraries[0].Plays)
		})
	}
}

func TestUnmatchedSiloItemIsNotReread(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
	}{
		{name: "outside every library", status: http.StatusOK, body: `{"folder_paths":["/elsewhere/Title"]}`},
		{name: "client error", status: http.StatusBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			var reads atomic.Int32
			s, _ := recentService(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/v2/system/identity":
					_, _ = fmt.Fprint(w, `{"server_id":"installation"}`)
				case "/api/v2/libraries":
					_, _ = fmt.Fprint(w, `{"items":[{"id":"7","name":"Films"}]}`)
				case "/api/v2/catalog/items/10":
					reads.Add(1)
					w.WriteHeader(tc.status)
					_, _ = fmt.Fprint(w, tc.body)
				default:
					w.WriteHeader(http.StatusNotFound)
				}
			}, "movie")
			s.siloInterval = 0
			c := siloConnection(t, s)
			c.Libraries = append(c.Libraries, store.Library{ID: "7", Name: "Films", Paths: []string{"/media/films"}})
			c, err := s.db.UpdateConnection(ctx, c, nil)
			require.NoError(t, err)
			p := store.Play{ServerKind: "silo", ServerID: "installation", NativeID: "play", NativeItemID: new("10"), Source: "silo", StartedAt: "2026-12-10T10:00:00.000000000Z", EndedAt: "2026-12-10T11:00:00.000000000Z"}
			require.NoError(t, s.db.SaveWatchPage(ctx, c, "installation", []store.ViewerPlay{{Play: p, Viewer: store.Viewer{NativeID: "u", Name: "Viewer"}}}, nil, true))
			pass := &libraryPass{}
			for range 3 {
				require.NoError(t, s.fillPlayLibraries(ctx, c.ID, pass))
			}
			assert.Equal(t, int32(1), reads.Load())
		})
	}
}

func TestGarbledSiloItemIsReread(t *testing.T) {
	ctx := t.Context()
	var reads atomic.Int32
	s, _ := recentService(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/system/identity":
			_, _ = fmt.Fprint(w, `{"server_id":"installation"}`)
		case "/api/v2/libraries":
			_, _ = fmt.Fprint(w, `{"items":[{"id":"7","name":"Films"}]}`)
		case "/api/v2/catalog/items/10":
			if reads.Add(1) == 1 {
				_, _ = fmt.Fprint(w, `not-json`)
				return
			}
			_, _ = fmt.Fprint(w, `{"folder_paths":["/media/films/Title"]}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}, "movie")
	s.siloInterval = 0
	c := siloConnection(t, s)
	c.Libraries = append(c.Libraries, store.Library{ID: "7", Name: "Films", Paths: []string{"/media/films"}})
	c, err := s.db.UpdateConnection(ctx, c, nil)
	require.NoError(t, err)
	p := store.Play{ServerKind: "silo", ServerID: "installation", NativeID: "play", NativeItemID: new("10"), Source: "silo", StartedAt: "2026-12-10T10:00:00.000000000Z", EndedAt: "2026-12-10T11:00:00.000000000Z"}
	require.NoError(t, s.db.SaveWatchPage(ctx, c, "installation", []store.ViewerPlay{{Play: p, Viewer: store.Viewer{NativeID: "u", Name: "Viewer"}}}, nil, true))
	pass := &libraryPass{}
	_ = s.fillPlayLibraries(ctx, c.ID, pass)
	require.NoError(t, s.fillPlayLibraries(ctx, c.ID, pass))
	plays, err := s.db.Plays(ctx, 10, nil)
	require.NoError(t, err)
	require.Len(t, plays, 1)
	assert.Equal(t, new("7"), plays[0].LibraryID)
}

func TestPlexBackfillReadsSmallBatches(t *testing.T) {
	ctx := t.Context()
	var largest atomic.Int64
	s, id := recentService(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/identity":
			_, _ = fmt.Fprint(w, `{"MediaContainer":{"machineIdentifier":"installation"}}`)
		case r.URL.Path == "/library/sections":
			_, _ = fmt.Fprint(w, `{"MediaContainer":{"Directory":[{"key":"7","title":"Films"}]}}`)
		case strings.HasPrefix(r.URL.Path, "/library/metadata/"):
			keys := strings.Split(strings.TrimPrefix(r.URL.Path, "/library/metadata/"), ",")
			if n := int64(len(keys)); n > largest.Load() {
				largest.Store(n)
			}
			items := make([]string, len(keys))
			for i, key := range keys {
				items[i] = fmt.Sprintf(`{"ratingKey":%q,"librarySectionID":7,"librarySectionTitle":"Films"}`, key)
			}
			_, _ = fmt.Fprintf(w, `{"MediaContainer":{"Metadata":[%s]}}`, strings.Join(items, ","))
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
			w.WriteHeader(http.StatusBadRequest)
		}
	}, "movie")
	c, err := s.db.Connection(ctx, id)
	require.NoError(t, err)
	// Plex answered 100 keys in about 4 seconds and 500 in 23 seconds, past the 15-second timeout.
	const plays = 157
	for i := range plays {
		p := store.Play{ServerKind: "plex", ServerID: "installation", NativeID: fmt.Sprintf("play-%d", i), NativeItemID: new(strconv.Itoa(1000 + i)), Source: "recorder", StartedAt: "2026-12-10T10:00:00.000000000Z", EndedAt: "2026-12-10T11:00:00.000000000Z"}
		require.NoError(t, s.db.SaveWatchPage(ctx, c, "installation", []store.ViewerPlay{{Play: p, Viewer: store.Viewer{NativeID: "u", Name: "Viewer"}}}, nil, true))
	}
	require.NoError(t, s.fillPlayLibraries(ctx, id, &libraryPass{}))
	assert.LessOrEqual(t, largest.Load(), int64(50))
	gaps, err := s.db.PlayLibraryGaps(ctx, "plex", "installation")
	require.NoError(t, err)
	assert.Empty(t, gaps)
}
