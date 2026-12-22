// SPDX-License-Identifier: GPL-2.0-or-later

package dispatch_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/dispatch"
	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
	"github.com/curatebrr/curatebrr/internal/store/storetest"
)

func TestDeletedFolderWaitsForConfiguredScanBoundary(t *testing.T) {
	location, err := time.LoadLocation("America/New_York")
	require.NoError(t, err)
	f := newPassFixture(t, store.WithLocation(location))
	f.now = time.Date(2026, 11, 6, 4, 0, 0, 0, time.UTC) // 23:00 in New York.
	title := f.title()
	title.Removed, title.Files = true, nil
	require.NoError(t, f.db.SaveArrWebhook(t.Context(), f.source, store.ArrEvent{
		TitleID: 7, TitleKey: title.Key, Type: "MovieDelete", Date: f.now,
		Payload: json.RawMessage(`{"movie":{"folderPath":"/Movies/Test {tmdb-7}"}}`),
	}, title))
	f.gone = true
	f.now = f.now.Add(2 * time.Minute)
	require.Error(t, f.service.Dispatch(t.Context(), f.now))
	rows, err := f.db.RefreshConfirmations(t.Context())
	require.NoError(t, err)
	require.Len(t, rows, 1)
	boundary := time.Date(2026, 11, 6, 10, 0, 0, 0, time.UTC)
	require.Equal(t, boundary, rows[0].DailyScanAfter)
	for _, at := range []time.Time{boundary.Add(-time.Minute), boundary} {
		require.NoError(t, f.service.Pass(t.Context(), at))
		require.Zero(t, f.reads, "do not judge before the configured daily scan finishes")
	}
	require.NoError(t, f.service.Pass(t.Context(), boundary.Add(time.Minute)))
	rows, err = f.db.RefreshConfirmations(t.Context())
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.Equal(t, store.ConfirmationDeleted, rows[0].State)
	require.Equal(t, 1, f.reads)
}

type passFixture struct {
	db               *store.Store
	dbPath           string
	service          *dispatch.Service
	source           store.Connection
	now              time.Time
	refreshes, reads int
	present, gone    bool
}

func newPassFixture(t *testing.T, options ...store.Option) *passFixture {
	t.Helper()
	f := &passFixture{now: time.Date(2026, 11, 5, 12, 0, 0, 0, time.UTC)}
	dir := t.TempDir()
	var err error
	f.dbPath = filepath.Join(dir, "passes.db")
	f.db, err = storetest.Open(t.Context(), f.dbPath, append(options, store.WithClock(func() time.Time { return f.now }))...)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, f.db.Close()) })
	_, err = f.db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Refreshes: true}, Kind: "silo", URL: "http://silo.invalid", ProfileID: "admin",
		Libraries: []store.Library{{ID: "movies", Paths: []string{"/Movies"}}}, SelectedLibraries: []string{"movies"}}, "silo-token")
	require.NoError(t, err)
	f.source, err = f.db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Requests: true, Refreshes: true}, Kind: "radarr", URL: "http://radarr.invalid"}, "arr-token")
	require.NoError(t, err)
	anchor := filepath.Join(dir, "anchor")
	require.NoError(t, os.WriteFile(anchor, nil, 0o600))
	transport := dispatchTransport(func(r *http.Request) (*http.Response, error) {
		status, body := 202, ""
		if r.Method == http.MethodPost {
			f.refreshes++
			if f.gone {
				status, body = 400, `{"detail":"Path does not exist"}`
			}
		} else {
			f.reads++
			require.Equal(t, "/api/v2/catalog/items/movie-tmdb-7", r.URL.Path)
			status, body = 200, `{"versions":[]}`
			if f.present {
				body = `{"versions":[{"file_path":"/Movies/Test {tmdb-7}/movie.mkv","file_size":999}]}`
			}
		}
		return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	f.service = dispatch.New(f.db, 2*time.Minute, zerolog.Nop(), transport, dispatch.WithAnchorPath(anchor), dispatch.WithClock(func() time.Time { return f.now }))
	return f
}

func (f *passFixture) title() store.ArrTitle {
	return store.ArrTitle{ID: 7, Key: "/Movies/Test {tmdb-7}", Name: "Test", Path: "/Movies/Test {tmdb-7}", ExternalID: "tmdb:7", Files: []store.ArrFile{{Path: "/Movies/Test {tmdb-7}/movie.mkv", Size: 123}}}
}

func (f *passFixture) importTitle(t *testing.T) {
	t.Helper()
	require.NoError(t, f.db.SaveArrPoll(context.Background(), f.source, f.now, []store.ArrEvent{{HistoryID: 1, TitleID: 7, TitleKey: f.title().Key,
		Type: "downloadFolderImported", Date: f.now, Payload: json.RawMessage(`{"data":{"importedPath":"/Movies/Test {tmdb-7}/movie.mkv"}}`)}}, []store.ArrTitle{f.title()}, false))
}
