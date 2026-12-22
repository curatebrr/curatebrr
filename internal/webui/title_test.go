// SPDX-License-Identifier: GPL-2.0-or-later

package webui_test

import (
	"cmp"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
	"github.com/curatebrr/curatebrr/internal/store/storetest"
	"github.com/curatebrr/curatebrr/internal/webui"
)

func TestTitleRefreshReportsQueueStateWithoutWriting(t *testing.T) {
	for _, test := range []struct {
		name, state, note string
		anchor            bool
		unhealthy         bool
	}{
		{name: "waiting", state: "Waiting", anchor: true},
		{name: "held anchor missing", state: "Held", note: "Anchor missing on Plex's storage. Held work resumes after recovery and the folder's quiet period.", anchor: false},
		{name: "held server not answering", state: "Held", note: "Plex is not answering. Held work resumes after recovery and the folder's quiet period.", anchor: true, unhealthy: true},
		{name: "held outage recovered", state: "Held", note: "Plex was unavailable when this refresh was due. Held work resumes after the folder's quiet period.", anchor: true},
		{name: "sent", state: "Sent", anchor: true},
		{name: "confirmed", state: "Confirmed", anchor: true},
		{name: "retried", state: "Retried", anchor: true},
		{name: "mismatch", state: "Mismatch", anchor: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			f, path := titleFixture(t, test.anchor)
			title := store.ArrTitle{ID: 1, Key: "/Media/Show", Path: "/Media/Show", Name: "Show", ExternalID: "tvdb:42", Files: []store.ArrFile{{Path: "/Media/Show/Season 01/current.mkv", Size: 100}}}
			require.NoError(t, f.db.SaveArrPoll(t.Context(), f.source, f.at, []store.ArrEvent{{
				Type: "downloadFolderImported", TitleID: 1, TitleKey: title.Key, Date: f.at, HistoryID: 1,
				Payload: json.RawMessage(`{"data":{"importedPath":"/Media/Show/Season 01/current.mkv"}}`),
			}}, []store.ArrTitle{title}, false))
			pending, err := f.db.PendingRefreshFolder(t.Context(), "/Media/Show/Season 01")
			require.NoError(t, err)
			require.NotEmpty(t, pending)
			if test.unhealthy {
				require.NoError(t, f.db.SaveServerHealth(t.Context(), f.server, store.ServerHealth{Unhealthy: true, OutageID: "down"}))
			}
			switch test.state {
			case "Waiting":
			case "Held":
				require.NoError(t, f.db.HoldPendingRefresh(t.Context(), f.server, pending))
				require.NoError(t, f.db.CompleteRefresh(t.Context(), pending, nil))
			default:
				targets, err := f.db.RefreshTargets(t.Context(), f.server, "/Media/Show/Season 01", pending)
				require.NoError(t, err)
				require.NoError(t, f.db.RecordRefreshSent(t.Context(), f.server, targets, f.at, false))
				require.NoError(t, f.db.CompleteRefresh(t.Context(), pending, nil))
				if test.state != "Sent" {
					rows, err := f.db.RefreshConfirmations(t.Context())
					require.NoError(t, err)
					require.Len(t, rows, 1)
					next, previous := rows[0], rows[0]
					next.FinishedAt = f.at.Add(time.Hour)
					next.RetryFolder = "/Media/Show/Season 01/moved"
					switch test.state {
					case "Confirmed":
						next.State, next.Seen = store.ConfirmationConfirmed, next.Expected
					case "Retried":
						next.State, next.RetryAt = store.ConfirmationRetry, f.at.Add(time.Hour)
					case "Mismatch":
						next.State = store.ConfirmationMismatch
						next.Seen = []store.ArrFile{{Path: "/Media/Show/Season 01/old.mkv", Size: 90}}
					}
					previous.CredentialRevision = f.server.CredentialRevision
					updated, err := f.db.AdvanceConfirmation(t.Context(), previous, next)
					require.NoError(t, err)
					require.True(t, updated)
				}
			}

			probe := openProbe(t, path)
			before := dataVersion(t, probe)
			var result struct {
				Rows []struct {
					State, Note string
					At, SentAt  *time.Time
				}
			}
			response := httptest.NewRecorder()
			f.router.ServeHTTP(response, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/titles/series/42/refresh", nil))
			require.Equal(t, 200, response.Code, response.Body.String())
			require.NoError(t, json.Unmarshal(response.Body.Bytes(), &result))
			require.Equal(t, before, dataVersion(t, probe), "the refresh read wrote the database")
			require.Len(t, result.Rows, 1)
			require.Equal(t, test.state, result.Rows[0].State)
			require.NotNil(t, cmp.Or(result.Rows[0].At, result.Rows[0].SentAt))
			if test.state == "Waiting" {
				require.True(t, result.Rows[0].At.Equal(pending[0].ActivityAt.Add(2*time.Minute)), "quiet period end, got %s", result.Rows[0].At)
			}
			if test.state == "Held" {
				require.Equal(t, test.note, result.Rows[0].Note, "the note is the only place the held reason shows")
				held, err := f.db.HeldRefreshes(t.Context())
				require.NoError(t, err)
				require.True(t, result.Rows[0].At.Equal(held[0].ActivityAt), "last activity %s, queue activity %s", result.Rows[0].At, held[0].ActivityAt)
			}
		})
	}
}

func titleFixture(t *testing.T, anchorUp bool) (fixture, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "ui.db")
	db, err := storetest.Open(t.Context(), path, storetest.BeforeHistory())
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	source, err := db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Requests: true, Refreshes: true}, Kind: "sonarr", Name: "sonarr", URL: "http://arr"}, "secret")
	require.NoError(t, err)
	server, err := db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Refreshes: true}, Kind: "plex", Name: "Plex", URL: "http://plex", Libraries: []store.Library{{ID: "library", Name: "Library", Paths: []string{"/Media"}}}, SelectedLibraries: []string{"library"}}, "secret")
	require.NoError(t, err)
	router := webui.New(db, commands{}, anchor(anchorUp), "/anchor", 2*time.Minute, 90*time.Minute).Routes()
	return fixture{db, source, server, router, time.Date(2026, 11, 7, 12, 0, 0, 0, time.UTC)}, path
}

func openProbe(t *testing.T, path string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+path)
	require.NoError(t, err)
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	return db
}

func dataVersion(t *testing.T, db *sql.DB) int {
	t.Helper()
	var version int
	require.NoError(t, db.QueryRowContext(t.Context(), "PRAGMA data_version").Scan(&version))
	return version
}
