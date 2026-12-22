// SPDX-License-Identifier: GPL-2.0-or-later

package arr_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/arr"
	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
	"github.com/curatebrr/curatebrr/internal/store/storetest"
)

func TestReadyZeroCursorPollsHistoryWithValidDate(t *testing.T) {
	for _, kind := range []string{"radarr", "sonarr"} {
		t.Run(kind, func(t *testing.T) {
			dates := make(chan string, 1)
			remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, "/api/v3/history/since", r.URL.Path)
				dates <- r.URL.Query().Get("date")
				_, _ = w.Write([]byte(`[]`))
			}))
			defer remote.Close()
			db := reviewStore(t)
			c, err := db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Requests: true, Refreshes: true}, Kind: kind, URL: remote.URL}, "private-key")
			require.NoError(t, err)
			require.NoError(t, db.SaveArrPoll(t.Context(), c, time.Time{}, nil, nil, true))
			poller := arr.New(db, zerolog.Nop(), nil)
			require.NoError(t, poller.Poll(t.Context(), c.ID))
			date, err := time.Parse(time.RFC3339Nano, <-dates)
			require.NoError(t, err)
			require.True(t, date.IsZero(), "an upgraded ready connection's zero cursor must remain a valid year-1 date")
		})
	}
}

func TestPollingWithoutWebhooksDeduplicatesAndRetriesAtomically(t *testing.T) {
	for _, kind := range []string{"radarr", "sonarr"} {
		t.Run(kind, func(t *testing.T) {
			stage, polls, titleReads := 0, 0, 0
			remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, http.MethodGet, r.Method, "ingestion sends no refreshes")
				assert.Equal(t, "arr-private-key", r.Header.Get("X-Api-Key"))
				var value any
				switch r.URL.Path {
				case "/api/v3/movie":
					value = []any{movie()}
				case "/api/v3/series":
					value = []any{series()}
				case "/api/v3/history/since":
					polls++
					expected := "2026-11-04T09:55:00Z"
					if stage == 2 {
						expected = "2026-11-04T10:01:00Z"
					}
					assert.Equal(t, expected, r.URL.Query().Get("date"))
					deleted, renamed := "movieFileDeleted", "movieFileRenamed"
					if kind == "sonarr" {
						deleted, renamed = "episodeFileDeleted", "episodeFileRenamed"
					}
					value = []any{
						history(kind, 10, "2026-11-04T10:00:00Z", "downloadFolderImported"),
						history(kind, 11, "2026-11-04T10:03:00Z", deleted),
						history(kind, 12, "2026-11-04T10:04:00Z", "downloadFolderImported"),
						history(kind, 13, "2026-11-04T10:05:00Z", renamed),
						history(kind, 14, "2026-11-04T10:06:00Z", "grabbed"),
						history(kind, 12, "2026-11-04T10:04:00Z", "downloadFolderImported"),
					}
				case "/api/v3/movie/7", "/api/v3/series/7":
					titleReads++
					if stage == 1 {
						w.WriteHeader(http.StatusServiceUnavailable)
						_, _ = w.Write([]byte("arr-private-key must not leak"))
						return
					}
					value = movie()
					if kind == "sonarr" {
						value = series()
					}
				case "/api/v3/episodefile":
					value = []any{}
				default:
					t.Errorf("unexpected request: %s", r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
					return
				}
				assert.NoError(t, json.NewEncoder(w).Encode(value))
			}))
			defer remote.Close()
			db, err := storetest.Open(t.Context(), filepath.Join(t.TempDir(), "arr.db"))
			require.NoError(t, err)
			defer func() { require.NoError(t, db.Close()) }()
			c, err := db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Requests: true, Refreshes: true}, Kind: kind, URL: remote.URL}, "arr-private-key")
			require.NoError(t, err)
			// A connection imported by an earlier release retains its historical
			// deduplication and immutable first-run receipt after upgrading.
			cursorDate := time.Date(2026, 11, 4, 10, 0, 0, 0, time.UTC)
			payload, err := json.Marshal(history(kind, 10, "2026-11-04T10:00:00Z", "downloadFolderImported"))
			require.NoError(t, err)
			require.NoError(t, db.SaveArrPoll(t.Context(), c, cursorDate, []store.ArrEvent{{Key: "history:10", HistoryID: 10,
				TitleID: 7, Type: "downloadFolderImported", Date: cursorDate, Payload: payload}}, nil, true))
			poller := arr.New(db, zerolog.Nop(), nil)
			stage = 1
			err = poller.Poll(t.Context(), c.ID)
			require.ErrorIs(t, err, arr.ErrUnreachable)
			require.NotContains(t, err.Error(), "arr-private-key")
			var typed *arr.Error
			require.ErrorAs(t, err, &typed)
			require.Equal(t, http.StatusServiceUnavailable, typed.StatusCode)
			events, err := db.ArrEvents(t.Context(), c.ID)
			require.NoError(t, err)
			require.Len(t, events, 1, "failed polls leave the cursor and log untouched")
			stage = 0
			require.NoError(t, poller.Poll(t.Context(), c.ID))
			events, err = db.ArrEvents(t.Context(), c.ID)
			require.NoError(t, err)
			require.Len(t, events, 5, "100%% of unique fixture history ids must reach the event log")
			require.False(t, events[1].Backfill)
			if kind == "sonarr" {
				require.Equal(t, "/TV/Show", events[1].TitleKey)
			} else {
				require.Equal(t, "/Movies/Movie", events[1].TitleKey)
			}
			before := titleReads
			stage = 2
			require.NoError(t, poller.Poll(t.Context(), c.ID))
			require.Equal(t, before, titleReads, "deduplication must precede title reads")
			events, err = db.ArrEvents(t.Context(), c.ID)
			require.NoError(t, err)
			require.Len(t, events, 5)
			require.Equal(t, 3, polls)
			cursor, ready, err := db.ArrCursor(t.Context(), c.ID)
			require.NoError(t, err)
			require.True(t, ready)
			require.Equal(t, "2026-11-04T10:06:00Z", cursor.Format(time.RFC3339))
			summary, err := db.ArrBackfill(t.Context(), c.ID)
			require.NoError(t, err)
			require.Equal(t, int64(1), summary.History, "normal polls preserve first-run summary data")
		})
	}
}

func movie() map[string]any {
	return map[string]any{"id": 7, "title": "Movie", "path": "/Movies/Movie", "tmdbId": 42, "hasFile": true,
		"movieFile": map[string]any{"id": 3, "relativePath": "current.mkv", "size": 123}}
}

func series() map[string]any {
	return map[string]any{"id": 7, "title": "Show", "path": "/TV/Show", "tvdbId": 84}
}

func history(kind string, id int64, date, eventType string) map[string]any {
	row := map[string]any{"id": id, "date": date, "eventType": eventType, "data": map[string]string{"importedPath": "/unused/historical-path.mkv"}}
	if kind == "radarr" {
		row["movieId"], row["movie"] = 7, movie()
	} else {
		row["seriesId"], row["series"], row["episodeId"] = 7, series(), 1
	}
	return row
}
