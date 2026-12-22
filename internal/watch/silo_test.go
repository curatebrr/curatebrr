// SPDX-License-Identifier: GPL-2.0-or-later

package watch

import (
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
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

func historyEntry(id string, minute int) silo.HistoryEntry {
	ended := time.Date(2026, 12, 5, 12, minute, 0, 0, time.UTC)
	return silo.HistoryEntry{SessionID: id, UserID: "u", Username: "account", ProfileID: "p", ProfileName: "Viewer", MediaItemID: "movie-tmdb-12", MediaTitle: "Movie", MediaType: "movie", StartedAt: ended.Add(-time.Minute).Format(time.RFC3339), EndedAt: ended.Format(time.RFC3339), WatchedSeconds: new(float64(0)), Completed: new(false)}
}

func TestSiloSyncPagingOverlapIdentityAndRecovery(t *testing.T) {
	for _, scenario := range []string{"overlap", "identity", "page failure", "unavailable", "capabilities 404", "invalid capability", "stale connection"} {
		t.Run(scenario, func(t *testing.T) {
			serverID := "server-one"
			capabilityStatus := 200
			available := true
			failPage := false
			phase := 0
			if scenario == "capabilities 404" {
				capabilityStatus = 404
			}
			if scenario == "unavailable" {
				available = false
			}
			var reads, after, cursors []string
			var db *store.Store
			var connection store.Connection
			remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, "Bearer history-key", r.Header.Get("Authorization"))
				var value any
				switch r.URL.Path {
				case "/api/v2/system/identity":
					value = map[string]string{"server_id": serverID}
				case "/api/v2/admin/playback-history/capabilities":
					w.WriteHeader(capabilityStatus)
					if scenario == "invalid capability" {
						value = map[string]string{"state": "unknown"}
					} else {
						value = map[string]bool{"available": available}
					}
				case "/api/v2/admin/playback-history":
					reads = append(reads, r.URL.RawQuery)
					after = append(after, r.URL.Query().Get("ended_after"))
					cursor := r.URL.Query().Get("cursor")
					cursors = append(cursors, cursor)
					assert.Equal(t, "200", r.URL.Query().Get("limit"))
					if failPage && cursor != "" {
						w.WriteHeader(503)
						return
					}
					if scenario == "stale connection" {
						var err error
						connection.URL = "http://changed.test"
						connection, err = db.UpdateConnection(t.Context(), connection, nil)
						assert.NoError(t, err)
					}
					entries := []silo.HistoryEntry{historyEntry("newest", 3), historyEntry("middle", 2)}
					entries[0].LibraryID, entries[0].LibraryName = "17", "Movies"
					more := true
					next := "page-two"
					if cursor != "" {
						entries = []silo.HistoryEntry{historyEntry("oldest", 1)}
						more = false
						next = ""
					}
					if phase == 1 && cursor == "" {
						entries = append([]silo.HistoryEntry{historyEntry("new-play", 4)}, entries...)
					}
					value = map[string]any{"items": entries, "page": map[string]any{"has_more": more, "next_cursor": next}}
				default:
					t.Errorf("unexpected %s", r.URL.Path)
					w.WriteHeader(404)
					return
				}
				assert.NoError(t, json.MarshalWrite(w, value))
			}))
			defer remote.Close()
			var err error
			db, err = storetest.Open(t.Context(), filepath.Join(t.TempDir(), "watch.db"))
			require.NoError(t, err)
			defer func() { require.NoError(t, db.Close()) }()
			connection, err = db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Playback: true}, Kind: "silo", Name: "Silo", URL: remote.URL, ProfileID: "p"}, "history-key")
			require.NoError(t, err)
			service := New(db, zerolog.Nop(), nil, WithSiloReadInterval(0))
			if scenario == "page failure" {
				failPage = true
			}
			err = service.Poll(t.Context(), connection.ID)
			switch scenario {
			case "unavailable":
				require.NoError(t, err)
				state, e := db.WatchSync(t.Context(), connection.ID)
				require.NoError(t, e)
				require.Equal(t, "Silo history unavailable", state.LastStatus)
				require.Empty(t, reads)
				return
			case "invalid capability":
				require.Error(t, err)
				require.Empty(t, reads)
				return
			case "stale connection":
				require.ErrorIs(t, err, store.ErrConnectionChanged)
				plays, e := db.Plays(t.Context(), 500, nil)
				require.NoError(t, e)
				require.Empty(t, plays)
				return
			case "page failure":
				require.Error(t, err)
				state, e := db.WatchSync(t.Context(), connection.ID)
				require.NoError(t, e)
				require.Nil(t, state.BackfilledAt)
				require.NotNil(t, state.Cursor)
				require.Equal(t, "Error", state.LastStatus)
				failPage = false
			default:
				require.NoError(t, err)
			}
			if scenario != "page failure" {
				require.Equal(t, []string{"", "page-two"}, cursors)
			}
			phase = 1
			if scenario == "identity" {
				serverID = "server-two"
			}
			require.NoError(t, service.Poll(t.Context(), connection.ID))
			plays, err := db.Plays(t.Context(), 500, nil)
			require.NoError(t, err)
			expected := 4
			if scenario == "identity" {
				expected = 7
			}
			require.Len(t, plays, expected)
			require.Nil(t, plays[0].LibraryID)
			require.Nil(t, plays[0].LibraryName)
			require.Equal(t, new("17"), plays[1].LibraryID)
			require.Equal(t, new("Movies"), plays[1].LibraryName)
			state, err := db.WatchSync(t.Context(), connection.ID)
			require.NoError(t, err)
			require.NotNil(t, state.BackfilledAt)
			require.Equal(t, "OK", state.LastStatus)
			require.Nil(t, state.LastError)
			if scenario == "identity" || scenario == "page failure" {
				require.Empty(t, after[2])
			} else {
				require.True(t, strings.HasPrefix(after[2], "2026-12-05T11:53:"))
			}
			require.NoError(t, service.Poll(t.Context(), connection.ID))
			plays, err = db.Plays(t.Context(), 500, nil)
			require.NoError(t, err)
			require.Len(t, plays, expected)
		})
	}
}
