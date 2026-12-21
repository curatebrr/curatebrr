// SPDX-License-Identifier: GPL-2.0-or-later

package emby_test

import (
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/emby"
	"github.com/curatebrr/curatebrr/internal/mediafile"
)

func TestMovieLookupRequiresPhysicalParentForNewSibling(t *testing.T) {
	const (
		items   = userPath + "/Items"
		parent  = `{"ServerId":"` + serverID + `","Id":"12","IsFolder":true,"Type":"Folder","Path":"/config/lab/Target"}`
		listed  = `{"Id":"13","ParentId":"12","ServerId":"` + serverID + `","Type":"Movie","IsFolder":false,"Path":"` + path + `"}`
		sibling = "/config/lab/Target/New.mkv"
	)
	detail := `{"ParentId":"12","IsFolder":false,"Type":"Movie",` + video[1:]
	for _, tc := range []struct {
		name, movie, folderDetail, movieDetail string
		fail, denied                           bool
		size                                   int64
	}{
		{"verified parent", listed, parent, detail, false, false, 3826},
		{"unknown direct size", listed, parent, strings.Replace(detail, `,"Size":3826`, "", 1), false, false, 0},
		{"no parent proof", strings.Replace(listed, `"ParentId":"12",`, "", 1), "", strings.Replace(detail, `"ParentId":"12",`, "", 1), false, false, 3826},
		{"movie in its own folder", listed, strings.Replace(parent, "/Target", "", 1), detail, false, false, 3826},
		{"wrong parent path", listed, strings.Replace(parent, "/Target", "/Tar", 1), detail, true, false, 0},
		{"virtual parent", listed, strings.Replace(parent, `"Folder"`, `"CollectionFolder"`, 1), detail, true, false, 0},
		{"parent access denied", listed, "", detail, true, true, 0},
		{"changed file", listed, "", strings.ReplaceAll(detail, path, sibling), true, false, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := newClient(t, func(r *http.Request) (*http.Response, error) {
				require.Equal(t, http.MethodGet, r.Method)
				require.Equal(t, "private-token", r.Header.Get("X-Emby-Token"))
				require.True(t, strings.HasPrefix(r.URL.String(), base))
				var body string
				switch strings.TrimPrefix(r.URL.Path, "/prefix/emby/") {
				case "System/Info":
					body = info
				case userPath:
					body = profile
				case userPath + "/Views":
					body = views
				case items:
					q := r.URL.Query()
					require.Equal(t, "3", q.Get("ParentId"))
					require.Equal(t, "false", q.Get("Recursive"))
					require.Equal(t, "Path,ParentId,MediaSources", q.Get("Fields"))
					body = `{"TotalRecordCount":1,"Items":[` + tc.movie + `]}`
				case items + "/12":
					if tc.denied {
						return &http.Response{StatusCode: 403, Body: io.NopCloser(strings.NewReader("private-token"))}, nil
					}
					require.NotEmpty(t, tc.folderDetail)
					body = tc.folderDetail
				case items + "/13":
					body = tc.movieDetail
				default:
					t.Fatalf("unexpected request %s", r.URL)
				}
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
			})
			libraries, err := client.Libraries(t.Context())
			require.NoError(t, err)
			selected := libraries[0].ID
			got, err := client.Lookup(t.Context(), []string{selected}, []string{path, sibling, "/config/lab2/Target/New.mkv"})
			if tc.fail {
				require.Error(t, err)
				require.Equal(t, tc.denied, emby.AccessDenied(err))
				require.Nil(t, got)
				return
			}
			require.NoError(t, err)
			want := []mediafile.Match{{LibraryID: selected, Path: path, ItemID: "13", Size: tc.size}}
			if tc.folderDetail != "" {
				want = append(want, mediafile.Match{LibraryID: selected, Path: sibling})
			}
			require.Equal(t, want, got)
		})
	}
}

func TestLookupRechecksSavedScopeBeforeQueryingNumericID(t *testing.T) {
	const other = "3bb3d6196eeb4091978e2cfbed005292"
	client := script(t, exchange{"System/Info", info}, exchange{userPath, profile}, exchange{userPath + "/Views", views},
		exchange{"System/Info", info}, exchange{userPath, strings.Replace(profile, folder, other, 1)},
		exchange{userPath + "/Views", strings.Replace(views, folder, other, 1)})
	libraries, err := client.Libraries(t.Context())
	require.NoError(t, err)
	got, err := client.Lookup(t.Context(), []string{libraries[0].ID}, []string{path})
	require.ErrorIs(t, err, emby.ErrResponse)
	require.Nil(t, got)
}

func TestEmbyRefreshUsesPrefixedWriteRoutes(t *testing.T) {
	var endpoints []string
	client := newClient(t, func(r *http.Request) (*http.Response, error) {
		require.Equal(t, http.MethodPost, r.Method)
		require.Equal(t, "private-token", r.Header.Get("X-Emby-Token"))
		require.Empty(t, r.Header.Get("Authorization"))
		endpoints = append(endpoints, r.URL.Path)
		if r.URL.Path == "/prefix/emby/Items/13/Refresh" {
			require.Equal(t, url.Values{
				"MetadataRefreshMode": {"FullRefresh"}, "ImageRefreshMode": {"FullRefresh"},
				"ReplaceAllMetadata": {"false"}, "ReplaceAllImages": {"false"},
				"Recursive": {"false"}, "RegenerateTrickplay": {"false"},
			}, r.URL.Query())
			require.Nil(t, r.Body)
		} else {
			require.Empty(t, r.URL.RawQuery)
			require.Equal(t, "application/json", r.Header.Get("Content-Type"))
			body, err := io.ReadAll(r.Body)
			require.NoError(t, err)
			require.JSONEq(t, `{"Updates":[{"Path":"`+path+`","UpdateType":"Modified"}]}`, string(body))
		}
		return &http.Response{StatusCode: 204, Body: http.NoBody}, nil
	})
	require.Error(t, client.RefreshItem(t.Context(), "3:scope"))
	require.NoError(t, client.RefreshItem(t.Context(), "13"))
	require.NoError(t, client.Modified(t.Context(), []string{path}))
	require.Equal(t, []string{"/prefix/emby/Items/13/Refresh", "/prefix/emby/Library/Media/Updated"}, endpoints)
}
