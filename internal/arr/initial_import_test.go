// SPDX-License-Identifier: GPL-2.0-or-later

package arr_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/arr"
	"github.com/curatebrr/curatebrr/internal/connections"
	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
)

// Synthetic current-library responses use the API v3 movie, series and
// episodefile shapes. The double episode is one file, irrespective of history.
func TestConnectionAddAndReplacementImportCurrentLibraryWithoutHistory(t *testing.T) {
	for _, kind := range []string{"radarr", "sonarr"} {
		t.Run(kind, func(t *testing.T) {
			db := reviewStore(t)
			poller := arr.New(db, zerolog.Nop(), nil)
			added := make(chan string, 1)
			router := chi.NewRouter()
			router.Mount("/api/connections", connections.New(db, nil, zerolog.Nop(), connections.WithArrAdded(func(id string) { added <- id })).Routes())
			id := ""
			for _, phase := range []string{"add", "replace"} {
				t.Run(phase, func(t *testing.T) {
					historyCalls, refreshes := 0, 0
					var snapshotRead time.Time
					var importedCursor time.Time
					remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						assert.Equal(t, "library-key", r.Header.Get("X-Api-Key"))
						if r.Method != http.MethodGet {
							refreshes++
							w.WriteHeader(http.StatusNoContent)
							return
						}
						var value any
						// Keep serving history so a regression records a useful
						// zero-call failure instead of an incidental HTTP failure.
						switch r.URL.Path {
						case "/base/api/v3/history":
							historyCalls++
							value = map[string]any{"totalRecords": 0, "records": []any{}}
						case "/base/api/v3/history/since":
							historyCalls++
							assert.Equal(t, importedCursor.Add(-5*time.Minute).Format(time.RFC3339Nano), r.URL.Query().Get("date"))
							value = []any{}
						case "/base/api/v3/movie":
							snapshotRead = time.Now().UTC()
							value = []any{withPoster(movie(), "https://image.tmdb.org/t/p/original/movie.jpg"), map[string]any{"id": 8, "title": "Missing", "path": "/Movies/Missing", "tmdbId": 43}}
						case "/base/api/v3/series":
							snapshotRead = time.Now().UTC()
							value = []any{withPoster(series(), "https://artworks.thetvdb.com/banners/posters/84-1.jpg"), map[string]any{"id": 8, "title": "Missing", "path": "/TV/Missing", "tvdbId": 85}}
						case "/base/api/v3/episode":
							value = []any{}
						case "/base/api/v3/episodefile":
							value = []any{}
							if r.URL.Query().Get("seriesId") == "7" {
								// A duplicated upstream file does not inflate a multi-episode file.
								value = []any{
									map[string]any{"id": 4, "path": "/TV/Show/Season 01/double.mkv", "size": 456},
									map[string]any{"id": 4, "path": "/TV/Show/Season 01/double.mkv", "size": 456},
								}
							} else {
								assert.Equal(t, "8", r.URL.Query().Get("seriesId"))
							}
						default:
							t.Errorf("unexpected initial-library request: %s", r.URL.Path)
							http.NotFound(w, r)
							return
						}
						assert.NoError(t, json.NewEncoder(w).Encode(value))
					}))
					defer remote.Close()
					payload, err := json.Marshal(map[string]any{"uses": groups.Uses{Requests: true}, "kind": kind, "url": remote.URL + "/base", "credential": "library-key"})
					require.NoError(t, err)
					method, endpoint, status := http.MethodPost, "/api/connections/", http.StatusCreated
					if phase == "replace" {
						method, endpoint, status = http.MethodPut, "/api/connections/"+id, http.StatusOK
					}
					r := httptest.NewRequestWithContext(t.Context(), method, endpoint, bytes.NewReader(payload))
					r.Header.Set("Content-Type", "application/json")
					w := httptest.NewRecorder()
					router.ServeHTTP(w, r)
					require.Equal(t, status, w.Code, w.Body.String())
					select {
					case id = <-added:
					default:
						t.Fatal("saving the arr did not trigger its initial import")
					}
					started := time.Now().UTC()
					require.NoError(t, poller.Poll(t.Context(), id))
					assert.Zero(t, historyCalls, "initial imports never read arr history")
					cursor, ready, err := db.ArrCursor(t.Context(), id)
					require.NoError(t, err)
					require.True(t, ready)
					assert.False(t, cursor.Before(started), "snapshot cursor starts with this import")
					assert.False(t, cursor.After(snapshotRead), "events arriving during the snapshot remain eligible for the next poll")
					summary, err := db.ArrBackfill(t.Context(), id)
					require.NoError(t, err)
					assert.Equal(t, cursor, summary.CompletedAt, "snapshot and cursor share one timestamp")
					assert.EqualValues(t, 0, summary.History)
					assert.EqualValues(t, 2, summary.Titles)
					assert.EqualValues(t, 1, summary.Files)
					titles, err := db.ArrTitles(t.Context(), id)
					require.NoError(t, err)
					require.Len(t, titles, 2)
					want := store.ArrFile{Path: "/Movies/Movie/current.mkv", Size: 123}
					if kind == "sonarr" {
						want = store.ArrFile{Path: "/TV/Show/Season 01/double.mkv", Size: 456}
					}
					assert.Equal(t, []store.ArrFile{want}, titles[0].Files)
					assert.Empty(t, titles[1].Files)
					// The library read stores each title's remote poster; a title without one has none.
					posters, err := db.TitlePosters(t.Context(), []string{"tmdb:42", "tmdb:43", "tvdb:84", "tvdb:85"})
					require.NoError(t, err)
					wantPosters := map[string]string{"tmdb:42": "https://image.tmdb.org/t/p/w342/movie.jpg"}
					if kind == "sonarr" {
						wantPosters = map[string]string{"tvdb:84": "https://artworks.thetvdb.com/banners/posters/84-1.jpg"}
					}
					assert.Equal(t, wantPosters, posters)
					events, err := db.ArrEvents(t.Context(), id)
					require.NoError(t, err)
					assert.Empty(t, events)
					pending, err := db.PendingRefreshes(t.Context())
					require.NoError(t, err)
					assert.Empty(t, pending)
					assert.Zero(t, refreshes)
					importedCursor = cursor
					require.NoError(t, poller.Poll(t.Context(), id))
					assert.Equal(t, 1, historyCalls, "the second poll reads history from this snapshot's cursor")
				})
			}
		})
	}
}

func TestSecondPollRequestsHistoryWithCursorOverlap(t *testing.T) {
	for _, kind := range []string{"radarr", "sonarr"} {
		t.Run(kind, func(t *testing.T) {
			cursor := time.Date(2026, 11, 8, 12, 30, 0, 123456789, time.UTC)
			calls := 0
			remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++
				assert.Equal(t, "/api/v3/history/since", r.URL.Path)
				assert.Equal(t, "2026-11-08T12:25:00.123456789Z", r.URL.Query().Get("date"))
				assert.NoError(t, json.NewEncoder(w).Encode([]any{}))
			}))
			defer remote.Close()
			db := reviewStore(t)
			c, err := db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Requests: true, Refreshes: true}, Kind: kind, URL: remote.URL}, "key")
			require.NoError(t, err)
			require.NoError(t, db.SaveArrPoll(t.Context(), c, cursor, nil, nil, true))
			require.NoError(t, arr.New(db, zerolog.Nop(), nil).Poll(t.Context(), c.ID))
			stored, ready, err := db.ArrCursor(t.Context(), c.ID)
			require.NoError(t, err)
			require.True(t, ready)
			require.Equal(t, cursor, stored, "empty incremental polls keep the cursor")
			require.Equal(t, 1, calls)
		})
	}
}

func TestHistoryBeforeCursorIsImportedOnce(t *testing.T) {
	for _, kind := range []string{"radarr", "sonarr"} {
		t.Run(kind, func(t *testing.T) {
			cursor := time.Date(2026, 11, 8, 12, 30, 0, 0, time.UTC)
			delayed := time.Date(2026, 11, 8, 12, 28, 0, 0, time.UTC)
			remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				since, err := time.Parse(time.RFC3339Nano, r.URL.Query().Get("date"))
				assert.NoError(t, err)
				rows := []any{}
				if delayed.After(since) {
					rows = append(rows, history(kind, 42, delayed.Format(time.RFC3339), "grabbed"))
				}
				assert.NoError(t, json.NewEncoder(w).Encode(rows))
			}))
			defer remote.Close()
			db := reviewStore(t)
			c, err := db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Requests: true, Refreshes: true}, Kind: kind, URL: remote.URL}, "key")
			require.NoError(t, err)
			require.NoError(t, db.SaveArrPoll(t.Context(), c, cursor, nil, nil, true))
			poller := arr.New(db, zerolog.Nop(), nil)
			for range 2 {
				require.NoError(t, poller.Poll(t.Context(), c.ID))
				events, err := db.ArrEvents(t.Context(), c.ID)
				require.NoError(t, err)
				require.Len(t, events, 1, "a delayed history row is imported once across overlapping polls")
				require.EqualValues(t, 42, events[0].HistoryID)
			}
			stored, _, err := db.ArrCursor(t.Context(), c.ID)
			require.NoError(t, err)
			require.Equal(t, cursor, stored, "overlap never moves the stored cursor backward")
		})
	}
}

// withPoster gives an arr title resource the images Radarr and Sonarr list: their own
// MediaCover copy, which needs the API key, and the remote poster it came from.
func withPoster(title map[string]any, remote string) map[string]any {
	title["images"] = []any{
		map[string]any{"coverType": "fanart", "url": "/MediaCover/7/fanart.jpg", "remoteUrl": "https://image.tmdb.org/t/p/original/fanart.jpg"},
		map[string]any{"coverType": "poster", "url": "/MediaCover/7/poster.jpg?lastWrite=1", "remoteUrl": remote},
	}
	return title
}
