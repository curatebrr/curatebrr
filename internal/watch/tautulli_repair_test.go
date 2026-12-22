// SPDX-License-Identifier: GPL-2.0-or-later

package watch

import (
	"context"
	"database/sql"
	"encoding/json/v2"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"modernc.org/sqlite"

	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/plex"
	"github.com/curatebrr/curatebrr/internal/store"
	"github.com/curatebrr/curatebrr/internal/store/storetest"
)

type repairRig struct {
	path           string
	onIdentity     func()
	db             *store.Store
	source, plex   store.Connection
	svc            *Service
	rows           []any
	admin          string
	views          []any
	metadataStatus int
	metadataGUID   string
	metadataKey    string
	onPage         func(int)
	history        func(int) (int, []any, int)
	calls          []int
}

func repairRow(id int) map[string]any {
	return map[string]any{"row_id": id, "user_id": 42, "rating_key": 100, "media_type": "movie", "title": fmt.Sprintf("Title %d", id), "guid": "com.plexapp.agents.themoviedb://7", "started": 1700000000 + id*100, "stopped": 1700000050 + id*100, "play_duration": 40, "paused_counter": 10, "media_index": "", "parent_media_index": ""}
}
func newRepairRig(t *testing.T) *repairRig {
	t.Helper()
	file := filepath.Join(t.TempDir(), "watch.db")
	db, err := storetest.Open(t.Context(), file)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	r := &repairRig{db: db, path: file, metadataKey: "100", views: []any{}}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		var body any
		switch {
		case req.URL.Path == "/tautulli/api/v2":
			switch req.URL.Query().Get("cmd") {
			case "get_server_info":
				if r.onIdentity != nil {
					r.onIdentity()
				}
				body = map[string]any{"pms_identifier": "machine"}
			case "get_users":
				users := []any{}
				if r.admin != "" {
					users = append(users, map[string]any{"user_id": r.admin, "is_admin": "1"})
				}
				body = users
			case "get_history":
				offset, _ := strconv.Atoi(req.URL.Query().Get("start"))
				r.calls = append(r.calls, offset)
				if r.onPage != nil {
					r.onPage(offset)
				}
				total := len(r.rows)
				rows := []any{}
				status := 200
				if r.history != nil {
					total, rows, status = r.history(offset)
				} else if offset < total {
					rows = r.rows[offset:min(offset+1000, total)]
				}
				if status != 200 {
					w.WriteHeader(status)
					return
				}
				body = map[string]any{"recordsFiltered": total, "data": rows}
			default:
				t.Errorf("unexpected command %s", req.URL.Query().Get("cmd"))
				w.WriteHeader(404)
				return
			}
			body = map[string]any{"response": map[string]any{"result": "success", "data": body}}
		case req.URL.Path == "/plex/identity":
			body = map[string]any{"MediaContainer": map[string]any{"machineIdentifier": "machine"}}
		case strings.HasPrefix(req.URL.Path, "/plex/library/metadata/"):
			if r.metadataStatus != 0 && r.metadataStatus != 200 {
				w.WriteHeader(r.metadataStatus)
				return
			}
			items := []any{}
			for _, key := range strings.Split(strings.TrimPrefix(req.URL.Path, "/plex/library/metadata/"), ",") {
				if key == r.metadataKey {
					items = append(items, map[string]any{"ratingKey": key, "type": "movie", "guid": r.metadataGUID})
				}
			}
			body = map[string]any{"MediaContainer": map[string]any{"Metadata": items}}
		case req.URL.Path == "/plex/status/sessions/history/all":
			body = map[string]any{"MediaContainer": map[string]any{"size": len(r.views), "totalSize": len(r.views), "Metadata": r.views}}
		default:
			t.Errorf("unexpected path %s", req.URL.Path)
			w.WriteHeader(404)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		assert.NoError(t, json.MarshalWrite(w, body))
	}))
	t.Cleanup(upstream.Close)
	r.plex, err = db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Playback: true}, Kind: "plex", URL: upstream.URL + "/plex", Libraries: []store.Library{{ID: "movies"}}}, "plex-key")
	require.NoError(t, err)
	r.source, err = db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Playback: true}, Kind: "tautulli", URL: upstream.URL + "/tautulli"}, "source-key")
	require.NoError(t, err)
	r.svc = New(db, zerolog.Nop(), nil, WithTautulliRequestInterval(testTautulliInterval))
	return r
}
func (r *repairRig) run(t *testing.T) error {
	t.Helper()
	current, err := r.db.Connection(t.Context(), r.source.ID)
	require.NoError(t, err)
	require.NoError(t, r.db.StartTautulli(t.Context(), current))
	return r.svc.Poll(t.Context(), current.ID)
}
func (r *repairRig) plays(t *testing.T) []store.Play {
	t.Helper()
	out := []store.Play{}
	var before *store.PlayBefore
	for {
		rows, err := r.db.Plays(t.Context(), 500, before)
		require.NoError(t, err)
		if len(rows) == 0 {
			return out
		}
		out = append(out, rows...)
		last := rows[len(rows)-1]
		before = &store.PlayBefore{EndedAt: last.EndedAt, ID: last.ID}
	}
}
func TestRepairOwnerViewerAndWatched(t *testing.T) {
	r := newRepairRig(t)
	r.admin = "9001"
	row := repairRow(1)
	row["user_id"] = "9001"
	overlap := repairRow(2)
	overlap["user_id"] = "9001"
	overlap["started"], overlap["stopped"] = 1700000290, 1700000350
	r.rows = []any{row, overlap}
	r.views = []any{map[string]any{"accountID": 1, "ratingKey": "100", "viewedAt": 1700000150}}
	require.NoError(t, r.db.BeginWatchSync(t.Context(), r.plex, "machine"))
	p := store.Play{ServerKind: "plex", ServerID: "machine", NativeID: "recorded", Source: "recorder", NativeItemID: new("100"), StartedAt: time.Unix(1700000300, 0).UTC().Format(store.WatchTimeFormat), EndedAt: time.Unix(1700000400, 0).UTC().Format(store.WatchTimeFormat)}
	require.NoError(t, r.db.SaveWatchPage(t.Context(), r.plex, "machine", []store.ViewerPlay{{Viewer: store.Viewer{NativeID: "1", Name: "Owner"}, Play: p}}, nil, true))
	require.NoError(t, r.run(t))
	plays := r.plays(t)
	require.Len(t, plays, 2)
	require.Equal(t, plays[0].ViewerID, plays[1].ViewerID)
	require.Equal(t, new(true), plays[1].Completed)
	state, e := r.db.TautulliImport(t.Context(), r.source.ID)
	require.NoError(t, e)
	require.Equal(t, 1, state.SkippedOverlap)
}

func TestRepairDeletionRecovery(t *testing.T) {
	for _, restart := range []bool{false, true} {
		t.Run(strconv.FormatBool(restart), func(t *testing.T) {
			r := newRepairRig(t)
			r.rows = make([]any, 1002)
			for i := range r.rows {
				r.rows[i] = repairRow(i + 1)
			}
			deleted := false
			failed := false
			r.history = func(offset int) (int, []any, int) {
				if offset == 1000 && !deleted {
					r.rows = r.rows[1:]
					deleted = true
					if restart && !failed {
						failed = true
						return 0, nil, 502
					}
				}
				rows := []any{}
				if offset < len(r.rows) {
					rows = r.rows[offset:min(offset+1000, len(r.rows))]
				}
				return len(r.rows), rows, 200
			}
			err := r.run(t)
			if restart {
				require.Error(t, err)
				r.svc = New(r.db, zerolog.Nop(), nil, WithTautulliRequestInterval(testTautulliInterval))
				require.NoError(t, r.run(t))
			} else {
				require.NoError(t, err)
			}
			ids := map[string]bool{}
			for _, p := range r.plays(t) {
				ids[p.NativeID] = true
			}
			for id := 2; id <= 1002; id++ {
				require.Truef(t, ids[fmt.Sprintf("tautulli:%d", id)], "missing surviving row %d", id)
			}
		})
	}
}

func TestTautulliLibraryOnRerun(t *testing.T) {
	status := 200
	items := map[string]plex.WatchItem{}
	var batches [][]string
	r := episodeRig(t, items, &status, &batches)
	row := repairRow(1)
	r.rows = []any{row}
	require.NoError(t, r.run(t))
	first := r.plays(t)
	require.Len(t, first, 1)
	require.Nil(t, first[0].LibraryID)
	require.Nil(t, first[0].LibraryName)

	items["100"] = plex.WatchItem{RatingKey: "100", LibrarySectionID: []byte(`"7"`), LibrarySectionTitle: "Movies"}
	for _, step := range []struct {
		id                               any
		sectionName, libraryName, wantID string
		wantName                         *string
	}{
		{nil, "", "", "7", new("Movies")},
		{4, "", "", "4", nil},
		{4, "Archive", "", "4", new("Archive")},
		{"5", "", "Cinema", "5", new("Cinema")},
		{nil, "", "", "5", new("Cinema")},
	} {
		row["section_id"], row["section_name"], row["library_name"] = step.id, step.sectionName, step.libraryName
		require.NoError(t, r.run(t))
		plays := r.plays(t)
		require.Len(t, plays, 1)
		require.Equal(t, first[0].ID, plays[0].ID)
		require.Equal(t, &step.wantID, plays[0].LibraryID)
		require.Equal(t, step.wantName, plays[0].LibraryName)
	}
}

func TestRepairRunAgain(t *testing.T) {
	r := newRepairRig(t)
	r.rows = []any{repairRow(1)}
	require.NoError(t, r.run(t))
	r.rows = append(r.rows, repairRow(2))
	require.NoError(t, r.run(t))
	require.Len(t, r.plays(t), 2)
}
func TestRepairConnectionEdit(t *testing.T) {
	r := newRepairRig(t)
	r.rows = []any{repairRow(1)}
	r.onPage = func(_ int) {
		edited := r.source
		edited.URL += "/changed"
		_, err := r.db.UpdateConnection(context.Background(), edited, nil)
		assert.NoError(t, err)
	}
	require.Error(t, r.run(t))
	state, err := r.db.TautulliImport(t.Context(), r.source.ID)
	require.NoError(t, err)
	require.Equal(t, "error", state.Status)
	require.Empty(t, r.plays(t))
}
func TestRepairEnrichWithoutDegrading(t *testing.T) {
	for _, tc := range []struct {
		kind, guid             string
		tmdb, tvdb, season, ep *int64
		musicBrainz            *string
	}{
		{kind: "movie", guid: "com.plexapp.agents.themoviedb://7", tmdb: new(int64(7))},
		{kind: "episode", guid: "com.plexapp.agents.thetvdb://9/0/2", tvdb: new(int64(9)), season: new(int64(0)), ep: new(int64(2))},
		{kind: "track", guid: "mbid://track-id", musicBrainz: new("track-id")},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			r := newRepairRig(t)
			row := repairRow(1)
			row["media_type"], row["guid"], row["title"] = tc.kind, "", ""
			r.rows = []any{row}
			r.metadataStatus = 503
			require.NoError(t, r.run(t))
			require.Nil(t, r.plays(t)[0].Completed)
			row["guid"], row["title"] = tc.guid, "Recovered title"
			r.metadataStatus = 200
			require.NoError(t, r.run(t))
			row["guid"], row["title"] = "", ""
			r.metadataStatus = 503
			require.NoError(t, r.run(t))
			p := r.plays(t)[0]
			require.Equal(t, tc.tmdb, p.TMDBID)
			require.Equal(t, tc.tvdb, p.TVDBID)
			require.Equal(t, tc.season, p.SeasonNumber)
			require.Equal(t, tc.ep, p.EpisodeNumber)
			require.Equal(t, tc.musicBrainz, p.MusicBrainzID)
			require.Equal(t, new("Recovered title"), p.Title)
			require.Equal(t, new(false), p.Completed)
		})
	}
}

func TestRepairOverlapTimestampPrecision(t *testing.T) {
	r := newRepairRig(t)
	row := repairRow(1)
	row["started"] = 1700000000
	row["stopped"] = 1700000200
	r.rows = []any{row}
	p := store.Play{ServerKind: "plex", ServerID: "machine", Source: "recorder", NativeID: "s:100:1700000100", StartedAt: time.Unix(1700000100, 999999999).UTC().Format(store.WatchTimeFormat), EndedAt: time.Unix(1700000110, 0).UTC().Format(store.WatchTimeFormat)}
	require.NoError(t, r.db.BeginWatchSync(t.Context(), r.plex, "machine"))
	require.NoError(t, r.db.SaveWatchPage(t.Context(), r.plex, "machine", []store.ViewerPlay{{Viewer: store.Viewer{NativeID: "42", Name: "Shared"}, Play: p}}, nil, true))
	require.NoError(t, r.run(t))
	require.Len(t, r.plays(t), 1)
	state, err := r.db.TautulliImport(t.Context(), r.source.ID)
	require.NoError(t, err)
	require.Equal(t, 1, state.SkippedOverlap)
}

func TestRepairFailedItemsKeepIdentity(t *testing.T) {
	r := newRepairRig(t)
	r.rows = []any{repairRow(1)}
	r.metadataStatus = 503
	require.NoError(t, r.run(t))
	p := r.plays(t)[0]
	require.Equal(t, new(int64(7)), p.TMDBID)
	require.Equal(t, new("com.plexapp.agents.themoviedb://7"), p.PlexGUID)
	require.Nil(t, p.Completed)
}
func TestRepairInsertionBeforeOffset(t *testing.T) {
	r := newRepairRig(t)
	for i := 1; i <= 1002; i++ {
		r.rows = append(r.rows, repairRow(i))
	}
	added := false
	r.onPage = func(offset int) {
		if offset == 1000 && !added {
			row := repairRow(2000)
			row["started"], row["stopped"] = 1699999999, 1700000049
			r.rows = append([]any{row}, r.rows...)
			added = true
		}
	}
	require.NoError(t, r.run(t))
	plays := r.plays(t)
	require.Len(t, plays, 1003)
	found := false
	for _, p := range plays {
		if p.NativeID == "tautulli:2000" {
			found = true
		}
	}
	require.True(t, found)
}

func TestRepairStoreErrorCause(t *testing.T) {
	r := newRepairRig(t)
	r.onIdentity = func() {
		db, err := sql.Open("sqlite", r.path)
		if err != nil {
			t.Error(err)
			return
		}
		defer db.Close()
		_, err = db.ExecContext(t.Context(), "DROP TABLE connection_libraries")
		assert.NoError(t, err)
	}
	err := r.run(t)
	var cause *sqlite.Error
	require.ErrorAs(t, err, &cause)
	require.NotContains(t, err.Error(), "source-key")
}

func TestRepairOwnerCompletionCorrectedOnRerun(t *testing.T) {
	r := newRepairRig(t)
	row := repairRow(1)
	row["user_id"] = "9001"
	r.rows = []any{row}
	r.views = []any{map[string]any{"accountID": 1, "ratingKey": "100", "viewedAt": 1700000150}}
	require.NoError(t, r.run(t))
	old := r.plays(t)[0]
	require.Equal(t, new(false), old.Completed)
	r.admin = "9001"
	require.NoError(t, r.run(t))
	updated := r.plays(t)[0]
	require.Equal(t, old.ID, updated.ID)
	require.NotEqual(t, old.ViewerID, updated.ViewerID)
	require.Equal(t, new(true), updated.Completed)
	state, err := r.db.TautulliImport(t.Context(), r.source.ID)
	require.NoError(t, err)
	require.Equal(t, 1, state.CompletedTrue)
	require.Zero(t, state.CompletedFalse)
}

func TestRepairRerunPrefersVerifiedIdentityAndFreshRows(t *testing.T) {
	r := newRepairRig(t)
	row := repairRow(1)
	r.rows = []any{row}
	require.NoError(t, r.run(t))
	r.metadataStatus = 503
	row["guid"] = "com.plexapp.agents.themoviedb://9"
	row["title"], row["play_duration"], row["player"] = "Corrected title", 25, "New player"
	require.NoError(t, r.run(t))
	p := r.plays(t)[0]
	require.Equal(t, new(int64(7)), p.TMDBID)
	require.Equal(t, new("com.plexapp.agents.themoviedb://7"), p.PlexGUID)
	require.Equal(t, new("Corrected title"), p.Title)
	require.Equal(t, new(float64(25)), p.WatchedSeconds)
	require.Equal(t, new("New player"), p.Player)
	r.metadataStatus = 200
	row["guid"] = "com.plexapp.agents.themoviedb://19"
	require.NoError(t, r.run(t))
	require.Equal(t, new(int64(7)), r.plays(t)[0].TMDBID)
	r.metadataGUID = "com.plexapp.agents.themoviedb://19"
	require.NoError(t, r.run(t))
	require.Equal(t, new(int64(19)), r.plays(t)[0].TMDBID)
	r.metadataStatus = 503
	row["guid"], row["title"], row["player"] = "", "", ""
	row["play_duration"] = nil
	require.NoError(t, r.run(t))
	p = r.plays(t)[0]
	require.Equal(t, new(int64(19)), p.TMDBID)
	require.Equal(t, new("com.plexapp.agents.themoviedb://19"), p.PlexGUID)
	require.Equal(t, new("Corrected title"), p.Title)
	require.Equal(t, new(float64(25)), p.WatchedSeconds)
	require.Equal(t, new("New player"), p.Player)
	require.NoError(t, r.db.RecordPlexGUIDs(t.Context(), r.plex.ID, []store.PlexGUID{{LibraryID: "movies", GUID: "plex://movie/corrected", Identity: "tmdb:23"}}, time.Now()))
	row["guid"], row["rating_key"] = "plex://movie/corrected", 99
	require.NoError(t, r.run(t))
	p = r.plays(t)[0]
	require.Equal(t, new(int64(23)), p.TMDBID)
	require.Equal(t, new("plex://movie/corrected"), p.PlexGUID)
}
