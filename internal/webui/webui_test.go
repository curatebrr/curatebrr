// SPDX-License-Identifier: GPL-2.0-or-later

package webui_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
	"github.com/curatebrr/curatebrr/internal/store/storetest"
	"github.com/curatebrr/curatebrr/internal/webui"
)

type commands struct{}

func (commands) RefreshNow(context.Context, string, string) error { return nil }
func (commands) SendHeldNow(context.Context, string) error        { return nil }

type anchor bool

func (a anchor) AnchorState(context.Context) (bool, error) { return bool(a), nil }

type fixture struct {
	db             *store.Store
	source, server store.Connection
	router         http.Handler
	at             time.Time
}

func setup(t *testing.T, kind string) fixture {
	t.Helper()
	db, err := storetest.Open(t.Context(), filepath.Join(t.TempDir(), "ui.db"), storetest.BeforeHistory())
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	source, err := db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Refreshes: true}, Webhook: &store.WebhookCredentials{Username: "test", PasswordHash: "fixture"}, Kind: kind, Name: kind, URL: "http://arr"}, "secret")
	require.NoError(t, err)
	server, err := db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Refreshes: true}, Kind: "plex", Name: "Plex", URL: "http://plex", Libraries: []store.Library{{ID: "library", Name: "Library", Paths: []string{"/Media"}}}, SelectedLibraries: []string{"library"}}, "secret")
	require.NoError(t, err)
	return fixture{db, source, server, webui.New(db, commands{}, anchor(true), "/anchor", 2*time.Minute, 90*time.Minute).Routes(), time.Date(2026, 11, 7, 12, 0, 0, 0, time.UTC)}
}

type activity struct {
	Items []struct{ ID, Title, Detail, State, Note string }
}

func (f fixture) get(t *testing.T, route string, body any) {
	t.Helper()
	response := httptest.NewRecorder()
	f.router.ServeHTTP(response, httptest.NewRequestWithContext(t.Context(), "GET", route, nil))
	require.Equal(t, 200, response.Code, response.Body.String())
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), body))
}
func (f fixture) save(t *testing.T, events ...store.ArrEvent) {
	t.Helper()
	title := store.ArrTitle{ID: 1, Key: "/Media/Show", Path: "/Media/Show", Name: "Show", Files: []store.ArrFile{{Path: "/Media/Show/Season 01/current.mkv", Size: 100}}}
	for i := range events {
		events[i].TitleID = 1
		events[i].TitleKey = title.Key
		events[i].Date = f.at
		events[i].HistoryID = int64(i + 1)
	}
	require.NoError(t, f.db.SaveArrPoll(t.Context(), f.source, f.at, events, []store.ArrTitle{title}, false))
}
func TestActivityDeletionForUpgrade(t *testing.T) {
	for _, kind := range []string{"radarr", "sonarr"} {
		t.Run(kind, func(t *testing.T) {
			f := setup(t, kind)
			eventType := "movieFileDeleted"
			if kind == "sonarr" {
				eventType = "episodeFileDeleted"
			}
			f.save(t, store.ArrEvent{Type: eventType, Payload: json.RawMessage(`{"data":{"path":"/Media/Show/current.mkv","reason":"Upgrade"}}`)})
			var result activity
			f.get(t, "/ui/activity", &result)
			require.Len(t, result.Items, 1)
			require.Equal(t, "Upgrade", result.Items[0].Detail)
		})
	}
}

func TestActivityExcludesUnrelatedHistory(t *testing.T) {
	f := setup(t, "radarr")
	f.save(t,
		store.ArrEvent{Type: "downloadFolderImported", Payload: json.RawMessage(`{"data":{"importedPath":"/Media/Show/current.mkv"}}`)},
		store.ArrEvent{Type: "grabbed", Payload: json.RawMessage(`{}`)},
		store.ArrEvent{Type: "downloadFailed", Payload: json.RawMessage(`{"isUpgrade":true}`)},
	)
	var result activity
	f.get(t, "/ui/activity", &result)
	require.Len(t, result.Items, 1)
	require.Equal(t, "Import", result.Items[0].Detail)
	var timeline struct{ Events []struct{ State string } }
	f.get(t, "/activity/"+result.Items[0].ID+"/events", &timeline)
	require.Len(t, timeline.Events, 1)
}

func TestActivityUsesIngestionSeasonFolder(t *testing.T) {
	for _, payload := range []string{
		`{"sourceTitle":"/Media/Show/Season 01/old.mkv","data":{"reason":"Manual"}}`,
		`{"data":{"relativePath":"Season 01/old.mkv","reason":"Manual"}}`,
		`{"data":{"sourceRelativePath":"Season 01/old.mkv","relativePath":"Season 02/new.mkv"}}`,
	} {
		t.Run(payload, func(t *testing.T) {
			f := setup(t, "sonarr")
			eventType := "episodeFileDeleted"
			if strings.Contains(payload, "sourceRelativePath") {
				eventType = "episodeFileRenamed"
			}
			f.save(t, store.ArrEvent{Type: eventType, Payload: json.RawMessage(payload)})
			pending, err := f.db.PendingRefreshFolder(t.Context(), "/Media/Show/Season 01")
			require.NoError(t, err)
			require.NotEmpty(t, pending)
			require.NoError(t, f.db.HoldPendingRefresh(t.Context(), f.server, pending))
			require.NoError(t, f.db.CompleteRefresh(t.Context(), pending, nil))
			var result activity
			f.get(t, "/ui/activity", &result)
			require.Len(t, result.Items, 1)
			require.Equal(t, "Held", result.Items[0].State)
		})
	}
}

func TestActivityRowsNameTheirTitlePage(t *testing.T) {
	type row struct {
		Title    string
		TitleRef map[string]any
	}
	f := setup(t, "sonarr")
	title := store.ArrTitle{ID: 1, Key: "/Media/Show", Path: "/Media/Show", Name: "Show", ExternalID: "tvdb:42", Files: []store.ArrFile{{Path: "/Media/Show/Season 01/one.mkv", Size: 100}}}
	require.NoError(t, f.db.SaveArrPoll(t.Context(), f.source, f.at, []store.ArrEvent{{Type: "downloadFolderImported", TitleID: 1, TitleKey: title.Key, Date: f.at, HistoryID: 1,
		Payload: json.RawMessage(`{"data":{"importedPath":"/Media/Show/Season 01/one.mkv"}}`)}}, []store.ArrTitle{title}, false))
	lidarr, err := f.db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Requests: true, Refreshes: true}, Kind: "lidarr", Webhook: &store.WebhookCredentials{Username: "test", PasswordHash: "fixture"}, Name: "lidarr", URL: "http://lidarr"}, "secret")
	require.NoError(t, err)
	require.NoError(t, f.db.SaveLidarrWebhook(t.Context(), lidarr, store.ArrEvent{Type: "Download", Date: f.at.Add(time.Minute), Payload: json.RawMessage(`{"artist":{"mbId":"artist-mbid"}}`)}, []string{"/Media/Album"}))
	require.NoError(t, f.db.RecordUIRefreshSent(t.Context(), f.server, "/Media/Album", f.at.Add(2*time.Minute), false))
	show, err := f.db.PendingRefreshFolder(t.Context(), "/Media/Show/Season 01")
	require.NoError(t, err)
	require.NotEmpty(t, show)
	require.NoError(t, f.db.HoldPendingRefresh(t.Context(), f.server, show))
	pending, err := f.db.PendingRefreshes(t.Context())
	require.NoError(t, err)
	require.NoError(t, f.db.CompleteRefresh(t.Context(), pending, nil))

	var result struct{ Items []row }
	f.get(t, "/ui/activity", &result)
	require.ElementsMatch(t, []row{
		{"Show", map[string]any{"kind": "series", "tvdbId": 42.0}},
		{"Album", map[string]any{"kind": "artist", "foreignArtistId": "artist-mbid"}},
	}, result.Items)
}

func TestActivityLidarrTimelineIncludesSentReceipt(t *testing.T) {
	f := setup(t, "lidarr")
	folder := "/Media/Album"
	require.NoError(t, f.db.SaveLidarrWebhook(t.Context(), f.source, store.ArrEvent{Type: "Download", Date: f.at, Payload: json.RawMessage(`{}`)}, []string{folder}))
	sent := f.at.Add(time.Minute)
	require.NoError(t, f.db.RecordUIRefreshSent(t.Context(), f.server, folder, sent, false))
	pending, err := f.db.PendingRefreshes(t.Context())
	require.NoError(t, err)
	require.NoError(t, f.db.CompleteRefresh(t.Context(), pending, nil))
	var result activity
	f.get(t, "/ui/activity", &result)
	require.Len(t, result.Items, 1)
	var timeline struct {
		Events []struct {
			State      string
			OccurredAt time.Time
		}
	}
	f.get(t, "/activity/"+result.Items[0].ID+"/events", &timeline)
	require.Len(t, timeline.Events, 2)
	require.Equal(t, "Refresh sent", timeline.Events[0].State)
	require.Equal(t, sent, timeline.Events[0].OccurredAt)
}

func TestServersShowNoURLCredentialsQueryOrFragment(t *testing.T) {
	f := setup(t, "radarr")
	remote := url.URL{Scheme: "http", User: url.UserPassword("owner", "fixture"), Host: "plex.lan:32400", Path: "/base", RawQuery: "X-Plex-Token=fixture", Fragment: "frag"}
	_, err := f.db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Refreshes: true}, Kind: "plex", Name: "Plex Remote", URL: remote.String(), Libraries: []store.Library{{ID: "remote", Name: "Remote", Paths: []string{"/Remote"}}}, SelectedLibraries: []string{"remote"}}, "secret")
	require.NoError(t, err)
	var result struct {
		Items []struct{ Name, URL string }
	}
	f.get(t, "/servers", &result)
	urls := map[string]string{}
	for _, item := range result.Items {
		urls[item.Name] = item.URL
	}
	assert.Equal(t, "http://plex.lan:32400/base", urls["Plex Remote"])
}

func TestServersNextPassUsesConfiguredInterval(t *testing.T) {
	f := setup(t, "radarr")
	var result struct {
		Items []struct{ LastPass, NextPass *time.Time }
	}
	f.get(t, "/servers", &result)
	require.Len(t, result.Items, 1)
	require.Nil(t, result.Items[0].LastPass)
	require.Nil(t, result.Items[0].NextPass)
	require.NoError(t, f.db.RecordUIPass(t.Context(), f.at))
	f.get(t, "/servers", &result)
	require.Equal(t, &f.at, result.Items[0].LastPass)
	require.NotNil(t, result.Items[0].NextPass)
	require.Equal(t, f.at.Add(90*time.Minute), *result.Items[0].NextPass)
}

func TestActivityRenameShowsRemainingFolderWork(t *testing.T) {
	for _, state := range []string{"Held", "Waiting"} {
		t.Run(state, func(t *testing.T) {
			f := setup(t, "sonarr")
			f.save(t, store.ArrEvent{Type: "episodeFileRenamed", Payload: json.RawMessage(`{"data":{"sourceRelativePath":"Season 01/old.mkv","relativePath":"Season 02/new.mkv"}}`)})
			oldPending, err := f.db.PendingRefreshFolder(t.Context(), "/Media/Show/Season 01")
			require.NoError(t, err)
			targets, err := f.db.RefreshTargets(t.Context(), f.server, "/Media/Show/Season 01", oldPending)
			require.NoError(t, err)
			require.Len(t, targets, 1)
			require.NoError(t, f.db.RecordRefreshSent(t.Context(), f.server, targets, f.at, false))
			require.NoError(t, f.db.CompleteRefresh(t.Context(), oldPending, nil))
			newPending, err := f.db.PendingRefreshFolder(t.Context(), "/Media/Show/Season 02")
			require.NoError(t, err)
			if state == "Held" {
				require.NoError(t, f.db.HoldPendingRefresh(t.Context(), f.server, newPending))
				require.NoError(t, f.db.CompleteRefresh(t.Context(), newPending, nil))
			}
			var result activity
			f.get(t, "/ui/activity?state="+state, &result)
			require.Len(t, result.Items, 1, "new-folder work must remain visible after the old-folder send")
			require.Equal(t, state, result.Items[0].State)
		})
	}
}

func TestActivityRenameShowsMismatchAfterOldFolderConfirmed(t *testing.T) {
	f := setup(t, "sonarr")
	f.save(t, store.ArrEvent{Type: "episodeFileRenamed", Payload: json.RawMessage(`{"data":{"sourceRelativePath":"Season 01/old.mkv","relativePath":"Season 02/new.mkv"}}`)})
	for i, folder := range []string{"/Media/Show/Season 01", "/Media/Show/Season 02"} {
		pending, err := f.db.PendingRefreshFolder(t.Context(), folder)
		require.NoError(t, err)
		targets, err := f.db.RefreshTargets(t.Context(), f.server, folder, pending)
		require.NoError(t, err)
		require.Len(t, targets, 1)
		require.NoError(t, f.db.RecordRefreshSent(t.Context(), f.server, targets, f.at, false))
		require.NoError(t, f.db.CompleteRefresh(t.Context(), pending, nil))
		rows, err := f.db.RefreshConfirmations(t.Context())
		require.NoError(t, err)
		for _, row := range rows {
			if row.Folder != folder {
				continue
			}
			next := row
			next.State = store.ConfirmationConfirmed
			if i == 1 {
				next.State = store.ConfirmationMismatch
			}
			next.FinishedAt = f.at.Add(time.Hour)
			previous := row
			previous.CredentialRevision = f.server.CredentialRevision
			updated, err := f.db.AdvanceConfirmation(t.Context(), previous, next)
			require.NoError(t, err)
			require.True(t, updated)
		}
	}
	for _, route := range []string{"/ui/activity", "/ui/activity?state=Mismatch"} {
		var result activity
		f.get(t, route, &result)
		require.Len(t, result.Items, 1, "rename must remain visible under the mismatch filter")
		require.Equal(t, "Mismatch", result.Items[0].State)
		require.Equal(t, "Still different after retry and the next pass.", result.Items[0].Note)
	}
}

func TestMismatchesNameListsWithoutFiles(t *testing.T) {
	f := setup(t, "radarr")
	title := store.ArrTitle{ID: 1, Key: "/Media/One", Name: "One", Path: "/Media/One", Files: []store.ArrFile{{Path: "/Media/One/one.mkv", Size: 10}}}
	file := store.LibraryFile{LibraryID: "library", Path: title.Files[0].Path, Size: 10}
	type list struct{ Name, Kind, Library string }
	check := func(titles []store.ArrTitle, files []store.LibraryFile, want ...list) {
		t.Helper()
		f.at = f.at.Add(time.Hour)
		before, err := f.db.ArrTitles(t.Context(), f.source.ID)
		require.NoError(t, err)
		require.NoError(t, f.db.SaveLibraryCompare(t.Context(), f.server, []store.CompareSource{{Connection: f.source, Before: before, Titles: titles}}, files, nil, false, f.at, "", nil, ""))
		var result struct{ Unanswered []list }
		f.get(t, "/mismatches", &result)
		require.NotNil(t, result.Unanswered)
		require.ElementsMatch(t, want, result.Unanswered)
	}
	titles, files := []store.ArrTitle{title}, []store.LibraryFile{file}
	check(nil, nil)
	check(titles, files)
	check(titles, nil, list{"Plex", "plex", "Library"})
	check(nil, files, list{"radarr", "radarr", ""})
	check(nil, nil, list{"Plex", "plex", "Library"}, list{"radarr", "radarr", ""})
	check(titles, files)
	check(titles, nil, list{"Plex", "plex", "Library"})
	f.server.SelectedLibraries = nil
	_, err := f.db.UpdateConnection(t.Context(), f.server, nil)
	require.NoError(t, err)
	var result struct{ Unanswered []list }
	f.get(t, "/mismatches", &result)
	require.Empty(t, result.Unanswered, "a deselected library is no longer compared")
}

func TestMismatchUnknownToArrHasNoArrKind(t *testing.T) {
	f := setup(t, "radarr")
	observation := store.RefreshConfirmation{
		Origin: "compare", LibraryID: "library", Difference: "unknown to arr", ServerID: f.server.ID, ServerRevision: f.server.Revision,
		ConnectionID: f.server.ID, TitleID: 99, SourceKind: "radarr", Folder: "/Media/Unknown",
		Title:  store.ArrTitle{ID: 99, Key: "/Media/Unknown/unknown.mkv", Name: "unknown.mkv", Path: "/Media/Unknown"},
		Absent: []string{"/Media/Unknown/unknown.mkv"}, Removal: true, State: store.ConfirmationMismatch, FinishedAt: f.at,
		Seen: []store.ArrFile{{Path: "/Media/Unknown/unknown.mkv", Size: 123}},
	}
	require.NoError(t, f.db.SaveLibraryCompare(t.Context(), f.server, nil,
		[]store.LibraryFile{{LibraryID: "library", Path: "/Media/Unknown/unknown.mkv", Size: 123}}, []store.RefreshConfirmation{observation},
		true, f.at, f.at.Format(time.DateOnly), nil, ""))
	var result struct {
		Items []struct {
			Detail     string
			SourceKind *string `json:"sourceKind"`
			ServerKind string  `json:"serverKind"`
		}
	}
	f.get(t, "/mismatches", &result)
	require.Len(t, result.Items, 1)
	require.Equal(t, "unknown to arr", result.Items[0].Detail)
	require.Nil(t, result.Items[0].SourceKind, "no arr expects a file the media server alone reports")
	require.Equal(t, "plex", result.Items[0].ServerKind)
}

func TestTitleRefreshShowsMismatchPerServer(t *testing.T) {
	f := setup(t, "sonarr")
	title := store.ArrTitle{ID: 1, Key: "/Media/Show", Path: "/Media/Show", Name: "Show", ExternalID: "tvdb:42", Files: []store.ArrFile{{Path: "/Media/Show/Season 01/current.mkv", Size: 100}}}
	events := make([]store.ArrEvent, 0, 7)
	for i := range 7 {
		events = append(events, store.ArrEvent{Type: "downloadFolderImported", TitleID: 1, TitleKey: title.Key, Date: f.at.Add(time.Duration(i) * time.Minute), HistoryID: int64(i + 1),
			Payload: json.RawMessage(`{"data":{"importedPath":"/Media/Show/Season 01/current.mkv"}}`)})
	}
	require.NoError(t, f.db.SaveArrPoll(t.Context(), f.source, f.at, events, []store.ArrTitle{title}, false))
	pending, err := f.db.PendingRefreshFolder(t.Context(), "/Media/Show/Season 01")
	require.NoError(t, err)
	require.NotEmpty(t, pending)
	targets, err := f.db.RefreshTargets(t.Context(), f.server, "/Media/Show/Season 01", pending)
	require.NoError(t, err)
	require.NoError(t, f.db.RecordRefreshSent(t.Context(), f.server, targets, f.at, false))
	require.NoError(t, f.db.CompleteRefresh(t.Context(), pending, nil))
	rows, err := f.db.RefreshConfirmations(t.Context())
	require.NoError(t, err)
	require.Len(t, rows, 1)
	next, previous := rows[0], rows[0]
	next.State, next.FinishedAt = store.ConfirmationMismatch, f.at.Add(time.Hour)
	next.Seen = []store.ArrFile{{Path: "/Media/Show/Season 01/old.mkv", Size: 90}}
	previous.CredentialRevision = f.server.CredentialRevision
	updated, err := f.db.AdvanceConfirmation(t.Context(), previous, next)
	require.NoError(t, err)
	require.True(t, updated)

	type row struct{ State, Server string }
	var result struct {
		Rows []struct {
			row
			Mismatch *struct{ Expected, Actual []store.ArrFile }
		}
		Events []struct{ State string }
	}
	f.get(t, "/titles/series/42/refresh", &result)
	require.Len(t, result.Rows, 1)
	require.Equal(t, row{"Mismatch", "Plex"}, result.Rows[0].row)
	require.NotNil(t, result.Rows[0].Mismatch)
	require.Equal(t, []store.ArrFile{{Path: "/Media/Show/Season 01/current.mkv", Size: 100}}, result.Rows[0].Mismatch.Expected)
	require.Equal(t, []store.ArrFile{{Path: "/Media/Show/Season 01/old.mkv", Size: 90}}, result.Rows[0].Mismatch.Actual)
	require.Equal(t, "Mismatch", result.Events[0].State, "newest event first")
	require.Len(t, result.Events, 5, "the title page shows the latest five events")

	var other struct{ Rows []row }
	f.get(t, "/titles/series/43/refresh", &other)
	require.Empty(t, other.Rows)
}

func TestTitleRefreshKeepsAnEarlierSeasonMismatchVisible(t *testing.T) {
	f := setup(t, "sonarr")
	title := store.ArrTitle{ID: 1, Key: "/Media/Show", Path: "/Media/Show", Name: "Show", ExternalID: "tvdb:42", Files: []store.ArrFile{
		{Path: "/Media/Show/Season 01/one.mkv", Size: 100}, {Path: "/Media/Show/Season 02/two.mkv", Size: 200}}}
	events := []store.ArrEvent{
		{Type: "downloadFolderImported", TitleID: 1, TitleKey: title.Key, Date: f.at, HistoryID: 1, Payload: json.RawMessage(`{"data":{"importedPath":"/Media/Show/Season 01/one.mkv"}}`)},
		{Type: "downloadFolderImported", TitleID: 1, TitleKey: title.Key, Date: f.at.Add(time.Minute), HistoryID: 2, Payload: json.RawMessage(`{"data":{"importedPath":"/Media/Show/Season 02/two.mkv"}}`)},
	}
	require.NoError(t, f.db.SaveArrPoll(t.Context(), f.source, f.at, events, []store.ArrTitle{title}, false))
	for i, folder := range []string{"/Media/Show/Season 01", "/Media/Show/Season 02"} {
		pending, err := f.db.PendingRefreshFolder(t.Context(), folder)
		require.NoError(t, err)
		require.NotEmpty(t, pending)
		targets, err := f.db.RefreshTargets(t.Context(), f.server, folder, pending)
		require.NoError(t, err)
		require.NoError(t, f.db.RecordRefreshSent(t.Context(), f.server, targets, f.at.Add(time.Duration(i)*10*time.Minute), false))
		require.NoError(t, f.db.CompleteRefresh(t.Context(), pending, nil))
	}
	rows, err := f.db.RefreshConfirmations(t.Context())
	require.NoError(t, err)
	require.Len(t, rows, 2)
	for _, previous := range rows {
		next := previous
		next.State, next.Seen, next.FinishedAt = store.ConfirmationConfirmed, next.Expected, f.at.Add(time.Hour)
		if previous.Folder == "/Media/Show/Season 01" {
			next.State, next.Seen = store.ConfirmationMismatch, []store.ArrFile{{Path: "/Media/Show/Season 01/old.mkv", Size: 90}}
		}
		previous.CredentialRevision = f.server.CredentialRevision
		updated, err := f.db.AdvanceConfirmation(t.Context(), previous, next)
		require.NoError(t, err)
		require.True(t, updated)
	}

	var result struct {
		Rows []struct {
			State    string
			Mismatch *struct{ Expected []store.ArrFile }
		}
		Events []struct{ State, Detail string }
	}
	f.get(t, "/titles/series/42/refresh", &result)
	require.Len(t, result.Rows, 1)
	require.Equal(t, "Mismatch", result.Rows[0].State, "Season 02's later confirmation does not hide Season 01's mismatch")
	require.NotNil(t, result.Rows[0].Mismatch)
	require.Equal(t, []store.ArrFile{{Path: "/Media/Show/Season 01/one.mkv", Size: 100}}, result.Rows[0].Mismatch.Expected)
	states := map[string]int{}
	for _, event := range result.Events {
		states[event.State]++
	}
	require.Equal(t, 1, states["Mismatch"], "the earlier season's events are collected")
	require.Equal(t, 1, states["Confirmed"])
}

func TestTitleRefreshKeepsAMismatchBesideAnotherSeasonsWork(t *testing.T) {
	for _, test := range []struct{ name, state string }{{"pending", "Waiting"}, {"held", "Held"}} {
		t.Run(test.name, func(t *testing.T) {
			f := setup(t, "sonarr")
			title := store.ArrTitle{ID: 1, Key: "/Media/Show", Path: "/Media/Show", Name: "Show", ExternalID: "tvdb:42", Files: []store.ArrFile{
				{Path: "/Media/Show/Season 01/one.mkv", Size: 100}, {Path: "/Media/Show/Season 02/two.mkv", Size: 200}}}
			imported := func(at time.Time, id int64, path string) store.ArrEvent {
				return store.ArrEvent{Type: "downloadFolderImported", TitleID: 1, TitleKey: title.Key, Date: at, HistoryID: id, Payload: json.RawMessage(`{"data":{"importedPath":"` + path + `"}}`)}
			}
			require.NoError(t, f.db.SaveArrPoll(t.Context(), f.source, f.at, []store.ArrEvent{imported(f.at, 1, "/Media/Show/Season 01/one.mkv")}, []store.ArrTitle{title}, false))
			pending, err := f.db.PendingRefreshFolder(t.Context(), "/Media/Show/Season 01")
			require.NoError(t, err)
			targets, err := f.db.RefreshTargets(t.Context(), f.server, "/Media/Show/Season 01", pending)
			require.NoError(t, err)
			require.NoError(t, f.db.RecordRefreshSent(t.Context(), f.server, targets, f.at, false))
			require.NoError(t, f.db.CompleteRefresh(t.Context(), pending, nil))
			rows, err := f.db.RefreshConfirmations(t.Context())
			require.NoError(t, err)
			require.Len(t, rows, 1)
			next, previous := rows[0], rows[0]
			next.State, next.FinishedAt = store.ConfirmationMismatch, f.at.Add(time.Hour)
			next.Seen = []store.ArrFile{{Path: "/Media/Show/Season 01/old.mkv", Size: 90}}
			previous.CredentialRevision = f.server.CredentialRevision
			updated, err := f.db.AdvanceConfirmation(t.Context(), previous, next)
			require.NoError(t, err)
			require.True(t, updated)

			// Six later Season 02 imports, newer than the mismatch, now owe a refresh.
			later := make([]store.ArrEvent, 0, 6)
			for i := range 6 {
				later = append(later, imported(f.at.Add(2*time.Hour+time.Duration(i)*time.Minute), int64(i+2), "/Media/Show/Season 02/two.mkv"))
			}
			require.NoError(t, f.db.SaveArrPoll(t.Context(), f.source, f.at.Add(3*time.Hour), later, []store.ArrTitle{title}, false))
			if test.state == "Held" {
				pending, err := f.db.PendingRefreshFolder(t.Context(), "/Media/Show/Season 02")
				require.NoError(t, err)
				require.NoError(t, f.db.HoldPendingRefresh(t.Context(), f.server, pending))
				require.NoError(t, f.db.CompleteRefresh(t.Context(), pending, nil))
			}

			var result struct {
				Rows []struct {
					State    string
					Mismatch *struct{ Expected, Actual []store.ArrFile }
				}
				Events []struct{ State, Detail string }
			}
			f.get(t, "/titles/series/42/refresh", &result)
			require.Len(t, result.Rows, 1)
			require.Equal(t, test.state, result.Rows[0].State)
			require.NotNil(t, result.Rows[0].Mismatch, "Season 01's mismatch stays on the row beside Season 02's work")
			require.Equal(t, []store.ArrFile{{Path: "/Media/Show/Season 01/old.mkv", Size: 90}}, result.Rows[0].Mismatch.Actual)
			require.Len(t, result.Events, 5)
			require.Equal(t, "Mismatch", result.Events[4].State, "newer imports do not push the unresolved mismatch out of the five events")
			require.Equal(t, "Import", result.Events[0].State)
		})
	}
}

func TestTitleRefreshArtistShowsWorkANewerImportOwes(t *testing.T) {
	for _, test := range []struct{ name, state string }{{"waiting", "Waiting"}, {"held", "Held"}, {"sent", "Sent"}} {
		t.Run(test.name, func(t *testing.T) {
			f := setup(t, "lidarr")
			folder := "/Media/Artist/Album"
			payload := json.RawMessage(`{"artist":{"mbId":"artist-mbid"},"album":{"title":"First light"}}`)
			require.NoError(t, f.db.SaveLidarrWebhook(t.Context(), f.source, store.ArrEvent{Type: "Download", Date: f.at, Payload: payload}, []string{folder}))
			require.NoError(t, f.db.RecordUIRefreshSent(t.Context(), f.server, folder, f.at.Add(time.Minute), false))
			pending, err := f.db.PendingRefreshes(t.Context())
			require.NoError(t, err)
			require.NoError(t, f.db.CompleteRefresh(t.Context(), pending, nil))

			// A repeat import into the same folder owes a new refresh.
			require.NoError(t, f.db.SaveLidarrWebhook(t.Context(), f.source, store.ArrEvent{Type: "Download", Date: f.at.Add(time.Hour), Payload: payload}, []string{folder}))
			pending, err = f.db.PendingRefreshes(t.Context())
			require.NoError(t, err)
			require.NotEmpty(t, pending)
			switch test.state {
			case "Held":
				require.NoError(t, f.db.HoldPendingRefresh(t.Context(), f.server, pending))
				require.NoError(t, f.db.CompleteRefresh(t.Context(), pending, nil))
			case "Sent":
				require.NoError(t, f.db.RecordUIRefreshSent(t.Context(), f.server, folder, f.at.Add(61*time.Minute), false))
				require.NoError(t, f.db.CompleteRefresh(t.Context(), pending, nil))
			}

			var result struct {
				Rows   []struct{ State, Note string }
				Events []struct{ State, Detail string }
			}
			f.get(t, "/titles/artist/artist-mbid/refresh", &result)
			require.Len(t, result.Rows, 1)
			require.Equal(t, test.state, result.Rows[0].State)
			require.Contains(t, result.Events, struct{ State, Detail string }{"Import", "lidarr imported First light."})
		})
	}
}

func TestArtistTimelineSeparatesSourcesAndReleases(t *testing.T) {
	ctx := t.Context()
	f := setup(t, "lidarr")
	other, err := f.db.CreateConnection(ctx, store.Connection{Uses: &groups.Uses{Refreshes: true}, Kind: "lidarr", Name: "Second", URL: "http://other", Webhook: &store.WebhookCredentials{Username: "second", PasswordHash: "test"}}, "secret")
	require.NoError(t, err)
	const artist = "aaaaaaaa-1111-2222-3333-444444444444"
	for i, tc := range []struct {
		source          store.Connection
		identity, title string
	}{
		{f.source, `"artist":{"mbId":"aaaaaaaa-1111-2222-3333-444444444444"}`, "First"},
		{f.source, `"Artist":{"MBId":"AAAAAAAA-1111-2222-3333-444444444444"}`, "Second"},
		{f.source, `"artist":{"mbId":"bbbbbbbb-1111-2222-3333-444444444444"}`, "Different"},
		{other, `"artist":{"mbId":"cccccccc-1111-2222-3333-444444444444"}`, "Unrelated"},
	} {
		at := f.at.Add(time.Duration(i) * time.Hour)
		folder := "/Media/" + tc.title
		payload := json.RawMessage(fmt.Sprintf(`{%s,"album":{"mbId":"%08d-1111-2222-3333-444444444444","title":"%s"}}`, tc.identity, i, tc.title))
		require.NoError(t, f.db.SaveLidarrWebhook(ctx, tc.source, store.ArrEvent{Type: "Download", Date: at, Payload: payload}, []string{folder}))
		require.NoError(t, f.db.RecordAlbumRefreshSent(ctx, f.server, folder, at, at))
		checks, err := f.db.AlbumChecks(ctx)
		require.NoError(t, err)
		require.Len(t, checks, 1)
		require.NoError(t, f.db.ConfirmAlbum(ctx, checks[0], at.Add(time.Minute), 1, 1, store.AlbumMatch{}))
		pending, err := f.db.PendingRefreshFolder(ctx, folder)
		require.NoError(t, err)
		require.NoError(t, f.db.CompleteRefresh(ctx, pending, nil))
	}
	all, err := f.db.AlbumConfirmations(ctx, time.Time{})
	require.NoError(t, err)
	require.Len(t, all, 4)
	var result struct {
		Rows []struct {
			State  string
			Albums struct {
				Confirmed int
				Latest    string
			}
		}
		Events []struct{ Detail string }
	}
	f.get(t, "/titles/artist/"+artist+"/refresh", &result)
	require.Len(t, result.Rows, 1)
	require.Equal(t, "Confirmed", result.Rows[0].State)
	require.Equal(t, 2, result.Rows[0].Albums.Confirmed)
	require.Equal(t, "Second", result.Rows[0].Albums.Latest)
	require.Len(t, result.Events, 4)
	for _, event := range result.Events {
		require.NotContains(t, event.Detail, "Different")
		require.NotContains(t, event.Detail, "Unrelated")
	}
}
