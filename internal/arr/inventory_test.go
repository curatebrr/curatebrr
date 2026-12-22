// SPDX-License-Identifier: GPL-2.0-or-later

package arr_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/arr"
	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
)

func TestCurrentTitlesRejectsStaleSourceBeforeHTTP(t *testing.T) {
	db := reviewStore(t)
	c, err := db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Requests: true, Refreshes: true}, Kind: "radarr", URL: "http://127.0.0.1:1"}, "old-key")
	require.NoError(t, err)
	replacement := "new-key"
	_, err = db.UpdateConnection(t.Context(), c, &replacement)
	require.NoError(t, err)
	_, err = arr.New(db, zerolog.Nop(), nil).CurrentTitles(t.Context(), c)
	require.ErrorIs(t, err, store.ErrArrPollStale)
}

func TestCurrentTitlesRejectsSourceEditedDuringHTTP(t *testing.T) {
	db := reviewStore(t)
	var source store.Connection
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		credential := "replacement-key"
		_, err := db.UpdateConnection(t.Context(), source, &credential)
		assert.NoError(t, err)
		assert.NoError(t, json.NewEncoder(w).Encode([]any{movie()}))
	}))
	defer remote.Close()
	var err error
	source, err = db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Requests: true, Refreshes: true}, Kind: "radarr", URL: remote.URL}, "old-key")
	require.NoError(t, err)
	_, err = arr.New(db, zerolog.Nop(), nil).CurrentTitles(t.Context(), source)
	require.ErrorIs(t, err, store.ErrArrPollStale)
}

func TestCurrentTitlesRejectsUnreadableFileMetadata(t *testing.T) {
	for _, response := range []string{
		`null`,
		`[{"id":7,"path":"/Movies/Movie","hasFile":true}]`,
		`[{"id":7,"path":"relative","movieFile":{"path":"/Movies/Movie/current.mkv","size":123}}]`,
	} {
		t.Run(response, func(t *testing.T) {
			remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(response))
			}))
			defer remote.Close()
			db := reviewStore(t)
			c, err := db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Requests: true, Refreshes: true}, Kind: "radarr", URL: remote.URL}, "key")
			require.NoError(t, err)
			_, err = arr.New(db, zerolog.Nop(), nil).CurrentTitles(t.Context(), c)
			require.ErrorIs(t, err, arr.ErrResponse)
		})
	}
}

func TestCurrentTitlesSkipsInvalidArrFiles(t *testing.T) {
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`[{"id":7,"path":"/Movies/Movie","movieFile":{"id":41,"path":"/Movies/Movie/no-size.mkv"}},{"id":8,"path":"/Movies/Other","movieFile":{"id":42,"path":"relative.mkv","size":123}}]`))
	}))
	defer remote.Close()
	db := reviewStore(t)
	c, err := db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Requests: true, Refreshes: true}, Kind: "radarr", URL: remote.URL}, "key")
	require.NoError(t, err)
	service := arr.New(db, zerolog.Nop(), nil)

	titles, err := service.CurrentTitles(t.Context(), c)
	require.NoError(t, err)
	require.Len(t, titles, 2)
	for _, title := range titles {
		require.True(t, title.FilesUnavailable)
		require.Empty(t, title.Files)
	}
}

func TestCurrentTitlesSkipsInvalidSonarrFiles(t *testing.T) {
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v3/series":
			_, _ = w.Write([]byte(`[{"id":7,"path":"/TV/Show"}]`))
		case "/api/v3/episodefile":
			_, _ = w.Write([]byte(`[{"id":51,"path":"/TV/Show/Season 01/no-size.mkv"},{"id":52,"path":"relative.mkv","size":123},{"id":53,"path":"/TV/Show/Season 01/valid.mkv","size":456}]`))
		default:
			t.Errorf("unexpected Arr endpoint %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer remote.Close()
	db := reviewStore(t)
	c, err := db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Requests: true, Refreshes: true}, Kind: "sonarr", URL: remote.URL}, "key")
	require.NoError(t, err)
	service := arr.New(db, zerolog.Nop(), nil)

	titles, err := service.CurrentTitles(t.Context(), c)
	require.NoError(t, err)
	require.Len(t, titles, 1)
	require.True(t, titles[0].FilesUnavailable)
	require.Empty(t, titles[0].Files)
}

func TestBackfillSkipsInvalidArrFiles(t *testing.T) {
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v3/movie":
			_, _ = w.Write([]byte(`[{"id":7,"path":"/Movies/Movie","movieFile":{"id":41,"path":"relative.mkv","size":123}}]`))
		default:
			t.Errorf("unexpected Arr endpoint %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer remote.Close()
	db := reviewStore(t)
	c, err := db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Requests: true, Refreshes: true}, Kind: "radarr", URL: remote.URL}, "key")
	require.NoError(t, err)
	service := arr.New(db, zerolog.Nop(), nil)

	require.NoError(t, service.Poll(t.Context(), c.ID))
	titles, err := db.ArrTitles(t.Context(), c.ID)
	require.NoError(t, err)
	require.Empty(t, titles)
}

func TestCurrentTitlesReadsLiveFilesWithoutHistoryOrWrites(t *testing.T) {
	for _, kind := range []string{"radarr", "sonarr"} {
		t.Run(kind, func(t *testing.T) {
			remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, http.MethodGet, r.Method)
				assert.Equal(t, "inventory-key", r.Header.Get("X-Api-Key"))
				var value any
				switch r.URL.Path {
				case "/api/v3/movie":
					value = []any{movie()}
				case "/api/v3/series":
					value = []any{series()}
				case "/api/v3/episodefile":
					assert.Equal(t, "7", r.URL.Query().Get("seriesId"))
					value = []any{map[string]any{"path": "/TV/Show/Season 01/current.mkv", "size": 456}}
				default:
					t.Errorf("inventory must not poll history: %s", r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
					return
				}
				assert.NoError(t, json.NewEncoder(w).Encode(value))
			}))
			defer remote.Close()
			db := reviewStore(t)
			c, err := db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Requests: true, Refreshes: true}, Kind: kind, URL: remote.URL}, "inventory-key")
			require.NoError(t, err)
			titles, err := arr.New(db, zerolog.Nop(), nil).CurrentTitles(t.Context(), c)
			require.NoError(t, err)
			require.Len(t, titles, 1)
			want := store.ArrFile{Path: "/Movies/Movie/current.mkv", Size: 123}
			if kind == "sonarr" {
				want = store.ArrFile{Path: "/TV/Show/Season 01/current.mkv", Size: 456}
			}
			require.Equal(t, []store.ArrFile{want}, titles[0].Files)
			stored, err := db.ArrTitles(t.Context(), c.ID)
			require.NoError(t, err)
			require.Empty(t, stored, "caller commits the observation atomically with compare results")
		})
	}
}

func TestInvalidFilePollKeepsInventoryWithoutRemovalRefresh(t *testing.T) {
	for _, kind := range []string{"radarr", "sonarr"} {
		t.Run(kind, func(t *testing.T) {
			remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var value any
				switch r.URL.Path {
				case "/api/v3/history/since":
					value = []any{history(kind, 99, "2026-11-05T12:00:00Z", "movieFileDeleted")}
					if kind == "sonarr" {
						value = []any{history(kind, 99, "2026-11-05T12:00:00Z", "episodeFileDeleted")}
					}
				case "/api/v3/movie/7":
					value = map[string]any{"id": 7, "path": "/Movies/Movie", "movieFile": map[string]any{"id": 41, "path": "/Movies/Movie/current.mkv"}}
				case "/api/v3/series/7":
					value = series()
				case "/api/v3/episodefile":
					value = []any{map[string]any{"id": 51, "path": "relative.mkv", "size": 123}}
				default:
					t.Errorf("unexpected endpoint %s", r.URL.Path)
				}
				assert.NoError(t, json.NewEncoder(w).Encode(value))
			}))
			defer remote.Close()
			db := reviewStore(t)
			c, err := db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Requests: true, Refreshes: true}, Kind: kind, URL: remote.URL}, "key")
			require.NoError(t, err)
			title := store.ArrTitle{ID: 7, Path: "/Movies/Movie", Files: []store.ArrFile{{Path: "/Movies/Movie/current.mkv", Size: 123}}}
			if kind == "sonarr" {
				title.Path, title.Files[0].Path = "/TV/Show", "/TV/Show/Season 01/current.mkv"
			}
			require.NoError(t, db.SaveArrPoll(t.Context(), c, time.Time{}, nil, []store.ArrTitle{title}, true))
			poller := arr.New(db, zerolog.Nop(), nil)
			require.NoError(t, poller.Poll(t.Context(), c.ID))
			stored, err := db.ArrTitles(t.Context(), c.ID)
			require.NoError(t, err)
			require.Equal(t, []store.ArrTitle{title}, stored)
			pending, err := db.PendingRefreshes(t.Context())
			require.NoError(t, err)
			require.Empty(t, pending, "an unreadable title must not queue an absence refresh")
			events, err := db.ArrEvents(t.Context(), c.ID)
			require.NoError(t, err)
			require.Len(t, events, 1, "retain the history event without treating unreadable inventory as removal")
		})
	}
}

func TestInvalidFileBackfillPreservesPreviousTitle(t *testing.T) {
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/api/v3/movie", r.URL.Path)
		_, _ = w.Write([]byte(`[{"id":7,"path":"/Movies/Movie","movieFile":{"id":41,"path":"relative.mkv","size":123}},{"id":8,"path":"/Movies/Other","movieFile":{"path":"/Movies/Other/valid.mkv","size":456}}]`))
	}))
	defer remote.Close()
	db := reviewStore(t)
	c, err := db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Requests: true, Refreshes: true}, Kind: "radarr", URL: remote.URL}, "key")
	require.NoError(t, err)
	previous := store.ArrTitle{ID: 7, Path: "/Movies/Movie", Files: []store.ArrFile{{Path: "/Movies/Movie/current.mkv", Size: 123}}}
	require.NoError(t, db.SaveArrPoll(t.Context(), c, time.Time{}, nil, []store.ArrTitle{previous}, false))
	require.NoError(t, arr.New(db, zerolog.Nop(), nil).Poll(t.Context(), c.ID))
	titles, err := db.ArrTitles(t.Context(), c.ID)
	require.NoError(t, err)
	require.Len(t, titles, 2)
	require.Equal(t, previous, titles[0])
	require.Equal(t, []store.ArrFile{{Path: "/Movies/Other/valid.mkv", Size: 456}}, titles[1].Files)
	summary, err := db.ArrBackfill(t.Context(), c.ID)
	require.NoError(t, err)
	require.EqualValues(t, 2, summary.Titles)
	require.EqualValues(t, 2, summary.Files)
	pending, err := db.PendingRefreshes(t.Context())
	require.NoError(t, err)
	require.Empty(t, pending)
}
