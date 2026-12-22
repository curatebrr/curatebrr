// SPDX-License-Identifier: GPL-2.0-or-later

package dispatch_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/dispatch"
	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
	"github.com/curatebrr/curatebrr/internal/store/storetest"
)

type compareAvailability struct{}

func (compareAvailability) Available(context.Context, store.Connection) (bool, error) {
	return true, nil
}

func (compareAvailability) RecordRefresh(context.Context, store.Connection, error) error {
	return nil
}

// An unknown catalog file has no arr title or provider identity. Its targeted
// refresh must still enter the ordinary quiet-period/pass/retry flow.
func TestCompareUnknownFileUsesNormalRefreshAndPasses(t *testing.T) {
	for _, kind := range []string{"silo", "plex"} {
		for _, disappears := range []bool{false, true} {
			name := kind + "/persists"
			if disappears {
				name = kind + "/removed"
			}
			t.Run(name, func(t *testing.T) {
				now := time.Date(2030, 1, 2, 12, 0, 0, 0, time.UTC)
				db, err := storetest.Open(t.Context(), filepath.Join(t.TempDir(), "unknown.db"), store.WithClock(func() time.Time { return now }))
				require.NoError(t, err)
				t.Cleanup(func() { require.NoError(t, db.Close()) })
				server, err := db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Refreshes: true}, Kind: kind, URL: "http://media.invalid", ProfileID: "admin",
					Mapping:   store.PathMapping{From: "/arr", To: "/media"},
					Libraries: []store.Library{{ID: "tv", Type: "series", Paths: []string{"/media/TV"}}}, SelectedLibraries: []string{"tv"}}, "token")
				require.NoError(t, err)
				_, err = db.CreateConnection(t.Context(), store.Connection{Kind: "sonarr", Uses: &groups.Uses{Refreshes: true}, URL: "http://sonarr.invalid"}, "fixture")
				require.NoError(t, err)
				const arrFolder = "/arr/TV/Unknown/Season 01"
				const arrPath = arrFolder + "/unknown.mkv"
				const mediaFolder = "/media/TV/Unknown/Season 01"
				const mediaPath = mediaFolder + "/unknown.mkv"
				const nativeID = "local-unmatched-episode-abc123"
				observation := store.RefreshConfirmation{
					Origin: "compare", LibraryID: "tv", Difference: "unknown to arr", ServerID: server.ID, ServerRevision: server.Revision,
					ConnectionID: server.ID, TitleID: 99, SourceKind: "sonarr", Folder: arrFolder,
					Title:  store.ArrTitle{ID: 99, Key: arrPath, Name: "unknown.mkv", Path: arrFolder},
					Absent: []string{arrPath}, Removal: true, State: store.ConfirmationMismatch,
					Seen: []store.ArrFile{{Path: mediaPath, Size: 123}},
				}
				if kind == "silo" {
					observation.ServerTitleID = nativeID
				}
				require.NoError(t, db.SaveLibraryCompare(t.Context(), server, nil,
					[]store.LibraryFile{{LibraryID: "tv", Path: mediaPath, Size: 123}}, []store.RefreshConfirmation{observation},
					false, now, now.Format(time.DateOnly), nil, ""))
				pending, err := db.PendingRefreshes(t.Context())
				require.NoError(t, err)
				require.Empty(t, pending, "an unknown title targets only the server that reported it")
				held, err := db.HeldRefreshes(t.Context())
				require.NoError(t, err)
				require.Len(t, held, 1)
				require.Equal(t, server.ID, held[0].ServerID)
				refreshes, reads := 0, 0
				present := true
				transport := dispatchTransport(func(r *http.Request) (*http.Response, error) {
					status, body := http.StatusAccepted, ""
					if r.URL.Path == "/api/v2/scan" || r.URL.Path == "/library/sections/tv/refresh" {
						refreshes++
						if kind == "silo" {
							assert.Equal(t, "/api/v2/scan", r.URL.Path)
							var request struct {
								Path string `json:"path"`
							}
							if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
								return nil, err
							}
							assert.Equal(t, mediaFolder, request.Path)
						} else {
							assert.Equal(t, "/library/sections/tv/refresh", r.URL.Path)
							assert.Equal(t, mediaFolder, r.URL.Query().Get("path"))
						}
					} else {
						reads++
						status = http.StatusOK
						if kind == "silo" {
							assert.Equal(t, "/api/v2/catalog/items/"+nativeID, r.URL.Path, "use the observed native identity instead of inventing a provider identity")
							body = `{"type":"episode","versions":[{"file_path":"` + mediaPath + `","file_size":123}]}`
							if !present {
								status, body = http.StatusNotFound, ""
							}
						} else {
							assert.Equal(t, "/library/sections/tv/all", r.URL.Path)
							assert.Equal(t, "4", r.URL.Query().Get("type"), "unknown episodes use the TV leaf listing")
							body = `{"MediaContainer":{"size":1,"totalSize":1,"Metadata":[{"Media":[{"Part":[{"file":"` + mediaPath + `","size":123}]}]}]}}`
							if !present {
								body = `{"MediaContainer":{"size":0,"totalSize":0,"Metadata":[]}}`
							}
						}
					}
					return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}, nil
				})
				service := dispatch.New(db, 2*time.Minute, zerolog.Nop(), transport,
					dispatch.WithClock(func() time.Time { return now }), dispatch.WithAvailability(compareAvailability{}))
				now = now.Add(2*time.Minute - time.Nanosecond)
				require.NoError(t, service.Dispatch(t.Context(), now))
				require.Zero(t, refreshes, "unknown files respect the normal quiet period")
				now = now.Add(time.Nanosecond)
				require.NoError(t, service.Dispatch(t.Context(), now))
				require.Equal(t, 1, refreshes)
				rows, err := db.RefreshConfirmations(t.Context())
				require.NoError(t, err)
				require.Len(t, rows, 1)
				require.Equal(t, store.ConfirmationPending, rows[0].State)
				require.Empty(t, rows[0].Origin, "a later catalog cannot delete a dispatched observation")
				require.Equal(t, observation.ServerTitleID, rows[0].ServerTitleID)
				present = !disappears
				now = now.Add(time.Hour)
				require.NoError(t, service.Pass(t.Context(), now))
				rows, err = db.RefreshConfirmations(t.Context())
				require.NoError(t, err)
				if disappears {
					require.Equal(t, store.ConfirmationConfirmed, rows[0].State)
					require.Equal(t, 1, refreshes)
				} else {
					require.Equal(t, store.ConfirmationRetry, rows[0].State)
					require.Equal(t, 2, refreshes, "one retry after the first unconfirmed pass")
					now = now.Add(time.Hour)
					require.NoError(t, service.Pass(t.Context(), now))
					rows, err = db.RefreshConfirmations(t.Context())
					require.NoError(t, err)
					require.Equal(t, store.ConfirmationMismatch, rows[0].State)
					require.Equal(t, 2, refreshes)
				}
				before := reads
				require.NoError(t, service.Pass(t.Context(), now.Add(time.Hour)))
				require.Equal(t, before, reads, "terminal outcomes stop receiving passes")
			})
		}
	}
}

func TestCompareOnAnotherServerPreservesExistingObservation(t *testing.T) {
	for _, state := range []store.ConfirmationState{"first-run", store.ConfirmationPending, store.ConfirmationRetry, store.ConfirmationMismatch} {
		t.Run(string(state), func(t *testing.T) {
			now := time.Date(2030, 1, 2, 12, 0, 0, 0, time.UTC)
			db, err := storetest.Open(t.Context(), filepath.Join(t.TempDir(), "servers.db"), store.WithClock(func() time.Time { return now }))
			require.NoError(t, err)
			t.Cleanup(func() { require.NoError(t, db.Close()) })
			a, err := db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Refreshes: true}, Kind: "silo", URL: "http://a.test", Libraries: []store.Library{{ID: "movies", Type: "movies", Paths: []string{"/media/Movies"}}}, SelectedLibraries: []string{"movies"}}, "key")
			require.NoError(t, err)
			b := a
			b.ID, b.URL = "", "http://b.test"
			b.Uses = &groups.Uses{Refreshes: true}
			b, err = db.CreateConnection(t.Context(), b, "key")
			require.NoError(t, err)
			source, err := db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Refreshes: true}, Kind: "radarr", URL: "http://arr.test"}, "key")
			require.NoError(t, err)
			title := store.ArrTitle{ID: 1, Key: "/media/Movies/One", Path: "/media/Movies/One", Files: []store.ArrFile{{Path: "/media/Movies/One/one.mkv", Size: 100}}}
			require.NoError(t, db.SaveArrPoll(t.Context(), source, now, nil, []store.ArrTitle{title}, true))
			observation := store.RefreshConfirmation{Origin: "compare", ServerID: a.ID, ServerRevision: a.Revision, ConnectionID: source.ID, SourceKind: "radarr", TitleID: title.ID, Title: title, Folder: title.Path, Expected: title.Files, State: store.ConfirmationMismatch, TargetRevision: "compare", FinishedAt: now}
			save := func(server store.Connection, observations []store.RefreshConfirmation, first bool) {
				before, err := db.ArrTitles(t.Context(), source.ID)
				require.NoError(t, err)
				require.NoError(t, db.SaveLibraryCompare(t.Context(), server, []store.CompareSource{{Connection: source, Before: before, Titles: []store.ArrTitle{title}}}, nil, observations, first, now, now.Format(time.DateOnly), nil, ""))
			}
			save(a, []store.RefreshConfirmation{observation}, state == "first-run")
			if state != "first-run" {
				pending, err := db.PendingRefreshes(t.Context())
				require.NoError(t, err)
				targets, err := db.RefreshTargets(t.Context(), a, title.Path, pending)
				require.NoError(t, err)
				require.Len(t, targets, 1)
				require.NoError(t, db.RecordRefreshSent(t.Context(), a, targets, now, false))
				require.NoError(t, db.CompleteRefresh(t.Context(), pending, nil))
				rows, err := db.RefreshConfirmations(t.Context())
				require.NoError(t, err)
				observation = rows[0]
				if state != store.ConfirmationPending {
					next := observation
					next.State = state
					previous := observation
					previous.CredentialRevision = a.CredentialRevision
					ok, err := db.AdvanceConfirmation(t.Context(), previous, next)
					require.NoError(t, err)
					require.True(t, ok)
					saved, err := db.RefreshConfirmations(t.Context())
					require.NoError(t, err)
					require.Len(t, saved, 1)
					require.Equal(t, next.State, saved[0].State)
					observation = saved[0]
					// The existing retry was already delivered before this compare.
					held, err := db.HeldRefreshes(t.Context())
					require.NoError(t, err)
					for _, h := range held {
						require.NoError(t, db.CompleteHeldRefresh(t.Context(), a, h))
					}
				}
			}
			save(b, nil, true)
			newDifference := observation
			newDifference.ServerID, newDifference.ServerRevision = b.ID, b.Revision
			newDifference.State = store.ConfirmationMismatch
			save(b, []store.RefreshConfirmation{newDifference}, false)
			refreshes := map[string]int{}
			var refreshMu sync.Mutex
			transport := dispatchTransport(func(r *http.Request) (*http.Response, error) {
				refreshMu.Lock()
				refreshes[r.URL.Host]++
				refreshMu.Unlock()
				require.Equal(t, "/api/v2/scan", r.URL.Path)
				return &http.Response{StatusCode: http.StatusAccepted, Body: io.NopCloser(strings.NewReader(""))}, nil
			})
			service := dispatch.New(db, 2*time.Minute, zerolog.Nop(), transport, dispatch.WithClock(func() time.Time { return now }), dispatch.WithAvailability(compareAvailability{}))
			now = now.Add(2 * time.Minute)
			require.NoError(t, service.Dispatch(t.Context(), now))
			require.Zero(t, refreshes["a.test"], "another server's compare must not restart existing work")
			require.Equal(t, 1, refreshes["b.test"])
			rows, err := db.RefreshConfirmations(t.Context())
			require.NoError(t, err)
			for _, row := range rows {
				if row.ServerID == a.ID {
					require.Equal(t, observation, row, "revision, state and pass result stay intact")
				}
			}
			// A real arr event still supersedes both servers' observations.
			event := store.ArrEvent{Key: "import", TitleID: title.ID, TitleKey: title.Key, Type: "downloadFolderImported", Date: now,
				Payload: json.RawMessage(`{"data":{"importedPath":"/media/Movies/One/one.mkv"}}`)}
			require.NoError(t, db.SaveArrPoll(t.Context(), source, now, []store.ArrEvent{event}, []store.ArrTitle{title}, false))
			now = now.Add(2 * time.Minute)
			require.NoError(t, service.Dispatch(t.Context(), now))
			require.Equal(t, 1, refreshes["a.test"], "ordinary arr activity still supersedes an old mismatch")
			require.Equal(t, 2, refreshes["b.test"])
		})
	}
}
