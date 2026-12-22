// SPDX-License-Identifier: GPL-2.0-or-later

package dispatch_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/dispatch"
	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
	"github.com/curatebrr/curatebrr/internal/store/storetest"
)

// These acceptance tests cross ingestion, durable storage, dispatch, the real
// media-server clients and confirmation. Only HTTP responses and time are fake.
func TestAcceptanceRetryUsesPassTimeWhenClockAdvancesDuringDelivery(t *testing.T) {
	for _, kind := range []string{"silo", "plex"} {
		for _, tc := range []struct {
			name                string
			confirm, unreadable bool
			state               store.ConfirmationState
			finishedHour        int
		}{
			{name: "confirms after retry", confirm: true, state: store.ConfirmationConfirmed, finishedHour: 2},
			{name: "never confirms", state: store.ConfirmationMismatch, finishedHour: 2},
			{name: "unreadable second pass", unreadable: true, state: store.ConfirmationMismatch, finishedHour: 3},
		} {
			t.Run(kind+"/"+tc.name, func(t *testing.T) {
				f := newAcceptanceFixture(t, kind, time.Hour)
				f.save(t, 1, "downloadFolderImported", f.title(), map[string]any{"data": map[string]string{"importedPath": f.title().Files[0].Path}})
				f.dispatch(t)
				first := f.now
				passAt := first.Add(time.Hour)
				f.now = passAt
				f.beforeRead = func() { f.now = f.now.Add(3 * time.Second) }
				f.beforeRefresh = func() { f.now = f.now.Add(2 * time.Second) }
				require.NoError(t, f.service.Pass(t.Context(), passAt))
				require.Equal(t, passAt.Add(5*time.Second), f.now, "time advances through the read and retry HTTP call")
				require.Equal(t, passAt, f.records(t)[0].RetryAt, "retry judgment uses the pass that queued delivery")
				require.Equal(t, store.ConfirmationRetry, f.records(t)[0].State)
				f.beforeRead, f.beforeRefresh = nil, nil
				f.now = passAt.Add(time.Hour - time.Nanosecond)
				require.NoError(t, f.service.Pass(t.Context(), f.now))
				require.Equal(t, 1, f.reads, "the retry still gets one hour from its pass")
				if tc.confirm {
					f.files = []store.ArrFile{{Path: "/media/Movies/Old {tmdb-7}/movie.mkv", Size: 123}}
				}
				f.now = passAt.Add(time.Hour)
				f.unreadable = tc.unreadable
				err := f.service.Pass(t.Context(), f.now)
				if tc.unreadable {
					require.Error(t, err)
					require.Equal(t, store.ConfirmationRetry, f.records(t)[0].State)
					f.unreadable = false
					f.now = f.now.Add(time.Hour)
					require.NoError(t, f.service.Pass(t.Context(), f.now))
				} else {
					require.NoError(t, err)
				}
				r := f.records(t)[0]
				require.Equal(t, tc.state, r.State)
				require.Equal(t, first.Add(time.Duration(tc.finishedHour)*time.Hour), r.FinishedAt)
				reads := f.reads
				f.now = f.now.Add(time.Hour)
				require.NoError(t, f.service.Pass(t.Context(), f.now))
				require.Equal(t, reads, f.reads, "terminal records receive no further judgments")
				require.Equal(t, 2, f.refreshCount(), "one initial refresh and exactly one retry")
			})
		}
	}
}

func TestAcceptanceRetrySurvivesDatabaseAndServiceRestart(t *testing.T) {
	f := newAcceptanceFixture(t, "silo", time.Hour)
	f.save(t, 1, "downloadFolderImported", f.title(), map[string]any{"data": map[string]string{"importedPath": f.title().Files[0].Path}})
	f.dispatch(t)
	first := f.now
	f.now = first.Add(time.Hour)
	require.NoError(t, f.service.Pass(t.Context(), f.now))
	require.Equal(t, store.ConfirmationRetry, f.records(t)[0].State)
	require.Equal(t, 2, f.refreshCount())
	require.NoError(t, f.db.Close())
	var err error
	f.db, err = storetest.Open(t.Context(), f.database, store.WithClock(func() time.Time { return f.now }))
	require.NoError(t, err)
	f.newService()
	f.now = first.Add(2 * time.Hour)
	require.NoError(t, f.service.Pass(t.Context(), f.now))
	r := f.records(t)[0]
	require.Equal(t, store.ConfirmationMismatch, r.State)
	require.Equal(t, first, r.FirstSentAt)
	require.Equal(t, first.Add(time.Hour), r.RetryAt)
	require.Equal(t, 2, f.refreshCount(), "restart must not resend the retry")
}

func TestAcceptanceMappedRenameRequiresOldPathGone(t *testing.T) {
	for _, kind := range []string{"silo", "plex"} {
		for _, oldPresent := range []bool{false, true} {
			name := kind + "/old gone"
			if oldPresent {
				name = kind + "/old still present"
			}
			t.Run(name, func(t *testing.T) {
				f := newAcceptanceFixture(t, kind, time.Hour)
				title := f.title()
				old := title.Files[0].Path
				title.Path, title.Key = "/arr/Movies/New {tmdb-7}", "/arr/Movies/New {tmdb-7}"
				title.Files[0].Path = title.Path + "/new.mkv"
				f.files = []store.ArrFile{{Path: "/media/Movies/New {tmdb-7}/new.mkv", Size: 123}}
				if oldPresent {
					f.files = append(f.files, store.ArrFile{Path: "/media/Movies/Old {tmdb-7}/movie.mkv", Size: 123})
				}
				f.save(t, 1, "movieFileRenamed", title, map[string]any{"data": map[string]string{"sourcePath": old, "path": title.Files[0].Path}})
				f.dispatch(t)
				require.Equal(t, 2, f.refreshCount(), "both containing folders receive the initial refresh")
				f.now = f.now.Add(time.Hour)
				require.NoError(t, f.service.Pass(t.Context(), f.now))
				rows := f.records(t)
				require.Len(t, rows, 2)
				for _, row := range rows {
					want := store.ConfirmationConfirmed
					if row.Folder == "/arr/Movies/Old {tmdb-7}" && oldPresent {
						want = store.ConfirmationRetry
					}
					require.Equal(t, want, row.State, "folder %s must observe the old duplicate", row.Folder)
				}
			})
		}
	}
}

func TestAcceptanceMappedFileRemovalRequiresAbsence(t *testing.T) {
	for _, kind := range []string{"silo", "plex"} {
		t.Run(kind, func(t *testing.T) {
			f := newAcceptanceFixture(t, kind, time.Hour)
			title := f.title()
			old := title.Files[0].Path
			title.Files = nil
			f.files = []store.ArrFile{{Path: "/media/Movies/Old {tmdb-7}/movie.mkv", Size: 123}}
			f.save(t, 1, "movieFileDeleted", title, map[string]any{"sourceTitle": old})
			f.dispatch(t)
			first := f.now
			f.now = first.Add(time.Hour)
			require.NoError(t, f.service.Pass(t.Context(), f.now))
			require.Equal(t, store.ConfirmationRetry, f.records(t)[0].State)
			f.files = nil
			f.now = first.Add(2 * time.Hour)
			require.NoError(t, f.service.Pass(t.Context(), f.now))
			require.Equal(t, store.ConfirmationConfirmed, f.records(t)[0].State)
			require.Equal(t, 2, f.refreshCount())
		})
	}
}

func TestAcceptanceMissingAnchorAndUnreadablePassDoNotAdvance(t *testing.T) {
	f := newAcceptanceFixture(t, "silo", time.Hour)
	f.save(t, 1, "downloadFolderImported", f.title(), map[string]any{"data": map[string]string{"importedPath": f.title().Files[0].Path}})
	f.dispatch(t)
	first := f.now
	require.NoError(t, os.Remove(f.anchor))
	f.now = first.Add(time.Hour)
	require.NoError(t, f.service.Pass(t.Context(), f.now))
	require.Equal(t, store.ConfirmationPending, f.records(t)[0].State)
	require.Zero(t, f.reads)
	require.NoError(t, os.WriteFile(f.anchor, nil, 0o600))
	f.unreadable = true
	f.now = first.Add(2 * time.Hour)
	require.Error(t, f.service.Pass(t.Context(), f.now))
	require.Equal(t, store.ConfirmationPending, f.records(t)[0].State)
	require.Equal(t, 1, f.refreshCount())
	f.unreadable = false
	f.now = first.Add(3 * time.Hour)
	require.NoError(t, f.service.Pass(t.Context(), f.now))
	require.Equal(t, store.ConfirmationRetry, f.records(t)[0].State)
	f.now = first.Add(4 * time.Hour)
	require.NoError(t, f.service.Pass(t.Context(), f.now))
	require.Equal(t, store.ConfirmationMismatch, f.records(t)[0].State)
	require.Equal(t, 2, f.refreshCount())
}

func TestAcceptanceShortPassIntervalStillAllowsTwoHours(t *testing.T) {
	f := newAcceptanceFixture(t, "silo", 10*time.Minute)
	f.save(t, 1, "downloadFolderImported", f.title(), map[string]any{"data": map[string]string{"importedPath": f.title().Files[0].Path}})
	f.dispatch(t)
	first := f.now
	for minute := 10; minute <= 120; minute += 10 {
		f.now = first.Add(time.Duration(minute) * time.Minute)
		require.NoError(t, f.service.Pass(t.Context(), f.now))
		want := store.ConfirmationPending
		if minute >= 60 {
			want = store.ConfirmationRetry
		}
		if minute == 120 {
			want = store.ConfirmationMismatch
		}
		require.Equal(t, want, f.records(t)[0].State)
	}
	require.Equal(t, first.Add(2*time.Hour), f.records(t)[0].FinishedAt)
	require.Equal(t, 2, f.refreshCount())
}

func TestAcceptanceNewActivityFencesInFlightConfirmation(t *testing.T) {
	f := newAcceptanceFixture(t, "silo", time.Hour)
	f.save(t, 1, "downloadFolderImported", f.title(), map[string]any{"data": map[string]string{"importedPath": f.title().Files[0].Path}})
	f.dispatch(t)
	f.now = f.now.Add(time.Hour)
	started, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	var releaseOnce sync.Once
	releaseRead := func() { releaseOnce.Do(func() { close(release) }) }
	defer releaseRead()
	f.beforeRead = func() { once.Do(func() { close(started); <-release }) }
	done := make(chan error, 1)
	go func() { done <- f.service.Pass(t.Context(), f.now) }()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("confirmation never reached the HTTP fixture")
	}
	title := f.title()
	title.Files[0].Path = title.Path + "/replacement.mkv"
	f.save(t, 2, "downloadFolderImported", title, map[string]any{"data": map[string]string{"importedPath": title.Files[0].Path}})
	releaseRead()
	require.NoError(t, <-done)
	require.Equal(t, store.ConfirmationPending, f.records(t)[0].State)
	require.Equal(t, 1, f.refreshCount(), "stale read must not send a retry")
	f.dispatch(t)
	row := f.records(t)[0]
	require.Equal(t, f.now, row.FirstSentAt)
	gotFiles := row.Expected
	require.Equal(t, title.Files, gotFiles)
	require.Equal(t, store.ConfirmationPending, row.State)
	require.Equal(t, 2, f.refreshCount())
}

func TestAcceptancePlexRequiresMatchingSizeWhileSiloRequiresPresence(t *testing.T) {
	for _, kind := range []string{"silo", "plex"} {
		t.Run(kind, func(t *testing.T) {
			f := newAcceptanceFixture(t, kind, time.Hour)
			f.files = []store.ArrFile{{Path: "/media/Movies/Old {tmdb-7}/movie.mkv", Size: 999}}
			f.save(t, 1, "downloadFolderImported", f.title(), map[string]any{"data": map[string]string{"importedPath": f.title().Files[0].Path}})
			f.dispatch(t)
			f.now = f.now.Add(time.Hour)
			require.NoError(t, f.service.Pass(t.Context(), f.now))
			require.Equal(t, 1, f.reads)
			for _, folder := range f.refreshPaths {
				require.Equal(t, fileRoot, folder)
			}
			want := store.ConfirmationConfirmed
			if kind == "plex" {
				want = store.ConfirmationRetry
			}
			require.Equal(t, want, f.records(t)[0].State)
			f.files[0].Size = 123
			f.now = f.now.Add(time.Hour)
			require.NoError(t, f.service.Pass(t.Context(), f.now))
			require.Equal(t, store.ConfirmationConfirmed, f.records(t)[0].State)
		})
	}
}

func TestAcceptanceDeletedFolder400BecomesMismatchAfterFiveWithoutRefresh(t *testing.T) {
	f := newAcceptanceFixture(t, "silo", time.Hour)
	f.now = time.Date(2026, 11, 5, 1, 0, 0, 0, time.Local)
	title := f.title()
	title.Removed, title.Files = true, nil
	f.gonePaths = map[string]bool{"/media/Movies/Old {tmdb-7}": true}
	f.files = []store.ArrFile{{Path: "/media/Movies/Old {tmdb-7}/movie.mkv", Size: 123}}
	require.NoError(t, f.db.SaveArrWebhook(t.Context(), f.source, store.ArrEvent{TitleID: title.ID, TitleKey: title.Key, Type: "MovieDelete", Date: f.now,
		Payload: json.RawMessage(`{"movie":{"folderPath":"/arr/Movies/Old {tmdb-7}"}}`)}, title))
	f.now = f.now.Add(2 * time.Minute)
	require.Error(t, f.service.Dispatch(t.Context(), f.now))
	f.now = time.Date(2026, 11, 5, 5, 0, 0, 0, time.Local)
	require.NoError(t, f.service.Pass(t.Context(), f.now))
	require.Zero(t, f.reads, "05:00 itself is not after the scan window")
	f.now = f.now.Add(time.Minute)
	require.NoError(t, f.service.Pass(t.Context(), f.now))
	require.Equal(t, store.ConfirmationMismatch, f.records(t)[0].State)
	require.Equal(t, 1, f.refreshCount(), "a vanished deleted folder is left to Silo's daily scan")
}

func TestAcceptanceRename400DoesNotWaitForDailyScan(t *testing.T) {
	f := newAcceptanceFixture(t, "silo", time.Hour)
	title := f.title()
	old := title.Files[0].Path
	title.Path, title.Key = "/arr/Movies/New {tmdb-7}", "/arr/Movies/New {tmdb-7}"
	title.Files[0].Path = title.Path + "/new.mkv"
	f.files = []store.ArrFile{{Path: "/media/Movies/New {tmdb-7}/new.mkv", Size: 123}}
	f.gonePaths = map[string]bool{"/media/Movies/Old {tmdb-7}": true}
	f.save(t, 1, "movieFileRenamed", title, map[string]any{"data": map[string]string{"sourcePath": old, "path": title.Files[0].Path}})
	f.now = f.now.Add(2 * time.Minute)
	require.Error(t, f.service.Dispatch(t.Context(), f.now))
	require.Equal(t, 2, f.refreshCount(), "the new folder refresh is the rename fallback")
	f.now = f.now.Add(time.Hour)
	require.NoError(t, f.service.Pass(t.Context(), f.now))
	for _, row := range f.records(t) {
		require.Equal(t, store.ConfirmationConfirmed, row.State)
		require.True(t, row.DailyScanAfter.IsZero(), "rename is not a deleted-folder wait")
	}
}

func TestAcceptanceRunPassesChecksStartupThenConfiguredCadence(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newAcceptanceFixture(t, "silo", time.Hour)
		f.save(t, 1, "downloadFolderImported", f.title(), map[string]any{"data": map[string]string{"importedPath": f.title().Files[0].Path}})
		f.dispatch(t)
		first, started := f.now, time.Now()
		f.clock = func() time.Time { return first.Add(time.Hour + time.Since(started)) }
		f.newService()
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		done := make(chan error, 1)
		go func() { done <- f.service.RunPasses(ctx) }()
		synctest.Wait()
		require.Equal(t, store.ConfirmationRetry, f.records(t)[0].State, "startup consumes already-due observations")
		time.Sleep(time.Hour - time.Nanosecond)
		synctest.Wait()
		require.Equal(t, store.ConfirmationRetry, f.records(t)[0].State)
		time.Sleep(time.Nanosecond)
		synctest.Wait()
		require.Equal(t, store.ConfirmationMismatch, f.records(t)[0].State)
		require.Equal(t, 2, f.refreshCount())
		cancel()
		synctest.Wait()
		require.NoError(t, <-done)
	})
}

func TestAcceptanceHundredDueTitlesFinishWithinPassInterval(t *testing.T) {
	f := newAcceptanceFixture(t, "silo", time.Hour)
	for id := int64(1); id <= 100; id++ {
		title := f.title()
		title.ID = id
		title.Path = fmt.Sprintf("/arr/Movies/Title {tmdb-%d}", id)
		title.Key, title.ExternalID = title.Path, fmt.Sprintf("tmdb:%d", id)
		title.Files[0].Path = title.Path + "/movie.mkv"
		f.save(t, id, "downloadFolderImported", title, map[string]any{"data": map[string]string{"importedPath": title.Files[0].Path}})
	}
	f.dispatch(t)
	require.Equal(t, 100, f.refreshCount())
	f.now = f.now.Add(time.Hour)
	require.NoError(t, f.service.Pass(t.Context(), f.now))
	require.Equal(t, 100, f.reads)
	require.Equal(t, 200, f.refreshCount())
	f.now = f.now.Add(time.Hour)
	require.NoError(t, f.service.Pass(t.Context(), f.now))
	for _, row := range f.records(t) {
		require.Equal(t, store.ConfirmationMismatch, row.State)
	}
	reads := f.reads
	f.now = f.now.Add(time.Hour)
	require.NoError(t, f.service.Pass(t.Context(), f.now))
	require.Equal(t, reads, f.reads, "terminal observations cause no further API reads")
	require.Equal(t, 200, f.refreshCount())
}

type acceptanceFixture struct {
	db            *store.Store
	service       *dispatch.Service
	source        store.Connection
	now           time.Time
	interval      time.Duration
	database      string
	anchor        string
	kind          string
	files         []store.ArrFile
	unreadable    bool
	beforeRead    func()
	beforeRefresh func()
	clock         func() time.Time
	gonePaths     map[string]bool
	mu            sync.Mutex
	refreshPaths  []string
	refreshHosts  []string
	reads         int
	notices       []string
	omitSize      bool
}

func newAcceptanceFixture(t *testing.T, kind string, interval time.Duration) *acceptanceFixture {
	t.Helper()
	dir := t.TempDir()
	f := &acceptanceFixture{kind: kind, interval: interval, now: time.Date(2026, 11, 5, 12, 0, 0, 0, time.UTC), database: filepath.Join(dir, "acceptance.db"), anchor: filepath.Join(dir, "anchor")}
	var err error
	f.db, err = storetest.Open(t.Context(), f.database, store.WithClock(func() time.Time { return f.now }))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, f.db.Close()) })
	require.NoError(t, os.WriteFile(f.anchor, nil, 0o600))
	_, err = f.db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Refreshes: true}, Kind: kind, URL: "http://media.invalid", ProfileID: "admin",
		Mapping: store.PathMapping{From: "/arr", To: "/media"}, Libraries: []store.Library{{ID: "movies", Paths: []string{"/media/Movies"}}}, SelectedLibraries: []string{"movies"}}, "media-token")
	require.NoError(t, err)
	f.source, err = f.db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Refreshes: true}, Kind: "radarr", URL: "http://arr.invalid"}, "arr-token")
	require.NoError(t, err)
	f.newService()
	return f
}

func (f *acceptanceFixture) newService() {
	transport := dispatchTransport(func(r *http.Request) (*http.Response, error) {
		f.mu.Lock()
		if r.URL.Host == "discord.test" {
			defer f.mu.Unlock()
			var body struct{ Content string }
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				return nil, err
			}
			f.notices = append(f.notices, body.Content)
			return &http.Response{StatusCode: http.StatusNoContent, Body: http.NoBody}, nil
		}
		refresh := r.Method == http.MethodPost || strings.HasSuffix(r.URL.Path, "/refresh")
		if refresh {
			name := r.URL.Query().Get("path")
			beforeRefresh := f.beforeRefresh
			gone := false
			if r.Method == http.MethodPost {
				var input struct {
					Path string `json:"path"`
				}
				if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
					f.mu.Unlock()
					return nil, err
				}
				name = input.Path
				gone = f.gonePaths[name]
			}
			f.refreshPaths = append(f.refreshPaths, name)
			f.refreshHosts = append(f.refreshHosts, r.URL.Host)
			f.mu.Unlock()
			if beforeRefresh != nil {
				beforeRefresh()
			}
			if gone {
				return &http.Response{StatusCode: http.StatusBadRequest, Body: io.NopCloser(strings.NewReader(`{"detail":"Path does not exist"}`))}, nil
			}
			return &http.Response{StatusCode: http.StatusAccepted, Body: io.NopCloser(strings.NewReader(""))}, nil
		}
		f.reads++
		files := append([]store.ArrFile(nil), f.files...)
		unreadable, beforeRead := f.unreadable, f.beforeRead
		f.mu.Unlock()
		if beforeRead != nil {
			beforeRead()
		}
		status := http.StatusOK
		var payload any
		if f.kind == "silo" || r.URL.Host == "silo.invalid" {
			versions := make([]map[string]any, 0, len(files))
			for _, file := range files {
				versions = append(versions, map[string]any{"file_path": file.Path, "file_size": file.Size})
			}
			payload = map[string]any{"versions": versions}
		} else {
			items := make([]map[string]any, 0, len(files))
			for _, file := range files {
				part := map[string]any{"file": file.Path}
				if !f.omitSize {
					part["size"] = file.Size
				}
				items = append(items, map[string]any{"guid": "tmdb://7", "Media": []any{map[string]any{"Part": []any{part}}}})
			}
			payload = map[string]any{"MediaContainer": map[string]any{"size": len(items), "Metadata": items}}
		}
		body, err := json.Marshal(payload)
		if err != nil {
			return nil, err
		}
		if unreadable {
			status = http.StatusServiceUnavailable
		}
		return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(string(body)))}, nil
	})
	f.service = dispatch.New(f.db, 2*time.Minute, zerolog.Nop(), transport, dispatch.WithAnchorPath(f.anchor), dispatch.WithClock(func() time.Time {
		if f.clock != nil {
			return f.clock()
		}
		return f.now
	}), dispatch.WithPassInterval(f.interval))
}

func (f *acceptanceFixture) title() store.ArrTitle {
	return store.ArrTitle{ID: 7, Key: "/arr/Movies/Old {tmdb-7}", Name: "Test", Path: "/arr/Movies/Old {tmdb-7}", ExternalID: "tmdb:7", Files: []store.ArrFile{{Path: "/arr/Movies/Old {tmdb-7}/movie.mkv", Size: 123}}}
}

func (f *acceptanceFixture) save(t *testing.T, historyID int64, eventType string, title store.ArrTitle, payload any) {
	t.Helper()
	data, err := json.Marshal(payload)
	require.NoError(t, err)
	require.NoError(t, f.db.SaveArrPoll(t.Context(), f.source, f.now, []store.ArrEvent{{HistoryID: historyID, TitleID: title.ID, TitleKey: title.Key, Type: eventType, Date: f.now, Payload: data}}, []store.ArrTitle{title}, false))
}

func (f *acceptanceFixture) dispatch(t *testing.T) {
	t.Helper()
	f.now = f.now.Add(2 * time.Minute)
	require.NoError(t, f.service.Dispatch(t.Context(), f.now))
}

func (f *acceptanceFixture) records(t *testing.T) []store.RefreshConfirmation {
	t.Helper()
	rows, err := f.db.RefreshConfirmations(t.Context())
	require.NoError(t, err)
	require.NotEmpty(t, rows)
	return rows
}

func (f *acceptanceFixture) refreshCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.refreshPaths)
}

func TestAcceptancePlexPauseKeepsRetryReceiptAcrossRestart(t *testing.T) {
	ctx := t.Context()
	f := newAcceptanceFixture(t, "plex", time.Hour)
	title := f.title()
	payload := map[string]any{"data": map[string]string{"importedPath": title.Files[0].Path}}
	f.save(t, 1, "downloadFolderImported", title, payload)
	f.dispatch(t)
	f.now = f.now.Add(time.Hour)
	require.NoError(t, f.service.Pass(ctx, f.now))
	receipt := f.records(t)[0]
	require.Equal(t, store.ConfirmationRetry, receipt.State)
	require.Equal(t, 2, f.refreshCount())
	pause := func(paused bool) {
		t.Helper()
		snap, err := f.db.GroupSettings(ctx)
		require.NoError(t, err)
		snap.Settings.Connections[receipt.ServerID] = groups.Uses{Refreshes: true, Paused: paused}
		require.NoError(t, f.db.SaveGroupSettings(ctx, snap, snap.Settings))
	}
	pause(true)
	require.NoError(t, f.db.Close())
	var err error
	f.db, err = storetest.Open(ctx, f.database, store.WithClock(func() time.Time { return f.now }))
	require.NoError(t, err)
	f.newService()
	f.now = f.now.Add(time.Hour)
	require.NoError(t, f.service.Pass(ctx, f.now))
	require.Equal(t, 1, f.reads)
	require.Equal(t, receipt, f.records(t)[0])
	pause(false)
	f.save(t, 1, "downloadFolderImported", title, payload)
	f.dispatch(t)
	require.NoError(t, f.service.Pass(ctx, f.now))
	final := f.records(t)
	require.Len(t, final, 1)
	require.Equal(t, store.ConfirmationMismatch, final[0].State)
	require.Equal(t, receipt.RetryAt, final[0].RetryAt)
	require.Equal(t, 2, f.refreshCount(), "duplicate delivery must not repeat either refresh")
}
