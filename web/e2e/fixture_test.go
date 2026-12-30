// SPDX-License-Identifier: GPL-2.0-or-later

package e2e_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/auth"
	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
	"github.com/curatebrr/curatebrr/internal/store/storetest"
)

// TestUIFixture is an opt-in fixture writer for the real-binary browser test.
// It uses the same store contracts as ingestion, dispatch and confirmation.
// Ordinary go test runs do not create any fixture or open an application DB.
func TestUIFixture(t *testing.T) {
	encoded := os.Getenv("CURATEBRR_UI_FIXTURE")
	if encoded == "" {
		t.Skip("only used by verify-curatebrr and web/e2e/ui.mjs in an isolated directory")
	}
	var config struct {
		Directory string `json:"directory"`
		Upstream  string `json:"upstream"`
		Mode      string `json:"mode"`
		Folder    string `json:"folder"`
	}
	require.NoError(t, json.Unmarshal([]byte(encoded), &config))
	require.NotEmpty(t, config.Directory)
	clock := time.Now().UTC()
	db, err := storetest.Open(t.Context(), filepath.Join(config.Directory, "curatebrr.db"), store.WithClock(func() time.Time { return clock }))
	require.NoError(t, err)
	defer func() { require.NoError(t, db.Close()) }()
	if config.Mode == "runtime-history" {
		connections, err := db.Connections(t.Context())
		require.NoError(t, err)
		for _, source := range connections {
			if source.Kind != "radarr" {
				continue
			}
			seen, err := db.ArrHasHistoryID(t.Context(), source.ID, 99001)
			require.NoError(t, err)
			require.True(t, seen)
			pending, err := db.PendingRefreshFolder(t.Context(), config.Folder)
			require.NoError(t, err)
			require.Empty(t, pending)
			return
		}
		t.Fatal("Missing Radarr fixture")
	}
	if config.Mode == "tautulli" {
		connections, err := db.Connections(t.Context())
		require.NoError(t, err)
		var pc store.Connection
		for _, c := range connections {
			if c.Kind == "plex" {
				c.URL = config.Upstream + "/plex-tautulli"
				pc, err = db.UpdateConnection(t.Context(), c, nil)
				require.NoError(t, err)
			}
		}
		require.NotEmpty(t, pc.ID)
		_, err = db.CreateConnection(t.Context(), store.Connection{Kind: "tautulli", Uses: &groups.Uses{Playback: true}, Name: "Tautulli", URL: config.Upstream + "/tautulli"}, "fixture-tautulli-secret")
		require.NoError(t, err)
		began := time.Unix(1700000000+2400*100, 0).UTC().Format(store.WatchTimeFormat)
		p := store.Play{ServerKind: "plex", ServerID: "tautulli-plex", NativeID: "recorder-proof", Source: "recorder", NativeItemID: new("999"), Title: new("Recorded play"), StartedAt: began, EndedAt: time.Unix(1700000000+2400*100+50, 0).UTC().Format(store.WatchTimeFormat)}
		require.NoError(t, db.BeginWatchSync(t.Context(), pc, "tautulli-plex"))
		require.NoError(t, db.SaveWatchPage(t.Context(), pc, "tautulli-plex", []store.ViewerPlay{{Viewer: store.Viewer{NativeID: "42", Name: "Shared viewer"}, Play: p}, {Viewer: store.Viewer{NativeID: "1", Name: "Owner current"}, Play: store.Play{ServerKind: "plex", ServerID: "tautulli-plex", Source: "recorder", NativeID: "recorder-owner", NativeItemID: new("888"), Title: new("Owner recorded play"), StartedAt: time.Unix(1700000000+2401*100, 0).UTC().Format(store.WatchTimeFormat), EndedAt: time.Unix(1700000000+2401*100+50, 0).UTC().Format(store.WatchTimeFormat)}}}, nil, true))
		return
	}
	if config.Mode == "recent-tv" {
		connections, err := db.Connections(t.Context())
		require.NoError(t, err)
		for _, c := range connections {
			if c.Name == "Plex Video" {
				c.Libraries = append(c.Libraries, store.Library{ID: "tv", Type: "show", Paths: []string{"/server/library/TV Shows"}})
				c.SelectedLibraries = append(c.SelectedLibraries, "tv")
				_, err = db.UpdateConnection(t.Context(), c, nil)
				require.NoError(t, err)
				return
			}
		}
		t.Fatal("run fixture managed-title first")
	}
	if config.Mode == "play-libraries" {
		seedPlayLibraries(t, db, config.Upstream, clock)
		return
	}
	if config.Mode == "plex-watch" || config.Mode == "libraries" {
		connections, err := db.Connections(t.Context())
		require.NoError(t, err)
		for _, c := range connections {
			if c.Kind == "plex" {
				c.URL = config.Upstream + "/plex-watch"
				if config.Mode == "libraries" {
					c.Name = "Plex"
					c.Libraries = []store.Library{
						{ID: "music", Name: "Music", Type: "artist", Paths: []string{"/server/library/Music"}},
						{ID: "tv", Name: "Anime", Type: "show", Paths: []string{"/server/library/Anime"}},
						{ID: "private", Name: "Private", Type: "movie", Paths: []string{"/server/library/Private"}},
					}
					c.SelectedLibraries = []string{"music", "tv"}
					if config.Folder == "empty" {
						c.SelectedLibraries = nil
					}
				}
				saved, err := db.UpdateConnection(t.Context(), c, nil)
				require.NoError(t, err)
				if config.Mode == "libraries" {
					require.NoError(t, db.SaveServerHealth(t.Context(), saved, store.ServerHealth{RefreshStatus: "unproven", ItemFilesStatus: "unproven"}))
				}
			}
		}
		return
	}
	if config.Mode == "watching" {
		seedWatching(t, db, config.Upstream, clock)
		return
	}
	if config.Mode == "people" {
		seedPeople(t, db, clock)
		return
	}
	if config.Mode == "token-rotation" {
		seedTokenRotation(t, db, config.Upstream, clock)
		return
	}
	if config.Mode == "title-watch" {
		seedTitleWatch(t, db, clock)
		return
	}
	delivered := config.Mode == "digest-native-links" || config.Mode == "missed-refresh"
	if delivered || config.Mode == "managed-title" || config.Mode == "managed-title-cleanup" {
		connections, err := db.Connections(t.Context())
		require.NoError(t, err)
		var source, silo store.Connection
		for _, connection := range connections {
			switch connection.Name {
			case "Radarr":
				source = connection
			case "Silo":
				silo = connection
			case "Plex Video":
				if config.Mode == "managed-title-cleanup" {
					require.NoError(t, db.DeleteConnection(t.Context(), connection.ID))
					return
				}
			}
		}
		require.True(t, delivered || config.Mode == "managed-title", config.Mode)
		plex, err := db.CreateConnection(t.Context(), store.Connection{Kind: "plex", Uses: &groups.Uses{Requests: true, Playback: true, Refreshes: true, RecentlyAdded: true}, Name: "Plex Video", URL: config.Upstream + "/plex-video", Libraries: []store.Library{{ID: "movies", Type: "movie", Paths: []string{"/server/library/Movies"}}}, SelectedLibraries: []string{"movies"}}, "fixture-plex-secret")
		require.NoError(t, err)
		title := store.ArrTitle{ID: 9001, ExternalID: "tmdb:70001", Name: "Existing movie", Key: "/server/library/Movies/Existing", Path: "/server/library/Movies/Existing", Files: []store.ArrFile{{Path: "/server/library/Movies/Existing/current.mkv", Size: 42}}}
		events := []store.ArrEvent{}
		sentAt := clock
		if config.Mode == "missed-refresh" {
			sentAt = clock.Add(-2 * time.Hour)
		}
		if delivered {
			events = append(events, store.ArrEvent{Key: "digest-import", HistoryID: 9001, TitleID: title.ID, TitleKey: title.Key, Type: "downloadFolderImported", Date: sentAt, Payload: json.RawMessage(`{"data":{"importedPath":"/server/library/Movies/Existing/current.mkv"}}`)})
		}
		require.NoError(t, db.SaveArrPoll(t.Context(), source, clock, events, []store.ArrTitle{title}, false))
		for _, server := range []store.Connection{silo, plex} {
			if delivered {
				continue
			}
			// Compare against the stored snapshot the way compare does: the poll
			// advanced the source's revisions and the seed titles are still current.
			source, err = db.Connection(t.Context(), source.ID)
			require.NoError(t, err)
			before, err := db.ArrTitles(t.Context(), source.ID)
			require.NoError(t, err)
			current := []store.ArrTitle{}
			for _, stored := range before {
				if !stored.Removed {
					current = append(current, stored)
				}
			}
			// Keep the server's existing catalog so later journey steps see the same library.
			files, err := db.LibraryFiles(t.Context(), server.ID)
			require.NoError(t, err)
			libraryPath, size := "/server/library/Movies/Library copy/held.mkv", int64(24)
			files = append(files, store.LibraryFile{LibraryID: "movies", Path: libraryPath, Size: size, Identities: []string{title.ExternalID}})
			require.NoError(t, db.RecordLibraryCompareAttempt(t.Context(), server, clock))
			require.NoError(t, db.SaveLibraryCompare(t.Context(), server, []store.CompareSource{{Connection: source, Titles: current, Before: before}}, files, nil, true, clock, clock.Format("2006-01-02"), nil, ""))
		}
		if delivered {
			pending, err := db.PendingRefreshFolder(t.Context(), title.Path)
			require.NoError(t, err)
			for _, server := range []store.Connection{silo, plex} {
				targets, err := db.RefreshTargets(t.Context(), server, title.Path, pending)
				require.NoError(t, err)
				require.Len(t, targets, 1)
				targets[0].State, targets[0].FinishedAt, targets[0].Seen = store.ConfirmationConfirmed, clock, title.Files
				if config.Mode == "missed-refresh" {
					targets[0].State, targets[0].Seen, targets[0].Difference = store.ConfirmationMismatch, nil, store.ProvenMissing
				}
				require.NoError(t, db.RecordRefreshSent(t.Context(), server, targets, sentAt, false))
			}
			require.NoError(t, db.CompleteRefresh(t.Context(), pending, nil))
		}
		return
	}
	if config.Mode == "album-import" {
		// A healthy Plex music server beside the seeded outage, so a Lidarr
		// import has one reachable server to refresh and read.
		plex, err := db.CreateConnection(t.Context(), store.Connection{Kind: "plex", Uses: &groups.Uses{Refreshes: true}, Name: "Plex Albums", URL: config.Upstream + "/plex-music", Libraries: []store.Library{{ID: "4", Name: "Music", Type: "artist", Paths: []string{"/server/library/Music"}}}, SelectedLibraries: []string{"4"}}, "fixture-plex-secret")
		require.NoError(t, err)
		require.NoError(t, db.SaveServerHealth(t.Context(), plex, store.ServerHealth{RefreshCapable: true, RefreshStatus: "observed", ItemFilesStatus: "unproven"}))
		snapshot, err := db.GroupSettings(t.Context())
		require.NoError(t, err)
		settings := groups.Defaults(groups.Refreshes)
		settings.Groups[groups.Refreshes].Options[groups.Confirmation] = true
		connections, err := db.Connections(t.Context())
		require.NoError(t, err)
		for _, c := range connections {
			settings.Connections[c.ID] = groups.Uses{Refreshes: c.ID == plex.ID || c.Name == "Music imports"}
		}
		require.NoError(t, db.SaveGroupSettings(t.Context(), snapshot, settings))
		return
	}
	if config.Mode == "plex-outage" {
		connections, err := db.Connections(t.Context())
		require.NoError(t, err)
		for _, connection := range connections {
			if connection.Name == "Plex Music" {
				require.NoError(t, db.SaveServerHealth(t.Context(), connection, store.ServerHealth{Unhealthy: true, Failures: 3, RefreshStatus: "unproven", ItemFilesStatus: "unproven"}))
				return
			}
		}
		t.Fatal("Plex Music fixture connection not found")
	}
	if config.Mode == "quiet-held" {
		connections, err := db.Connections(t.Context())
		require.NoError(t, err)
		for _, connection := range connections {
			if connection.Name == "Silo" {
				require.NoError(t, db.HoldRefresh(t.Context(), connection, config.Folder, clock.Add(-10*time.Minute)))
				return
			}
		}
		t.Fatal("Silo fixture connection not found")
	}
	require.Equal(t, "seed", config.Mode)
	now := clock
	clock = now.Add(-24 * time.Hour)
	_, err = db.CreateOwner(t.Context(), "ui-owner", "owner", auth.HashPassword("test-only-owner-password"))
	require.NoError(t, err)
	create := func(kind, name, suffix string, libraries []store.Library, selected []string) store.Connection {
		t.Helper()
		uses := groups.Supported(kind)
		connection, err := db.CreateConnection(t.Context(), store.Connection{
			Uses: &uses, Kind: kind, Name: name, URL: config.Upstream + suffix, ProfileID: "admin-profile",
			Libraries: libraries, SelectedLibraries: selected,
			Webhook: &store.WebhookCredentials{Username: "fixture-webhook-user", PasswordHash: auth.HashPassword("fixture-webhook-password")},
		}, "fixture-"+kind+"-secret")
		require.NoError(t, err)
		return connection
	}
	silo := create("silo", "Silo", "/silo", []store.Library{
		{ID: "movies", Name: "Movies", Type: "movies", Paths: []string{"/server/library/Movies"}},
		{ID: "tv", Name: "TV Shows", Type: "series", Paths: []string{"/server/library/TV Shows"}},
	}, []string{"movies", "tv"})
	plex := create("plex", "Plex Music", "/plex-down", []store.Library{{ID: "music", Name: "Music", Type: "artist", Paths: []string{"/server/library/Music"}}}, []string{"music"})
	radarr := create("radarr", "Radarr", "/radarr", nil, nil)
	sonarr := create("sonarr", "Sonarr", "/sonarr", nil, nil)
	lidarr := create("lidarr", "Music imports", "/lidarr", nil, nil)
	_, err = db.CreateConnection(t.Context(), store.Connection{Kind: "discord", Name: "Discord", Uses: new(groups.Supported("discord"))}, config.Upstream+"/discord/api/webhooks/fixture/token")
	require.NoError(t, err)
	clock = now
	for _, source := range []store.Connection{radarr, sonarr} {
		require.NoError(t, db.SaveArrPoll(t.Context(), source, now, nil, nil, true))
	}
	require.NoError(t, db.SaveServerHealth(t.Context(), silo, store.ServerHealth{Build: "v0.9.4-fixture", RefreshCapable: true, ItemFiles: true, RefreshStatus: "observed", ItemFilesStatus: "observed"}))
	require.NoError(t, db.SaveServerHealth(t.Context(), plex, store.ServerHealth{Unhealthy: true, Failures: 3, RefreshStatus: "unproven", ItemFilesStatus: "unproven"}))
	// A recorded recent compare attempt preserves the seeded state until Check now.
	for _, server := range []store.Connection{silo, plex} {
		require.NoError(t, db.RecordLibraryCompareAttempt(t.Context(), server, now))
	}
	type fixtureTitle struct {
		ID    int64           `json:"id"`
		Name  string          `json:"title"`
		Path  string          `json:"path"`
		Files []store.ArrFile `json:"files"`
		Kind  string          `json:"kind"`
	}
	manifest := struct {
		SiloConnectionID string         `json:"siloConnectionId"`
		Titles           []fixtureTitle `json:"titles"`
	}{SiloConnectionID: silo.ID, Titles: []fixtureTitle{}}
	cases := []struct{ name, kind, state, folder string }{
		{"The Bear", "sonarr", "waiting", "/server/library/TV Shows/The Bear/Season 03"},
		{"Arrival", "radarr", "held", "/server/library/Movies/Arrival"},
		{"Andor", "sonarr", "sent", "/server/library/TV Shows/Andor/Season 01"},
		{"Blade Runner 2049", "radarr", "fallback", "/server/library/Movies/Blade Runner 2049"},
		{"The Matrix", "radarr", "daily", "/server/library/Movies/The Matrix"},
		{"Interstellar", "radarr", "confirmed", "/server/library/Movies/Interstellar"},
		{"Severance", "sonarr", "retry", "/server/library/TV Shows/Severance/Season 02"},
		{"Dune: Part Two", "radarr", "mismatch", "/server/library/Movies/Dune Part Two"},
	}
	for index, item := range cases {
		source := radarr
		if item.kind == "sonarr" {
			source = sonarr
		}
		id := int64(index + 1)
		at := now.Add(-time.Duration(index*3+1) * time.Minute)
		title := store.ArrTitle{ID: id, Key: item.folder, Name: item.name, Path: item.folder,
			Files: []store.ArrFile{{Path: item.folder + "/current.mkv", Size: int64(index+1) * 1024 * 1024 * 1024}}}
		payload := map[string]any{"data": map[string]any{"importedPath": title.Files[0].Path}}
		eventType := "downloadFolderImported"
		if item.state == "fallback" {
			// Cross-folder rename with a persisted successful new-location receipt.
			eventType = "movieFileRenamed"
			payload = map[string]any{"data": map[string]any{"sourcePath": item.folder + " Old/old.mkv", "path": title.Files[0].Path}}
		}
		if item.state == "daily" {
			eventType = "MovieDelete"
			title.Files, title.Removed = nil, true
			payload = map[string]any{"movie": map[string]any{"path": item.folder}}
		}
		data, err := json.Marshal(payload)
		require.NoError(t, err)
		event := store.ArrEvent{Key: fmt.Sprintf("history:%d", id), HistoryID: id, TitleID: id, TitleKey: item.folder, Type: eventType, Date: at, Payload: data}
		clock = now.Add(2 * time.Hour)
		require.NoError(t, db.SaveArrPoll(t.Context(), source, now, []store.ArrEvent{event}, []store.ArrTitle{title}, false))
		manifest.Titles = append(manifest.Titles, fixtureTitle{title.ID, title.Name, title.Path, title.Files, source.Kind})
		pending, err := db.PendingRefreshFolder(t.Context(), item.folder)
		require.NoError(t, err)
		require.NotEmpty(t, pending)
		if item.state == "waiting" {
			continue
		}
		if item.state == "held" {
			require.NoError(t, db.HoldPendingRefresh(t.Context(), silo, pending))
			require.NoError(t, db.CompleteRefresh(t.Context(), pending, nil))
			continue
		}
		targets, err := db.RefreshTargets(t.Context(), silo, item.folder, pending)
		require.NoError(t, err)
		require.Len(t, targets, 1)
		row := &targets[0]
		switch item.state {
		case "mismatch":
			row.State, row.FinishedAt, row.Difference = store.ConfirmationMismatch, at, "Previous file"
			row.Seen = []store.ArrFile{{Path: item.folder + "/previous.mkv", Size: 1024 * 1024 * 1024}}
		case "confirmed":
			row.State, row.FinishedAt, row.Seen = store.ConfirmationConfirmed, at, title.Files
		case "retry":
			row.State, row.RetryAt = store.ConfirmationRetry, at
		}
		require.NoError(t, db.RecordRefreshSent(t.Context(), silo, targets, at, item.state == "daily"))
		if item.state == "fallback" {
			require.NoError(t, db.SaveRetryReceipt(t.Context(), silo, item.folder, at.Add(time.Second)))
			oldPending, err := db.PendingRefreshFolder(t.Context(), item.folder+" Old")
			require.NoError(t, err)
			require.NoError(t, db.CompleteRefresh(t.Context(), oldPending, nil))
		}
		require.NoError(t, db.CompleteRefresh(t.Context(), pending, nil))
	}
	clock = now
	music := "/server/library/Music/Daft Punk/Random Access Memories"
	// Native Lidarr Download events expose isUpgrade, as recorded in the
	// source-derived trigger fixtures. The UI still shows only a sent receipt.
	require.NoError(t, db.SaveLidarrWebhook(t.Context(), lidarr, store.ArrEvent{Type: "Download", Date: now.Add(-7 * time.Minute), Payload: json.RawMessage(`{"isUpgrade":true}`)}, []string{music}))
	require.NoError(t, db.RecordUIRefreshSent(t.Context(), plex, music, now.Add(-6*time.Minute), false))
	musicPending, err := db.PendingRefreshFolder(t.Context(), music)
	require.NoError(t, err)
	require.NoError(t, db.CompleteRefresh(t.Context(), musicPending, nil))
	require.NoError(t, db.HoldRefresh(t.Context(), plex, "/server/library/Music/Held Album", now.Add(2*time.Hour)))
	require.NoError(t, db.RecordUIPass(t.Context(), now))
	data, err := json.Marshal(manifest)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(config.Directory, "fixture.json"), data, 0600))
}

func seedTokenRotation(t *testing.T, db *store.Store, upstream string, at time.Time) {
	t.Helper()
	ctx := t.Context()
	connections, err := db.Connections(ctx)
	require.NoError(t, err)
	var silo, radarr, sonarr, lidarr store.Connection
	for _, c := range connections {
		if strings.HasPrefix(c.Name, "Rotation ") {
			require.NoError(t, db.DeleteConnection(ctx, c.ID))
			continue
		}
		switch c.Kind {
		case "silo":
			silo = c
		case "radarr":
			radarr = c
		case "sonarr":
			sonarr = c
		case "lidarr":
			lidarr = c
		}
	}
	plex, err := db.CreateConnection(ctx, store.Connection{Kind: "plex", Uses: &groups.Uses{Requests: true, Playback: true, Refreshes: true, RecentlyAdded: true}, Name: "Rotation Video", URL: upstream + "/plex-video", Libraries: []store.Library{{ID: "movies", Type: "movie", Paths: []string{"/server/library/Movies"}}, {ID: "tv", Type: "show", Paths: []string{"/server/library/TV Shows"}}}, SelectedLibraries: []string{"movies", "tv"}}, "fixture-old-token")
	require.NoError(t, err)
	require.NoError(t, db.RecordLibraryCompareAttempt(ctx, plex, at))
	for _, series := range []bool{false, true} {
		source, identity, folder, library := radarr, "tmdb:70001", "/server/library/Movies/Existing", "movies"
		if series {
			source, identity, folder, library = sonarr, "tvdb:1234", "/server/library/TV Shows/Rotation/Season 01", "tv"
		}
		title := store.ArrTitle{ID: 9001, Key: folder, Path: folder, Name: "Rotation title", ExternalID: identity, Files: []store.ArrFile{{Path: folder + "/current.mkv", Size: 42}}, Activity: &store.ArrTitleActivity{Hydrated: true, Slug: "rotation"}}
		if series {
			title.Activity.Episodes = []store.EpisodeFile{{ArrFile: title.Files[0], Season: 1, Name: "Episode one"}}
		}
		event := store.ArrEvent{HistoryID: 9001, TitleID: title.ID, TitleKey: title.Key, Type: "downloadFolderImported", Date: at, Payload: json.RawMessage(fmt.Sprintf(`{"data":{"importedPath":%q}}`, title.Files[0].Path))}
		require.NoError(t, db.SaveArrPoll(ctx, source, at, []store.ArrEvent{event}, []store.ArrTitle{title}, false))
		pending, err := db.PendingRefreshFolder(ctx, folder)
		require.NoError(t, err)
		for _, server := range []store.Connection{silo, plex} {
			targets, err := db.RefreshTargets(ctx, server, folder, pending)
			require.NoError(t, err)
			require.Len(t, targets, 1)
			targets[0].LibraryID = library
			targets[0].MarkConfirmed(at)
			require.NoError(t, db.RecordRefreshSent(ctx, server, targets, at, false))
		}
		require.NoError(t, db.CompleteRefresh(ctx, pending, nil))
	}
	music, err := db.CreateConnection(ctx, store.Connection{Kind: "plex", Uses: &groups.Uses{Requests: true, Playback: true, Refreshes: true, RecentlyAdded: true}, Name: "Rotation Albums", URL: upstream + "/plex-music", Libraries: []store.Library{{ID: "music", Type: "artist", Paths: []string{"/server/library/Music"}}}, SelectedLibraries: []string{"music"}}, "fixture-old-token")
	require.NoError(t, err)
	require.NoError(t, db.RecordLibraryCompareAttempt(ctx, music, at))
	folder := "/server/library/Music/Fixture Artist/Fixture Album"
	payload := json.RawMessage(`{"album":{"mbId":"22222222-2222-4222-8222-222222222222","title":"Fixture Album"},"artist":{"mbId":"11111111-1111-4111-8111-111111111111","name":"Fixture Artist"}}`)
	require.NoError(t, db.SaveLidarrWebhook(ctx, lidarr, store.ArrEvent{Type: "Download", Date: at.Add(-time.Minute), Payload: payload}, []string{folder}))
	require.NoError(t, db.RecordAlbumRefreshSent(ctx, music, folder, at, at))
	checks, err := db.AlbumChecks(ctx)
	require.NoError(t, err)
	for _, check := range checks {
		if check.ServerID != music.ID {
			continue
		}
		require.NoError(t, db.SaveAlbumScope(ctx, check, store.AlbumScope{Tracks: 2, ReleaseIDs: []string{"33333333-3333-4333-8333-333333333333"}}))
		require.NoError(t, db.ConfirmAlbum(ctx, check, at, 2, 2, store.AlbumMatch{LibraryID: "music"}))
	}
	sources := make([]store.CompareSource, 0, 2)
	for _, source := range []store.Connection{radarr, sonarr} {
		titles, err := db.ArrTitles(ctx, source.ID)
		require.NoError(t, err)
		sources = append(sources, store.CompareSource{Connection: source, Before: titles, Titles: titles})
	}
	for _, server := range []store.Connection{silo, plex, music} {
		var catalog []store.LibraryFile
		for _, source := range sources {
			for _, title := range source.Titles {
				for _, file := range title.Files {
					for _, library := range server.Libraries {
						for _, root := range library.Paths {
							if strings.HasPrefix(file.Path, strings.TrimRight(root, "/")+"/") {
								catalog = append(catalog, store.LibraryFile{LibraryID: library.ID, Path: file.Path, Size: file.Size, Identities: []string{title.ExternalID}, Series: source.Connection.Kind == "sonarr"})
							}
						}
					}
				}
			}
		}
		require.NoError(t, db.SaveLibraryCompare(ctx, server, sources, catalog, nil, true, at, at.Format(time.DateOnly), nil, ""))
		attempt, _, err := db.LibraryCompareAttempt(ctx, server)
		require.NoError(t, err)
		require.NoError(t, db.CompleteLibraryCompareAttempt(ctx, server, attempt))
	}
}

// seedTitleWatch records plays across Silo and Plex for one movie, one series
// and one artist so the title pages' Watched blocks have something to read.
// It runs after managed-title, which adds the Plex Video connection.
func seedTitleWatch(t *testing.T, db *store.Store, at time.Time) {
	connections, err := db.Connections(t.Context())
	require.NoError(t, err)
	servers := map[string]store.Connection{}
	for _, c := range connections {
		servers[c.Name] = c
	}
	for _, name := range []string{"Silo", "Plex Video", "Plex Music"} {
		require.Contains(t, servers, name, "run fixture managed-title first")
	}
	type seeded struct {
		server, viewer string
		play           store.Play
	}
	when := func(hours int) string { return at.Add(-time.Duration(hours) * time.Hour).Format(store.WatchTimeFormat) }
	movie := func(server, viewer string, hours int, position float64) seeded {
		return seeded{server, viewer, store.Play{MediaType: new("movie"), TMDBID: new(int64(70001)), Title: new("Existing movie"), StartedAt: when(hours + 2), EndedAt: when(hours), DurationSeconds: new(6000.0), EndPositionSeconds: new(position), Completed: new(position >= 6000)}}
	}
	episode := func(server, viewer string, hours int, season, number int64, completed bool) seeded {
		return seeded{server, viewer, store.Play{MediaType: new("episode"), TVDBID: new(int64(1234)), SeriesTitle: new("Signal lost"), Title: new(fmt.Sprintf("Episode %d", number)), SeasonNumber: new(season), EpisodeNumber: new(number), StartedAt: when(hours + 1), EndedAt: when(hours), DurationSeconds: new(2400.0), EndPositionSeconds: new(map[bool]float64{true: 2400, false: 288}[completed]), Completed: new(completed)}}
	}
	track := func(server, viewer string, hours int, title, mbid string) seeded {
		return seeded{server, viewer, store.Play{MediaType: new("track"), SeriesTitle: new("Known artist"), Title: new(title), MusicBrainzID: new(mbid), StartedAt: when(hours + 1), EndedAt: when(hours), DurationSeconds: new(240.0), EndPositionSeconds: new(240.0), Completed: new(true)}}
	}
	plays := []seeded{movie("Silo", "Mara", 50, 6000), movie("Plex Video", "Theo", 26, 2400), episode("Plex Video", "Theo", 70, 1, 1, false)}
	hour := 40
	for season, last := range map[int64]int64{1: 8, 2: 7} {
		for number := int64(1); number <= last; number++ {
			plays = append(plays, episode("Silo", "Mara", hour-int(season)*10-int(number), season, number, true))
		}
	}
	for i, title := range []string{"Opening", "Second song", "Closing", "Opening"} {
		plays = append(plays, track("Plex Music", "Lu", 30-i, title, "track-"+strings.ToLower(strings.ReplaceAll(title, " ", "-"))))
	}
	plays = append(plays, track("Silo", "Mara", 20, "Closing", "track-closing"))
	// A connection keeps one server identity. Plex Video uses the machine id the stub
	// reports, so a later watch poll keeps these plays on the same server.
	serverIDs := map[string]string{"Silo": "title-watch-silo", "Plex Video": "verify-video-machine", "Plex Music": "title-watch-plex-music"}
	for name, c := range servers {
		if sync, err := db.WatchSync(t.Context(), c.ID); err == nil && sync.ServerID != nil {
			serverIDs[name] = *sync.ServerID
		}
	}
	byServer := map[string][]store.ViewerPlay{}
	for i, p := range plays {
		c := servers[p.server]
		p.play.ServerKind, p.play.ServerID, p.play.Source = c.Kind, serverIDs[p.server], "recorder"
		p.play.NativeID = fmt.Sprintf("title-watch-%d", i)
		byServer[p.server] = append(byServer[p.server], store.ViewerPlay{Viewer: store.Viewer{NativeID: strings.ToLower(p.viewer), Name: p.viewer}, Play: p.play})
	}
	for name, page := range byServer {
		c := servers[name]
		require.NoError(t, db.BeginWatchSync(t.Context(), c, serverIDs[name]))
		require.NoError(t, db.SaveWatchPage(t.Context(), c, serverIDs[name], page, nil, true))
	}
	// An imported movie Silo has not yet reported, so its request awaits Silo's current-file agreement.
	var radarr store.Connection
	for _, c := range connections {
		if c.Kind == "radarr" {
			radarr = c
		}
	}
	title := store.ArrTitle{ID: 9002, ExternalID: "tmdb:70002", Name: "Awaiting movie", Key: "/server/library/Movies/Awaiting", Path: "/server/library/Movies/Awaiting", Files: []store.ArrFile{{Path: "/server/library/Movies/Awaiting/current.mkv", Size: 42}}}
	require.NoError(t, db.SaveArrPoll(t.Context(), radarr, at, nil, []store.ArrTitle{title}, false))
	owner, err := db.OwnerID(t.Context())
	require.NoError(t, err)
	request, _, err := db.BeginMovieRequest(t.Context(), store.MovieRequest{OwnerID: owner, ConnectionID: radarr.ID, ArrGeneration: radarr.ArrGeneration, TMDBID: 70002, QualityProfileID: 1, RootFolderPath: "/server/library/Movies"})
	require.NoError(t, err)
	request.Movie = json.RawMessage(`{"id":9002,"tmdbId":70002,"title":"Awaiting movie","year":2026,"hasFile":true}`)
	request.State = "accepted"
	_, err = db.SaveMovieRequest(t.Context(), request)
	require.NoError(t, err)
}
