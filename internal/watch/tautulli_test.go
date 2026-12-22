// SPDX-License-Identifier: GPL-2.0-or-later

package watch

import (
	"bytes"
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

	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
	"github.com/curatebrr/curatebrr/internal/store/storetest"
)

// testTautulliInterval replaces the one-second production pacing, which the tautulli package proves.
const testTautulliInterval = time.Millisecond

func TestTautulliImport(t *testing.T) {
	for _, scenario := range []string{"recorder cutoff", "no recorder", "failed page", "mismatch", "failed Plex history", "open stream"} {
		t.Run(scenario, func(t *testing.T) {
			db, err := storetest.Open(t.Context(), filepath.Join(t.TempDir(), "watch.db"))
			require.NoError(t, err)
			t.Cleanup(func() { require.NoError(t, db.Close()) })
			failPage := scenario == "failed page"
			var offsets []int
			var log bytes.Buffer
			base := int64(1700000000)
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				var response any
				switch {
				case r.URL.Path == "/tautulli/api/v2":
					assert.Equal(t, "private-api-key", r.URL.Query().Get("apikey"))
					switch r.URL.Query().Get("cmd") {
					case "get_users":
						response = []any{}
					case "get_server_info":
						id := "server"
						if scenario == "mismatch" {
							id = "another"
						}
						response = map[string]any{"pms_identifier": id}
					default:
						q := r.URL.Query()
						assert.Equal(t, "0", q.Get("grouping"))
						assert.Equal(t, "0", q.Get("include_activity"))
						assert.Equal(t, "1", q.Get("include_archived"))
						assert.Equal(t, "asc", q.Get("order_dir"))
						assert.Equal(t, "started", q.Get("order_column"))
						assert.Equal(t, "1000", q.Get("length"))
						offset, _ := strconv.Atoi(q.Get("start"))
						offsets = append(offsets, offset)
						if offset == 1000 && failPage {
							w.WriteHeader(502)
							_, _ = w.Write([]byte("private-api-key"))
							return
						}
						count := 7
						if scenario == "failed page" {
							count = 1002
						}
						rows := []any{}
						for n := offset; n < min(offset+1000, count); n++ {
							guid := "com.plexapp.agents.themoviedb://7"
							if n == 0 {
								guid = ""
							}
							if n == 2 {
								guid = "plex://movie/stable"
							}
							row := map[string]any{"row_id": n + 1, "user_id": 42, "friendly_name": "Old alias", "title": fmt.Sprintf("Title %d", n), "guid": guid, "media_type": "movie", "rating_key": 100 + n, "started": base + int64(n)*100, "stopped": base + int64(n)*100 + 50, "play_duration": 40, "paused_counter": 10, "watched_status": 1, "percent_complete": 100}
							if n == 4 {
								row["started"] = base + 490
								row["stopped"] = base + 510
								row["rating_key"] = 999
							}
							if n == 3 {
								row["started"] = "bad"
							}
							rows = append(rows, row)
						}
						response = map[string]any{"recordsFiltered": count, "data": rows}
					}
					response = map[string]any{"response": map[string]any{"result": "success", "data": response}}
				case r.URL.Path == "/plex/identity":
					response = map[string]any{"MediaContainer": map[string]any{"machineIdentifier": "server"}}
				case strings.HasPrefix(r.URL.Path, "/plex/library/metadata/"):
					keys := strings.Split(strings.TrimPrefix(r.URL.Path, "/plex/library/metadata/"), ",")
					items := []any{}
					for _, key := range keys {
						if key != "101" {
							items = append(items, map[string]any{"ratingKey": key})
						}
					}
					response = map[string]any{"MediaContainer": map[string]any{"Metadata": items}}
				case r.URL.Path == "/plex/status/sessions/history/all":
					assert.GreaterOrEqual(t, r.URL.Query().Get("X-Plex-Container-Size"), "1000")
					if scenario == "failed Plex history" {
						w.WriteHeader(503)
						return
					}
					response = map[string]any{"MediaContainer": map[string]any{"size": 1, "totalSize": 1, "Metadata": []any{map[string]any{"ratingKey": "100", "accountID": 42, "viewedAt": base + 50}}}}
				default:
					t.Errorf("unexpected %s", r.URL)
					w.WriteHeader(404)
					return
				}
				assert.NoError(t, json.MarshalWrite(w, response))
			}))
			defer upstream.Close()
			pc, err := db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Playback: true}, Kind: "plex", URL: upstream.URL + "/plex", Libraries: []store.Library{{ID: "1"}}}, "plex-key")
			require.NoError(t, err)
			require.NoError(t, db.RecordPlexGUIDs(t.Context(), pc.ID, []store.PlexGUID{{LibraryID: "1", Identity: "tmdb:19", GUID: "plex://movie/stable"}}, time.Now()))
			if scenario == "recorder cutoff" || scenario == "open stream" {
				p := store.Play{ServerKind: "plex", ServerID: "server", Source: "recorder", NativeID: fmt.Sprintf("session:999:%d", base+500), StartedAt: time.Unix(base+500, 0).UTC().Format(store.WatchTimeFormat), EndedAt: time.Unix(base+550, 0).UTC().Format(store.WatchTimeFormat)}
				if scenario == "open stream" {
					require.NoError(t, db.SavePlexPoll(t.Context(), pc, "server", pc.ID, []store.PlexStream{{ConnectionID: pc.ID, SessionID: "s", SessionKey: "1", RatingKey: "999", Viewer: store.Viewer{NativeID: "42", Name: "Current name"}, Play: p, LastSeenAt: p.EndedAt, LastState: "playing"}}, nil))
				} else {
					require.NoError(t, db.BeginWatchSync(t.Context(), pc, "server"))
					require.NoError(t, db.SaveWatchPage(t.Context(), pc, "server", []store.ViewerPlay{{Viewer: store.Viewer{NativeID: "42", Name: "Current name"}, Play: p}}, nil, true))
				}
			}
			source, err := db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Playback: true}, Kind: "tautulli", URL: upstream.URL + "/tautulli"}, "private-api-key")
			require.NoError(t, err)
			require.NoError(t, db.StartTautulli(t.Context(), source))
			svc := New(db, zerolog.New(&log), nil, WithTautulliRequestInterval(testTautulliInterval))
			err = svc.Poll(t.Context(), source.ID)
			if scenario == "mismatch" {
				require.Error(t, err)
				plays, e := db.Plays(t.Context(), 500, nil)
				require.NoError(t, e)
				require.Empty(t, plays)
				return
			}
			if scenario == "failed page" {
				require.Error(t, err)
				state, e := db.TautulliImport(t.Context(), source.ID)
				require.NoError(t, e)
				require.Equal(t, 1000, state.RowsRead)
				require.Equal(t, "error", state.Status)
				failPage = false
				require.NoError(t, db.StartTautulli(t.Context(), source))
				svc = New(db, zerolog.New(&log), nil, WithTautulliRequestInterval(testTautulliInterval))
				require.NoError(t, svc.Poll(t.Context(), source.ID))
				require.Equal(t, []int{0, 1000, 0, 1000, 0, 1000}, offsets)
			} else {
				require.NoError(t, err)
			}
			state, err := db.TautulliImport(t.Context(), source.ID)
			require.NoError(t, err)
			require.Equal(t, "done", state.Status)
			require.Equal(t, 1, state.SkippedMalformed)
			if scenario == "failed page" {
				require.Equal(t, 1002, state.RowsRead)
				require.Equal(t, 1001, state.Imported)
				ids := map[string]bool{}
				var before *store.PlayBefore
				for {
					page, e := db.Plays(t.Context(), 500, before)
					require.NoError(t, e)
					if len(page) == 0 {
						break
					}
					for _, p := range page {
						require.False(t, ids[p.NativeID])
						ids[p.NativeID] = true
					}
					last := page[len(page)-1]
					before = &store.PlayBefore{EndedAt: last.EndedAt, ID: last.ID}
				}
				require.Len(t, ids, 1001)
				for n := 1; n <= 1002; n++ {
					require.Equal(t, n != 4, ids[fmt.Sprintf("tautulli:%d", n)])
				}
			}

			plays, err := db.Plays(t.Context(), 500, nil)
			require.NoError(t, err)
			if scenario == "recorder cutoff" || scenario == "open stream" {
				require.Equal(t, 2, state.SkippedCutoff)
				require.Equal(t, 1, state.SkippedOverlap)
				require.Equal(t, 3, state.Imported)
				require.Equal(t, time.Unix(base+500, 0).UTC().Format(store.WatchTimeFormat), state.Cutoff)
			}
			if scenario == "no recorder" {
				require.Equal(t, 6, state.Imported)
				require.False(t, state.RecorderBoundary)
			}
			found := map[string]store.Play{}
			for _, p := range plays {
				found[p.NativeID] = p
			}
			if scenario != "failed page" {
				require.Equal(t, new("Title 0"), found["tautulli:1"].Title)
				require.Nil(t, found["tautulli:1"].PlexGUID)
				require.Nil(t, found["tautulli:2"].TMDBID)
				require.Equal(t, new("Title 1"), found["tautulli:2"].Title)
				require.Nil(t, found["tautulli:2"].Completed)
				require.Equal(t, new(int64(19)), found["tautulli:3"].TMDBID)
				if scenario == "failed Plex history" {
					require.Nil(t, found["tautulli:1"].Completed)
				} else {
					require.Equal(t, new(true), found["tautulli:1"].Completed)
					require.Equal(t, new(false), found["tautulli:3"].Completed)
				}
				require.Nil(t, found["tautulli:1"].DurationSeconds)
				require.Equal(t, new(float64(40)), found["tautulli:1"].WatchedSeconds)
				require.Equal(t, new(float64(10)), found["tautulli:1"].PausedSeconds)
				if scenario == "recorder cutoff" {
					require.Equal(t, found["tautulli:1"].ViewerID, found[fmt.Sprintf("session:999:%d", base+500)].ViewerID)
					require.Equal(t, "Current name", found["tautulli:1"].ViewerName)
				}
			}
			if scenario == "no recorder" {
				another, e := db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Playback: true}, Kind: "tautulli", URL: upstream.URL + "/tautulli"}, "private-api-key")
				require.NoError(t, e)
				require.NoError(t, db.StartTautulli(t.Context(), another))
				require.NoError(t, svc.Poll(t.Context(), another.ID))
				duplicated, e := db.TautulliImport(t.Context(), another.ID)
				require.NoError(t, e)
				require.Equal(t, 0, duplicated.Imported)
				retained, e := db.Plays(t.Context(), 500, nil)
				require.NoError(t, e)
				require.Len(t, retained, 6)
			}
			before := state.Imported
			require.NoError(t, db.StartTautulli(t.Context(), source))
			require.NoError(t, svc.Poll(t.Context(), source.ID))
			state, err = db.TautulliImport(t.Context(), source.ID)
			require.NoError(t, err)
			require.Zero(t, state.Imported)
			require.Equal(t, before, state.Existing)
			svc.pollLogged(t.Context(), source.ID)
			require.NotContains(t, log.String(), "private-api-key")
		})
	}
}
