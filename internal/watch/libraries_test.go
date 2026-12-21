// SPDX-License-Identifier: GPL-2.0-or-later

package watch

import (
	"fmt"
	"net/http"
	"net/url"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/store"
)

func TestLibraryCounts(t *testing.T) {
	for _, tc := range []struct {
		name, server, library string
		totals                map[string]string
		want                  map[string]*int64
	}{
		{"movies including zero", "plex", "movie", map[string]string{"1": "0"}, map[string]*int64{"movie": new(int64(0))}},
		{"TV with missing total", "plex", "show", map[string]string{"2": "18", "3": "", "4": "400"}, map[string]*int64{"series": new(int64(18)), "season": nil, "episode": new(int64(400))}},
		{"music", "plex", "artist", map[string]string{"8": "30", "9": "40", "10": "700"}, map[string]*int64{"artist": new(int64(30)), "album": new(int64(40)), "track": new(int64(700))}},
		{"mixed video with estimate", "silo", "mixed", map[string]string{"movie": "0", "series": "22", "episode": "estimate"}, map[string]*int64{"movie": new(int64(0)), "series": new(int64(22)), "season": nil, "episode": nil}},
		{"no music scope", "silo", "music", nil, map[string]*int64{"artist": nil, "album": nil, "track": nil}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var reads atomic.Int32
			s, id := recentService(t, func(w http.ResponseWriter, r *http.Request) {
				reads.Add(1)
				assert.Equal(t, http.MethodGet, r.Method)
				q := r.URL.Query()
				kind := q.Get("type")
				value, ok := tc.totals[kind]
				assert.True(t, ok, kind)
				if tc.server == "plex" {
					assert.Equal(t, "/library/sections/selected/all", r.URL.Path)
					assert.Equal(t, url.Values{"type": {kind}, "X-Plex-Container-Start": {"0"}, "X-Plex-Container-Size": {"0"}}, q)
					if value == "" {
						_, _ = fmt.Fprint(w, `{"MediaContainer":{"size":0}}`)
					} else {
						_, _ = fmt.Fprintf(w, `{"MediaContainer":{"size":0,"totalSize":%s}}`, value)
					}
					return
				}
				assert.Equal(t, "/api/v2/catalog", r.URL.Path)
				assert.Equal(t, url.Values{"type": {kind}, "library_id": {"selected"}, "limit": {"1"}, "skip_total": {"false"}}, q)
				if value == "estimate" {
					_, _ = fmt.Fprint(w, `{"total":123,"total_exact":false}`)
				} else {
					_, _ = fmt.Fprintf(w, `{"total":%s,"total_exact":true,"page":{"has_more":true,"next_cursor":"unused"}}`, value)
				}
			}, tc.library)
			if tc.server == "silo" {
				id = siloConnection(t, s).ID
			}
			got, err := s.LibraryCounts(t.Context(), id)
			require.NoError(t, err)
			assert.Equal(t, []LibraryCount{{ID: "selected", Counts: tc.want}}, got.Items)
			assert.EqualValues(t, len(tc.totals), reads.Load())
		})
	}
}

func siloConnection(t *testing.T, s *Service) store.Connection {
	t.Helper()
	all, err := s.db.Connections(t.Context())
	require.NoError(t, err)
	for _, c := range all {
		if c.Kind == "silo" {
			return c
		}
	}
	t.Fatal("missing Silo fixture")
	return store.Connection{}
}

func TestLibraryCountsCacheAndRetry(t *testing.T) {
	var plexReads, siloReads atomic.Int32
	s, plexID := recentService(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v2/catalog" {
			if siloReads.Add(1) == 1 {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			_, _ = fmt.Fprint(w, `{"total":9,"total_exact":true}`)
		} else {
			_, _ = fmt.Fprintf(w, `{"MediaContainer":{"size":0,"totalSize":%d}}`, plexReads.Add(1))
		}
	}, "movie")
	ctx := t.Context()
	now := time.Now().UTC()
	s.now = func() time.Time { return now }
	silo := siloConnection(t, s)
	_, err := s.LibraryCounts(ctx, silo.ID)
	require.Error(t, err)
	first, err := s.LibraryCounts(ctx, plexID)
	require.NoError(t, err)
	recovered, err := s.LibraryCounts(ctx, silo.ID)
	require.NoError(t, err)
	require.Equal(t, new(int64(9)), recovered.Items[0].Counts["movie"])
	now = now.Add(4 * time.Minute)
	second, err := s.LibraryCounts(ctx, plexID)
	require.NoError(t, err)
	assert.Equal(t, first, second)
	assert.EqualValues(t, 1, plexReads.Load())
	silo.SelectedLibraries = nil
	_, err = s.db.UpdateConnection(ctx, silo, nil)
	require.NoError(t, err)
	empty, err := s.LibraryCounts(ctx, silo.ID)
	require.NoError(t, err)
	assert.Equal(t, []LibraryCount{}, empty.Items)
	assert.EqualValues(t, 2, siloReads.Load())
	now = now.Add(time.Minute)
	fresh, err := s.LibraryCounts(ctx, plexID)
	require.NoError(t, err)
	assert.Equal(t, now, fresh.CountedAt)
	assert.Equal(t, new(int64(2)), fresh.Items[0].Counts["movie"])
}
