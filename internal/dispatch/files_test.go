// SPDX-License-Identifier: GPL-2.0-or-later

package dispatch_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/dispatch"
	"github.com/curatebrr/curatebrr/internal/emby"
	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
	"github.com/curatebrr/curatebrr/internal/store/storetest"
)

const (
	fileUser   = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	fileServer = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	fileView   = "cccccccccccccccccccccccccccccccc"
	fileParent = "11111111111111111111111111111111"
	fileRoot   = "/media/Movies/Old {tmdb-7}"
)

type fileFixture struct {
	*acceptanceFixture
	server     store.Connection
	writes     []string
	denyRead   bool
	afterWrite func() int
}

func newFileFixture(t *testing.T, kind string) *fileFixture {
	t.Helper()
	ctx := t.Context()
	f := &fileFixture{acceptanceFixture: &acceptanceFixture{kind: kind, now: time.Date(2026, 12, 19, 0, 0, 0, 0, time.UTC), database: filepath.Join(t.TempDir(), "files.db")}}
	f.open(t)
	t.Cleanup(func() { require.NoError(t, f.db.Close()) })
	var err error
	c := store.Connection{Kind: kind, URL: "http://files.invalid", Mapping: store.PathMapping{From: "/arr", To: "/media"}, Libraries: []store.Library{{ID: "3", Name: "Movies"}}}
	token := "fixture"
	if kind == "emby" {
		token = fileUser + ":" + token
		client, e := emby.New(c, token, time.Second, dispatchTransport(f.remote))
		require.NoError(t, e)
		c.Libraries, err = client.Libraries(ctx)
		require.NoError(t, err)
	}
	c.SelectedLibraries = []string{c.Libraries[0].ID}
	c.Uses = &groups.Uses{Refreshes: true}
	f.server, err = f.db.CreateConnection(ctx, c, token)
	require.NoError(t, err)
	f.source, err = f.db.CreateConnection(ctx, store.Connection{Uses: &groups.Uses{Refreshes: true}, Kind: "radarr", URL: "http://source.invalid"}, "fixture")
	require.NoError(t, err)
	return f
}

func (f *fileFixture) open(t *testing.T) {
	t.Helper()
	var err error
	f.db, err = storetest.Open(t.Context(), f.database, store.WithClock(func() time.Time { return f.now }))
	require.NoError(t, err)
	f.service = dispatch.New(f.db, time.Minute, zerolog.Nop(), dispatchTransport(f.remote), dispatch.WithClock(func() time.Time { return f.now }))
}

func (f *fileFixture) remote(r *http.Request) (*http.Response, error) {
	reply := func(code int, body any) (*http.Response, error) {
		data, err := json.Marshal(body)
		return &http.Response{StatusCode: code, Body: io.NopCloser(bytes.NewReader(data))}, err
	}
	if r.Method == http.MethodPost {
		if r.URL.Path == "/Library/Media/Updated" {
			var body struct {
				Updates []struct{ Path, UpdateType string }
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				return nil, err
			}
			for _, v := range body.Updates {
				f.writes = append(f.writes, v.UpdateType+" "+v.Path)
			}
		} else {
			f.writes = append(f.writes, r.URL.Path)
		}
		if f.afterWrite != nil {
			return reply(f.afterWrite(), nil)
		}
		return reply(204, nil)
	}
	f.reads++
	endpoint := strings.TrimPrefix(r.URL.Path, "/Users/"+fileUser)
	switch endpoint {
	case "/System/Info":
		return reply(200, map[string]string{"ProductName": "Jellyfin Server", "Version": "12.4.0", "Id": fileServer})
	case "":
		return reply(200, map[string]any{"Id": fileUser, "ServerId": fileServer, "Policy": map[string]any{"IsAdministrator": false, "EnableAllFolders": false, "EnabledFolders": []string{fileView}}})
	case "/UserViews", "/Views":
		return reply(200, map[string]any{"Items": []any{map[string]string{"Id": "3", "Guid": fileView, "Type": "CollectionFolder", "Name": "Movies", "ServerId": fileServer}}})
	case "/Items/" + fileParent:
		return reply(200, map[string]any{"Id": fileParent, "ServerId": fileServer, "Type": "Folder", "Path": "/media/Movies", "IsFolder": true})
	}
	if f.denyRead {
		return reply(403, nil)
	}
	var rows []any
	for i, file := range f.files {
		id := fmt.Sprintf("%032d", i+2)
		leaf := map[string]any{"Id": id, "ServerId": fileServer, "ParentId": fileParent, "Path": file.Path, "IsFolder": false, "Type": "Movie", "MediaSources": []any{map[string]any{"Path": file.Path, "Size": file.Size}}}
		if endpoint == "/Items/"+id {
			return reply(200, leaf)
		}
		rows = append(rows, leaf)
	}
	if endpoint == "/Items" && r.URL.Query().Get("ParentId") == "3" && r.URL.Query().Get("Recursive") == "false" {
		return reply(200, map[string]any{"Items": rows, "TotalRecordCount": len(rows)})
	}
	return reply(400, nil)
}

func (f *fileFixture) imported(t *testing.T, id int64, title store.ArrTitle, index int) {
	t.Helper()
	f.save(t, id, "downloadFolderImported", title, map[string]any{"data": map[string]string{"importedPath": title.Files[index].Path}})
}

func TestFileNewMovieUnderListedMoviesParent(t *testing.T) {
	for _, kind := range []string{"jellyfin", "emby"} {
		t.Run(kind, func(t *testing.T) {
			f := newFileFixture(t, kind)
			// A Movies view can list the leaf without listing its title folder.
			f.files = []store.ArrFile{{Path: "/media/Movies/Other (2020)/Other.mkv", Size: 11}}
			f.imported(t, 1, f.title(), 0)
			f.dispatch(t)
			require.Equal(t, []string{"Modified " + fileRoot + "/movie.mkv"}, f.writes)
			require.Equal(t, store.ConfirmationPending, f.records(t)[0].State)

			f.files = append(f.files, store.ArrFile{Path: fileRoot + "/movie.mkv", Size: 123})
			f.reads = 0
			f.now = f.now.Add(time.Hour)
			require.NoError(t, f.service.Pass(t.Context(), f.now))
			require.Equal(t, store.ConfirmationConfirmed, f.records(t)[0].State)
			require.Len(t, f.writes, 1)
			require.Equal(t, map[string]int{"jellyfin": 4, "emby": 5}[kind], f.reads)
		})
	}
}

func TestFileConflictingMoviesParentStopsDelivery(t *testing.T) {
	f := newFileFixture(t, "emby")
	// Both rows claim the same physical parent but only one path is under it.
	f.files = []store.ArrFile{
		{Path: "/media/Movies/Other/Other.mkv", Size: 11},
		{Path: "/media/Movies2/Outside/Outside.mkv", Size: 12},
	}
	f.imported(t, 1, f.title(), 0)
	f.now = f.now.Add(time.Minute)
	require.ErrorIs(t, f.service.Dispatch(t.Context(), f.now), emby.ErrResponse)
	require.Empty(t, f.writes)
}

func TestFileUpgradeAndRemoval(t *testing.T) {
	for _, kind := range []string{"jellyfin", "emby"} {
		for _, reason := range []string{"Upgrade", "Manual"} {
			for _, reverse := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/%s/reverse=%t", kind, reason, reverse), func(t *testing.T) {
					f := newFileFixture(t, kind)
					title := f.title()
					old := title.Files[0].Path
					title.Files[0].Path = title.Path + "/new.mkv"
					f.files = []store.ArrFile{{Path: fileRoot + "/movie.mkv", Size: 10}}
					if reverse {
						f.imported(t, 1, title, 0)
					}
					f.save(t, 2, "movieFileDeleted", title, map[string]any{"sourceTitle": old, "data": map[string]string{"reason": reason}})
					if !reverse {
						f.imported(t, 1, title, 0)
					}
					f.dispatch(t)
					want := "Modified " + fileRoot + "/movie.mkv"
					if kind == "emby" {
						want = "/Items/00000000000000000000000000000002/Refresh"
					}
					require.ElementsMatch(t, []string{want, "Modified " + fileRoot + "/new.mkv"}, f.writes)
					require.Equal(t, store.ConfirmationPending, f.records(t)[0].State)
					f.files = append(f.files, store.ArrFile{Path: fileRoot + "/new.mkv", Size: 123})
					f.now = f.now.Add(time.Hour)
					require.NoError(t, f.service.Pass(t.Context(), f.now))
					state := store.ConfirmationConfirmed
					if reason == "Manual" {
						state = store.ConfirmationRetry
					}
					require.Equal(t, state, f.records(t)[0].State)
				})
			}
		}
	}
}

func TestFilePartialDeliverySurvivesRestart(t *testing.T) {
	f := newFileFixture(t, "emby")
	title := f.title()
	title.Files = append(title.Files, store.ArrFile{Path: title.Path + "/second.mkv", Size: 11}, store.ArrFile{Path: title.Path + "/unchanged.mkv", Size: 12})
	f.files = []store.ArrFile{{Path: fileRoot + "/movie.mkv", Size: 123}, {Path: fileRoot + "/second.mkv", Size: 11}, {Path: fileRoot + "/unchanged.mkv", Size: 12}}
	f.imported(t, 1, title, 0)
	f.imported(t, 2, title, 1)
	f.afterWrite = func() int {
		if len(f.writes) == 2 {
			return 503
		}
		return 204
	}
	f.now = f.now.Add(time.Minute)
	require.Error(t, f.service.Dispatch(t.Context(), f.now))
	require.NoError(t, f.db.Close())
	f.open(t)
	f.dispatch(t)
	f.dispatch(t)
	require.Equal(t, []string{"/Items/00000000000000000000000000000002/Refresh", "/Items/00000000000000000000000000000003/Refresh", "/Items/00000000000000000000000000000003/Refresh"}, f.writes)
}

func TestFileDeniedNeverFallsBack(t *testing.T) {
	for _, kind := range []string{"jellyfin", "emby"} {
		for _, read := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/read=%t", kind, read), func(t *testing.T) {
				f := newFileFixture(t, kind)
				f.files = []store.ArrFile{{Path: fileRoot + "/movie.mkv", Size: 123}}
				f.denyRead = read
				f.afterWrite = func() int { return 403 }
				f.imported(t, 1, f.title(), 0)
				f.now = f.now.Add(time.Minute)
				require.Error(t, f.service.Dispatch(t.Context(), f.now))
				if read {
					require.Empty(t, f.writes)
				} else {
					require.Len(t, f.writes, 1)
				}
				health, err := f.db.ServerHealth(t.Context(), f.server.ID)
				require.NoError(t, err)
				require.Equal(t, "File refresh denied", health.LastError)
				rows, err := f.db.RefreshConfirmations(t.Context())
				require.NoError(t, err)
				require.Empty(t, rows)
			})
		}
	}
}

func TestFileTitleRemovalNeedsExactAbsence(t *testing.T) {
	f := newFileFixture(t, "jellyfin")
	title := f.title()
	require.NoError(t, f.db.SaveArrPoll(t.Context(), f.source, f.now, nil, []store.ArrTitle{title}, true))
	f.files = []store.ArrFile{{Path: fileRoot + "/movie.mkv", Size: 123}, {Path: fileRoot + "/control.mkv", Size: 10}}
	title.Files = nil
	title.Removed = true
	f.save(t, 1, "MovieDelete", title, map[string]any{"movie": map[string]string{"folderPath": title.Path}})
	f.dispatch(t)
	require.Equal(t, []string{"Modified " + fileRoot + "/movie.mkv"}, f.writes)
	row := f.records(t)[0]
	require.Equal(t, []string{title.Path + "/movie.mkv"}, row.Absent)
	require.Empty(t, row.Expected)
	f.now = f.now.Add(time.Hour)
	require.NoError(t, f.service.Pass(t.Context(), f.now))
	require.Equal(t, store.ConfirmationRetry, f.records(t)[0].State)
	f.files = f.files[1:]
	f.now = f.now.Add(time.Hour)
	require.NoError(t, f.service.Pass(t.Context(), f.now))
	require.Equal(t, store.ConfirmationDeleted, f.records(t)[0].State)
}

func TestFileSendStopsAtConnectionChange(t *testing.T) {
	f := newFileFixture(t, "emby")
	title := f.title()
	title.Files = append(title.Files, store.ArrFile{Path: title.Path + "/other.mkv", Size: 42})
	f.files = []store.ArrFile{{Path: fileRoot + "/movie.mkv", Size: 123}}
	f.imported(t, 1, title, 0)
	f.imported(t, 2, title, 1)
	f.afterWrite = func() int {
		replacement := fileUser + ":replacement"
		if _, err := f.db.UpdateConnection(t.Context(), f.server, &replacement); err != nil {
			t.Error(err)
		}
		return 204
	}
	f.now = f.now.Add(time.Minute)
	require.ErrorIs(t, f.service.Dispatch(t.Context(), f.now), store.ErrConnectionChanged)
	require.Equal(t, []string{"/Items/00000000000000000000000000000002/Refresh"}, f.writes)
	rows, err := f.db.RefreshConfirmations(t.Context())
	require.NoError(t, err)
	require.Empty(t, rows)
	pending, err := f.db.PendingRefreshes(t.Context())
	require.NoError(t, err)
	require.Len(t, pending, 1)
}
