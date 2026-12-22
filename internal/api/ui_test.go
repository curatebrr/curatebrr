// SPDX-License-Identifier: GPL-2.0-or-later

package api_test

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/api"
	"github.com/curatebrr/curatebrr/internal/auth"
	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/requests"
	"github.com/curatebrr/curatebrr/internal/store"
	"github.com/curatebrr/curatebrr/internal/store/storetest"
	"github.com/curatebrr/curatebrr/internal/watch"
	"github.com/curatebrr/curatebrr/internal/webui"
)

type uiCommands struct{ refresh, held int }

func (c *uiCommands) RefreshNow(context.Context, string, string) error { c.refresh++; return nil }
func (c *uiCommands) SendHeldNow(context.Context, string) error        { c.held++; return nil }

type uiAnchor struct{ present bool }

func (a *uiAnchor) AnchorState(context.Context) (bool, error) { return a.present, nil }

func TestUIRoutesProtectReadsCommandsAndStream(t *testing.T) {
	db, err := storetest.Open(t.Context(), filepath.Join(t.TempDir(), "ui.db"))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	_, err = db.CreateOwner(t.Context(), "owner", "owner", "unused")
	require.NoError(t, err)
	digest := sha256.Sum256([]byte("ui-api-key"))
	require.NoError(t, db.RotateAPIKey(t.Context(), "owner", hex.EncodeToString(digest[:])))
	server, err := db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Requests: true, Playback: true, Refreshes: true}, Kind: "silo", Name: "Silo", URL: "http://silo:8080", ProfileID: "admin", Libraries: []store.Library{{ID: "movies", Name: "Movies", Paths: []string{"/Movies"}}}, SelectedLibraries: []string{"movies"}}, "ui-server-secret")
	require.NoError(t, err)
	source, err := db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Requests: true, Refreshes: true}, Kind: "radarr", Name: "Radarr", URL: "http://radarr:7878"}, "arr-secret")
	require.NoError(t, err)
	commands := &uiCommands{}
	anchor := &uiAnchor{present: true}
	ui := webui.New(db, commands, anchor, "/test/anchor", 2*time.Minute, time.Hour).WithWatch(watch.New(db, zerolog.Nop(), nil))
	requestService := requests.New(db, zerolog.Nop(), nil)
	router, err := api.NewRouter(auth.New(db, false), nil, api.WithGroups(db, groups.Providers{}), api.WithWebUI(ui.Routes()), api.WithActivity(http.HandlerFunc(requestService.Activity)))
	require.NoError(t, err)
	request := func(method, path string) *httptest.ResponseRecorder {
		r := httptest.NewRequestWithContext(t.Context(), method, path, nil)
		r.Header.Set("X-API-Key", "ui-api-key")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		return w
	}
	for _, route := range []string{"ui/activity", "mismatches", "servers"} {
		w := request("GET", "/api/"+route)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		var payload struct {
			Items []json.RawMessage `json:"items"`
		}
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &payload))
		require.NotNil(t, payload.Items, "empty lists must serialize as []")
		require.NotContains(t, w.Body.String(), "ui-server-secret")
	}
	require.Equal(t, http.StatusBadRequest, request("GET", "/api/activity").Code, "the digest path must not fall back to the Activity screen list")
	require.Equal(t, http.StatusNotFound, request("GET", "/api/activity/unknown/events").Code)
	require.Equal(t, http.StatusNotFound, request("POST", "/api/mismatches/unknown/refresh").Code)
	missing := "/api/servers/missing/libraries"
	anonymous := httptest.NewRecorder()
	router.ServeHTTP(anonymous, httptest.NewRequestWithContext(t.Context(), http.MethodGet, missing, nil))
	require.Equal(t, http.StatusUnauthorized, anonymous.Code)
	require.Equal(t, http.StatusNotFound, request(http.MethodGet, missing).Code)
	require.Equal(t, http.StatusNotFound, request(http.MethodGet, "/api/servers/"+source.ID+"/libraries").Code)
	now := time.Now().UTC()
	folder := "/Movies/Arrival"
	title := store.ArrTitle{ID: 7, Key: folder, Name: "Arrival display title", Path: folder, Files: []store.ArrFile{{Path: folder + "/new.mkv", Size: 200}}}
	event := store.ArrEvent{Key: "history:7", HistoryID: 7, TitleID: 7, TitleKey: folder, Type: "downloadFolderImported", Date: now, Payload: json.RawMessage(`{"data":{"importedPath":"/Movies/Arrival/new.mkv"}}`)}
	require.NoError(t, db.SaveArrPoll(t.Context(), source, now, []store.ArrEvent{event}, []store.ArrTitle{title}, false))
	readActivity := func(route string) []struct{ ID, State, Title, Detail string } {
		t.Helper()
		response := request("GET", route)
		require.Equal(t, http.StatusOK, response.Code, response.Body.String())
		var body struct {
			Items []struct{ ID, State, Title, Detail string }
		}
		require.NoError(t, json.Unmarshal(response.Body.Bytes(), &body))
		return body.Items
	}
	waiting := readActivity("/api/ui/activity?arr=Radarr&server=" + server.ID + "&state=Waiting")
	require.Len(t, waiting, 1)
	require.Equal(t, title.Name, waiting[0].Title)
	require.Empty(t, readActivity("/api/ui/activity?state=Confirmed"))
	log := request("GET", "/api/activity/"+waiting[0].ID+"/events")
	require.Equal(t, http.StatusOK, log.Code)
	var titleLog struct {
		Title  string
		Events []struct{ ID string }
	}
	require.NoError(t, json.Unmarshal(log.Body.Bytes(), &titleLog))
	require.Equal(t, title.Name, titleLog.Title, "a quiet-period title has no confirmation row but still has a display name")
	require.Len(t, titleLog.Events, 1, "the import appears in the title log")
	require.NotContains(t, log.Body.String(), "arr-secret")
	pending, err := db.PendingRefreshes(t.Context())
	require.NoError(t, err)
	targets, err := db.RefreshTargets(t.Context(), server, folder, pending)
	require.NoError(t, err)
	require.Len(t, targets, 1)
	targets[0].State, targets[0].FinishedAt = store.ConfirmationMismatch, now
	targets[0].Seen = []store.ArrFile{{Path: folder + "/old.mkv", Size: 100}}
	require.NoError(t, db.RecordRefreshSent(t.Context(), server, targets, now.Add(-2*time.Hour), false))
	require.NoError(t, db.CompleteRefresh(t.Context(), pending, nil))
	attention := request("GET", "/api/mismatches")
	require.Equal(t, http.StatusOK, attention.Code)
	var mismatches struct {
		Items []struct {
			ID                     string
			SourceKind, ServerKind string
			Expected, Actual       []store.ArrFile
		}
	}
	require.NoError(t, json.Unmarshal(attention.Body.Bytes(), &mismatches))
	require.Len(t, mismatches.Items, 1)
	require.Equal(t, "radarr", mismatches.Items[0].SourceKind)
	require.Equal(t, server.Kind, mismatches.Items[0].ServerKind)
	expectedFiles := title.Files
	require.Equal(t, expectedFiles, mismatches.Items[0].Expected)
	require.Equal(t, targets[0].Seen, mismatches.Items[0].Actual)
	require.Equal(t, http.StatusAccepted, request("POST", "/api/mismatches/"+mismatches.Items[0].ID+"/refresh").Code)
	require.Equal(t, 1, commands.refresh)
	lidarr, err := db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Requests: true, Refreshes: true}, Kind: "lidarr", Webhook: &store.WebhookCredentials{Username: "test", PasswordHash: "fixture"}, Name: "Lidarr", URL: "http://lidarr:8686"}, "music-secret")
	require.NoError(t, err)
	require.NoError(t, db.SaveLidarrWebhook(t.Context(), lidarr, store.ArrEvent{Type: "Download", Date: now, Payload: json.RawMessage(`{"isUpgrade":true}`)}, []string{folder}))
	require.NoError(t, db.RecordUIRefreshSent(t.Context(), server, folder, now, false))
	pending, err = db.PendingRefreshes(t.Context())
	require.NoError(t, err)
	require.NoError(t, db.CompleteRefresh(t.Context(), pending, nil))
	require.Len(t, readActivity("/api/ui/activity?arr=Lidarr&state=Sent"), 1)
	require.Equal(t, "Upgrade", readActivity("/api/ui/activity?arr=Lidarr&state=Sent")[0].Detail)
	// The same connection ID at a different endpoint has received no old work.
	server.URL = "http://replacement:8080"
	server, err = db.UpdateConnection(t.Context(), server, nil)
	require.NoError(t, err)
	require.Empty(t, readActivity("/api/ui/activity"), "replacement must not inherit old confirmation or Lidarr sent state")
	var replacement struct {
		Summary struct{ Mismatches, AwaitingConfirmation int }
	}
	require.NoError(t, json.Unmarshal(request("GET", "/api/ui/activity").Body.Bytes(), &replacement))
	require.Zero(t, replacement.Summary.Mismatches, "summary must exclude the previous endpoint's mismatches")
	require.Zero(t, replacement.Summary.AwaitingConfirmation)
	anchor.present = false
	require.Equal(t, http.StatusConflict, request("POST", "/api/servers/"+server.ID+"/send-held").Code)
	require.Zero(t, commands.held)
	anchor.present = true
	require.Equal(t, http.StatusAccepted, request("POST", "/api/servers/"+server.ID+"/send-held").Code)
	require.Equal(t, 1, commands.held)
	// SSE is an independent broadcast subscriber, not the dispatcher's wake channel.
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	srv := httptest.NewServer(router)
	defer srv.Close()
	r, err := http.NewRequestWithContext(ctx, "GET", srv.URL+"/api/events", nil)
	require.NoError(t, err)
	r.Header.Set("X-API-Key", "ui-api-key")
	response, err := srv.Client().Do(r)
	require.NoError(t, err)
	defer response.Body.Close()
	require.Equal(t, "text/event-stream", response.Header.Get("Content-Type"))
	scanner := bufio.NewScanner(response.Body)
	readEvent := func() {
		t.Helper()
		for scanner.Scan() {
			if strings.HasPrefix(scanner.Text(), "data:") {
				return
			}
		}
		t.Fatal("missing SSE event", scanner.Err())
	}
	readEvent()
	db.NotifyUI()
	readEvent()

	snap, err := db.GroupSettings(ctx, groups.Providers{})
	require.NoError(t, err)
	for g, choice := range snap.Settings.Groups {
		choice.Enabled = false
		snap.Settings.Groups[g] = choice
	}
	require.NoError(t, db.SaveGroupSettings(ctx, snap, snap.Settings))
	var lines []string
	for scanner.Scan() {
		if scanner.Text() != "" {
			lines = append(lines, scanner.Text())
		}
	}
	require.Equal(t, []string{"event: groups", "data: {}"}, lines)
	require.NoError(t, scanner.Err())
	require.Equal(t, http.StatusNotFound, request("GET", "/api/events").Code)
	require.Equal(t, http.StatusNotFound, request("POST", "/api/servers/"+server.ID+"/send-held").Code)
	require.Equal(t, 1, commands.held)
}
