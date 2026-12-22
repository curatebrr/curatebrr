// SPDX-License-Identifier: GPL-2.0-or-later

package api_test

import (
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/api"
	"github.com/curatebrr/curatebrr/internal/auth"
	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
	"github.com/curatebrr/curatebrr/internal/webui"
)

func fileServer(t *testing.T, f *movieAPI, kind, library string) store.Connection {
	t.Helper()
	server, err := f.db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Requests: true, Refreshes: true},
		Name: "private-" + kind, Kind: kind, URL: "http://" + kind + ".invalid",
		Mapping:   store.PathMapping{From: "/arr", To: "/mounted"},
		Libraries: []store.Library{{ID: library, Type: "mixed"}}, SelectedLibraries: []string{library},
	}, "secret")
	require.NoError(t, err)
	return server
}

func recordFileRefresh(t *testing.T, f *movieAPI, title store.ArrTitle, servers []store.Connection, observe func(*store.RefreshConfirmation)) {
	t.Helper()
	ctx, now := t.Context(), f.db.RequestTime()
	event := store.ArrEvent{TitleID: title.ID, TitleKey: title.Key, Type: "downloadFolderImported", Date: now, Payload: []byte(`{"data":{"importedPath":"` + title.Files[0].Path + `"}}`)}
	require.NoError(t, f.db.SaveArrPoll(ctx, f.connection, now, []store.ArrEvent{event}, []store.ArrTitle{title}, false))
	pending, err := f.db.PendingRefreshFolder(ctx, title.Path)
	require.NoError(t, err)
	for _, server := range servers {
		rows, err := f.db.RefreshTargets(ctx, server, title.Path, pending)
		require.NoError(t, err)
		require.Len(t, rows, 1)
		rows[0].LibraryID = server.SelectedLibraries[0]
		rows[0].State = store.ConfirmationConfirmed
		observe(&rows[0])
		if rows[0].State == store.ConfirmationConfirmed {
			rows[0].MarkConfirmed(now)
		}
		require.NoError(t, f.db.RecordRefreshSent(ctx, server, rows, now, false))
	}
	require.NoError(t, f.db.CompleteRefresh(ctx, pending, servers))
}

func TestRequestFileConfirmation(t *testing.T) {
	for _, tc := range []struct {
		name, kind, change string
		size               int64
		confirmed          bool
	}{
		{"selected Jellyfin collection", "jellyfin", "", 42, true},
		{"selected Emby scope", "emby", "", 42, true},
		{"unknown collection", "jellyfin", "empty", 42, false},
		{"different Emby scope", "emby", "other", 42, false},
		{"wrong mapped file", "jellyfin", "path", 42, false},
		{"noncanonical reported file", "emby", "unclean", 42, false},
		{"wrong observed size", "emby", "size", 42, false},
		{"no positive size", "jellyfin", "", 0, false},
		{"comparison cannot confirm", "emby", "compare", 42, false},
		{"pending refresh", "jellyfin", "pending", 42, false},
		{"covering Silo takes priority", "emby", "silo", 42, false},
		{"Plex missing file does not block", "jellyfin", "plex", 42, true},
		{"server revision changed", "emby", "revision", 42, false},
		{"upgraded movie", "jellyfin", "upgrade", 42, false},
		{"new import supersedes evidence", "emby", "superseded", 42, false},
		{"unreadable server", "emby", "offline", 42, false},
		{"access revoked", "jellyfin", "denied", 42, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := confirmationAPI(t)
			ctx := t.Context()
			id, title := saveMovieImport(t, f, tc.size)
			server := fileServer(t, f, tc.kind, "12:scope")
			recordFileRefresh(t, f, title, []store.Connection{server}, func(row *store.RefreshConfirmation) {
				row.Seen = []store.ArrFile{{Path: "/mounted/Arrival/movie.mkv", Size: tc.size}}
				switch tc.change {
				case "empty":
					row.LibraryID = ""
				case "other":
					row.LibraryID = "12:other"
				case "path":
					row.Seen[0].Path = title.Files[0].Path
				case "unclean":
					row.Seen[0].Path = "/mounted/other/../Arrival/movie.mkv"
				case "size":
					row.Seen[0].Size++
				case "compare":
					row.Origin = "compare"
				case "pending":
					row.State = store.ConfirmationPending
				}
			})
			switch tc.change {
			case "silo", "plex":
				addVideoServer(t, f, tc.change, "Other", "/mounted")
			case "revision":
				server.Libraries[0].Name = "Renamed"
				_, err := f.db.UpdateConnection(ctx, server, nil)
				require.NoError(t, err)
			case "upgrade":
				title.Files[0].Size++
				require.NoError(t, f.db.SaveArrPoll(ctx, f.connection, f.db.RequestTime(), nil, []store.ArrTitle{title}, false))
			case "superseded":
				event := store.ArrEvent{TitleID: title.ID, TitleKey: title.Key, Type: "downloadFolderImported", Date: f.db.RequestTime(), Payload: []byte(`{"data":{"importedPath":"/arr/Arrival/movie.mkv"}}`)}
				require.NoError(t, f.db.SaveArrPoll(ctx, f.connection, event.Date, []store.ArrEvent{event}, []store.ArrTitle{title}, false))
			case "denied":
				require.NoError(t, f.db.SaveServerHealth(ctx, server, store.ServerHealth{LastError: "File refresh denied"}))
			case "offline":
				require.NoError(t, f.db.SaveServerHealth(ctx, server, store.ServerHealth{Failures: 1}))
			}
			if !tc.confirmed {
				result := readConfirmation(t, f, id, "imported", "")
				if tc.change != "silo" && tc.change != "pending" && tc.change != "offline" {
					require.Empty(t, result["mediaServers"])
				}
				return
			}
			result := readConfirmation(t, f, id, "confirmed", server.Name)
			servers := result["mediaServers"].([]any)
			require.Len(t, servers, 1)
			entry := servers[0].(map[string]any)
			require.Equal(t, tc.kind, entry["kind"])
			require.Equal(t, "12:scope", entry["libraryId"])
			require.NotContains(t, entry, "nativeUrl")
		})
	}
}

func TestHouseholdFileConfirmationNewDownloads(t *testing.T) {
	ctx := t.Context()
	f := confirmationAPI(t)
	var err error
	f.router, err = api.NewRouter(auth.New(f.db, false), nil, api.WithRequests(f.requests.Routes()), api.WithHousehold(f.requests.HouseholdRoutes()))
	require.NoError(t, err)
	user, err := f.db.CreateRequester(ctx, "reader", auth.HashPassword("test-only-password"), store.RequestPermissions{Enabled: true, Movies: true})
	require.NoError(t, err)
	signIn := f.call("POST", "/auth/sign-in", map[string]string{"username": "reader", "password": "test-only-password"}, false)
	require.Equal(t, 200, signIn.Code)
	cookie := signIn.Result().Cookies()[0]
	a, err := f.db.CreateApproval(ctx, store.Approval{RequesterID: user, Kind: "movie", ExternalID: 329865, Scope: store.ApprovalScope{Title: "Arrival"},
		Destination: store.ApprovalDestination{ConnectionID: f.connection.ID, Generation: f.connection.ArrGeneration}})
	require.NoError(t, err)
	a, err = f.db.ClaimApproval(ctx, "owner", a, "private-owner-note")
	require.NoError(t, err)
	rec, _, err := f.db.BeginMovieRequest(ctx, store.MovieRequest{OwnerID: user, ConnectionID: f.connection.ID, ArrGeneration: f.connection.ArrGeneration, TMDBID: a.ExternalID})
	require.NoError(t, err)
	rec.State = "accepted"
	_, err = f.db.FinishMovieApproval(ctx, a, rec)
	require.NoError(t, err)
	check := func(status string) {
		t.Helper()
		req := httptest.NewRequestWithContext(ctx, "GET", "/api/household/requests", nil)
		req.AddCookie(cookie)
		w := httptest.NewRecorder()
		f.router.ServeHTTP(w, req)
		require.Equal(t, 200, w.Code)
		require.JSONEq(t, `[{"kind":"movie","id":"`+a.ID+`","titleId":329865,"title":"Arrival","status":"`+status+`"}]`, w.Body.String())
	}
	_, title := saveMovieImport(t, f, 42)
	server := fileServer(t, f, "emby", "12:scope")
	check("approved")
	confirmed := func(row *store.RefreshConfirmation) {
		row.Seen = []store.ArrFile{{Path: "/mounted/Arrival/movie.mkv", Size: 42}}
	}
	recordFileRefresh(t, f, title, []store.Connection{server}, confirmed)
	check("available")
	silo := addVideoServer(t, f, "silo", "Primary", "/mounted")
	check("approved")
	require.NoError(t, f.db.DeleteConnection(ctx, silo.ID))
	check("available")
	f.connection.URL = "http://replacement.invalid"
	f.connection, err = f.db.UpdateConnection(ctx, f.connection, nil)
	require.NoError(t, err)
	recordFileRefresh(t, f, title, []store.Connection{server}, confirmed)
	check("approved")
}

func TestSeriesFileConfirmationNeedsOneCompleteServer(t *testing.T) {
	f := confirmationAPI(t)
	ctx := t.Context()
	var err error
	f.connection, err = f.db.CreateConnection(ctx, store.Connection{Uses: &groups.Uses{Requests: true, Refreshes: true}, Kind: "sonarr", Name: "Series", URL: "http://sonarr.invalid"}, "secret")
	require.NoError(t, err)
	record, err := f.db.BeginSeriesRequest(ctx, store.SeriesRequest{OwnerID: "owner", ConnectionID: f.connection.ID, ArrGeneration: f.connection.ArrGeneration, TVDBID: 1234})
	require.NoError(t, err)
	record.State = "accepted"
	record.Seasons = []int{1}
	title := store.ArrTitle{ID: 31, Key: "/arr/Series", Path: "/arr/Series", ExternalID: "tvdb:1234", Files: []store.ArrFile{
		{Path: "/arr/Series/one.mkv", Size: 42}, {Path: "/arr/Series/two.mkv", Size: 43},
	}}
	record.Progress = store.SeriesProgress{Total: 2, Current: 2, Episodes: []store.RequestEpisode{
		{ID: 1, Season: 1, AirDateUTC: "2000-01-01T00:00:00Z", File: &title.Files[0]},
		{ID: 2, Season: 1, AirDateUTC: "2000-01-02T00:00:00Z", File: &title.Files[1]},
	}}
	_, err = f.db.SaveSeriesRequest(ctx, record)
	require.NoError(t, err)
	jellyfin := fileServer(t, f, "jellyfin", "shows")
	emby := fileServer(t, f, "emby", "12:scope")
	seen := []store.ArrFile{{Path: "/mounted/Series/one.mkv", Size: 42}, {Path: "/mounted/Series/two.mkv", Size: 43}}
	recordFileRefresh(t, f, title, []store.Connection{jellyfin, emby}, func(row *store.RefreshConfirmation) {
		if row.ServerID == jellyfin.ID {
			row.Expected, row.Seen = title.Files[:1], seen[:1]
		} else {
			row.Expected, row.Seen = title.Files[1:], seen[1:]
		}
	})
	split := readConfirmation(t, f, record.ID, "imported", "")
	require.EqualValues(t, 2, split["progressCounts"].(map[string]any)["confirmed"])
	recordFileRefresh(t, f, title, []store.Connection{jellyfin, emby}, func(row *store.RefreshConfirmation) {
		row.Seen = seen
		if row.ServerID == jellyfin.ID {
			row.Expected = title.Files[:1]
		}
	})
	readConfirmation(t, f, record.ID, "confirmed", emby.Name)
}

func TestFileServerOperationsRequireOwner(t *testing.T) {
	f := confirmationAPI(t)
	ctx := t.Context()
	commands := &uiCommands{}
	anchor := &uiAnchor{present: true}
	ui := webui.New(f.db, commands, anchor, "/test/anchor", time.Minute, time.Hour)
	var err error
	f.router, err = api.NewRouter(auth.New(f.db, false), nil, api.WithWebUI(ui.Routes()))
	require.NoError(t, err)
	_, err = f.db.CreateRequester(ctx, "reader", auth.HashPassword("test-only-password"), store.RequestPermissions{Enabled: true, Movies: true})
	require.NoError(t, err)
	signIn := f.call("POST", "/auth/sign-in", map[string]string{"username": "reader", "password": "test-only-password"}, false)
	require.Equal(t, 200, signIn.Code)
	cookie := signIn.Result().Cookies()[0]
	for i, kind := range []string{"jellyfin", "emby"} {
		server := fileServer(t, f, kind, "12:scope")
		require.NoError(t, f.db.HoldRefresh(ctx, server, "/arr/Arrival", time.Now().Add(-time.Hour)))
		endpoint := "/api/servers/" + server.ID + "/send-held"
		for method, path := range map[string]string{"GET": "/api/servers", "POST": endpoint} {
			req := httptest.NewRequestWithContext(ctx, method, path, nil)
			req.AddCookie(cookie)
			w := httptest.NewRecorder()
			f.router.ServeHTTP(w, req)
			require.Equal(t, 403, w.Code)
			require.NotContains(t, w.Body.String(), server.ID)
		}
		require.Equal(t, i, commands.held)
		list := f.call("GET", "/api/servers", nil, true)
		require.Equal(t, 200, list.Code)
		require.Contains(t, list.Body.String(), server.ID)
		require.Contains(t, list.Body.String(), `"heldCount":1`)
		require.Equal(t, 202, f.call("POST", endpoint, nil, true).Code)
		require.Equal(t, i+1, commands.held)
	}
}
