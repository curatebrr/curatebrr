// SPDX-License-Identifier: GPL-2.0-or-later

package jellyfin_test

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/jellyfin"
	"github.com/curatebrr/curatebrr/internal/mediafile"
)

const (
	target       = "12345678901234567890123456789012"
	root         = "23456789012345678901234567890123"
	dir          = "/config/curatebrr-lab-jellyfin"
	targetFolder = `{"ServerId":"server","Id":"` + target + `","ParentId":"` + root + `","Type":"Folder","IsFolder":true,"Path":"` + dir + `/Target"}`
)

var leaf = `{"IsFolder":false,"Type":"Video","ParentId":"` + target + `",` + video[1:]

func TestLookupTraversesOnlySelectedAncestors(t *testing.T) {
	client := newClient(t, func(r *http.Request) (*http.Response, error) {
		require.Equal(t, http.MethodGet, r.Method)
		require.Equal(t, `MediaBrowser Token="private-token"`, r.Header.Get("Authorization"))
		switch r.URL.Path {
		case "/jellyfin/System/Info":
			return reply(info)
		case "/jellyfin/UserViews":
			return reply(views)
		case "/jellyfin/Items":
			q := r.URL.Query()
			require.Equal(t, "false", q.Get("Recursive"))
			require.Equal(t, "Path,ParentId,MediaSources", q.Get("Fields"))
			require.NotEmpty(t, q.Get("Limit"))
			switch q.Get("ParentId") + "/" + q.Get("StartIndex") {
			case "library/0":
				return reply(`{"TotalRecordCount":2,"Items":[{"ServerId":"server","Type":"Folder","Id":"eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee","IsFolder":true,"Path":"` + dir + `/Tar"}]}`)
			case "library/1":
				return reply(`{"StartIndex":1,"TotalRecordCount":2,"Items":[` + targetFolder + `]}`)
			case target + "/0":
				return reply(`{"TotalRecordCount":1,"Items":[` + leaf + `]}`)
			}
		case "/jellyfin/Items/" + id:
			return reply(strings.Replace(leaf, "3826", "4123", 1))
		case "/jellyfin/Items/" + root:
			return reply(`{"Id":"` + root + `","ServerId":"server","Type":"Folder","IsFolder":true,"Path":"` + dir + `"}`)
		}
		t.Fatalf("unexpected request %s", r.URL)
		return nil, nil
	})
	names := []string{dir + "/New/Movie.mp4", path, dir + "/Target/Next.mp4", dir + "2/Outside.mp4", "/config/root/default/CuratebrrLab/No.mp4"}
	got, err := client.Lookup(t.Context(), []string{"library"}, names)
	require.NoError(t, err)
	require.Equal(t, []mediafile.Match{
		{LibraryID: "library", Path: names[0]},
		{LibraryID: "library", Path: path, ItemID: id, Size: 4123},
		{LibraryID: "library", Path: names[2]},
	}, got)
}

func TestLookupRejectsUncertainReads(t *testing.T) {
	const first = `{"TotalRecordCount":1,"Items":[` + targetFolder + `]}`
	for _, tc := range []struct{ name, page, next string }{
		{"missing list", `{"TotalRecordCount":0}`, ""},
		{"missing total", `{"Items":[]}`, ""},
		{"short read", `{"TotalRecordCount":2,"Items":[` + targetFolder + `]}`, `{"TotalRecordCount":2,"Items":[]}`},
		{"repeated page", `{"TotalRecordCount":2,"Items":[` + targetFolder + `]}`, `{"TotalRecordCount":2,"Items":[` + targetFolder + `]}`},
		{"changed total", `{"TotalRecordCount":2,"Items":[` + targetFolder + `]}`, first},
		{"bad offset", `{"StartIndex":1,"TotalRecordCount":0,"Items":[]}`, ""},
		{"wrong server", strings.Replace(first, `"server"`, `"wrong"`, 1), ""},
		{"missing path", strings.Replace(first, dir+"/Target", "", 1), ""},
		{"wrong parent", first, `{"TotalRecordCount":1,"Items":[` + strings.Replace(leaf, target, root, 1) + `]}`},
		{"two items at one path", first, `{"TotalRecordCount":2,"Items":[` + leaf + `,` + strings.Replace(leaf, id, "cccccccccccccccccccccccccccccccc", 1) + `]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := newClient(t, func(r *http.Request) (*http.Response, error) {
				switch r.URL.Path {
				case "/jellyfin/System/Info":
					return reply(info)
				case "/jellyfin/UserViews":
					return reply(views)
				case "/jellyfin/Items/" + id:
					return reply(leaf)
				case "/jellyfin/Items":
					if r.URL.Query().Get("ParentId") == "library" && r.URL.Query().Get("StartIndex") == "0" {
						return reply(tc.page)
					}
					require.NotEmpty(t, tc.next)
					return reply(tc.next)
				}
				t.Fatalf("unexpected request %s", r.URL)
				return nil, nil
			})
			got, err := client.Lookup(t.Context(), []string{"library"}, []string{path})
			require.ErrorIs(t, err, jellyfin.ErrResponse)
			require.Nil(t, got)
		})
	}
}

func TestModifiedDenialDoesNotRetryOrFollowRedirect(t *testing.T) {
	for _, status := range []int{http.StatusForbidden, http.StatusTemporaryRedirect, http.StatusNoContent} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			calls := 0
			client := newClient(t, func(r *http.Request) (*http.Response, error) {
				calls++
				require.Equal(t, http.MethodPost, r.Method)
				require.Equal(t, `MediaBrowser Token="private-token"`, r.Header.Get("Authorization"))
				require.Equal(t, "/jellyfin/Library/Media/Updated", r.URL.RequestURI())
				return &http.Response{StatusCode: status, Header: http.Header{"Location": {"https://elsewhere.invalid/private-token"}}, Body: io.NopCloser(strings.NewReader("private-token"))}, nil
			})
			err := client.Modified(t.Context(), []string{path})
			if status == http.StatusNoContent {
				require.NoError(t, err)
			} else {
				var rejected *jellyfin.Error
				require.ErrorAs(t, err, &rejected)
				require.Equal(t, status, rejected.StatusCode)
				require.Equal(t, status == http.StatusForbidden, jellyfin.AccessDenied(err))
				require.NotContains(t, err.Error(), "private-token")
			}
			require.Equal(t, 1, calls)
		})
	}
}

func TestModifiedOnlyPostsExactPaths(t *testing.T) {
	calls := 0
	client := newClient(t, func(r *http.Request) (*http.Response, error) {
		calls++
		require.Equal(t, http.MethodPost, r.Method)
		require.Equal(t, "/jellyfin/Library/Media/Updated", r.URL.RequestURI())
		require.Equal(t, "application/json", r.Header.Get("Content-Type"))
		body, err := io.ReadAll(r.Body)
		require.NoError(t, err)
		require.JSONEq(t, `{"Updates":[{"Path":"/foo & bar/1.mkv","UpdateType":"Modified"},{"Path":"/foo & bar/2.mkv","UpdateType":"Modified"}]}`, string(body))
		return reply("")
	})
	require.Error(t, client.Modified(t.Context(), []string{path, "/foo/.."}))
	require.NoError(t, client.Modified(t.Context(), []string{"/foo & bar/1.mkv", "/foo & bar/2.mkv"}))
	require.Equal(t, 1, calls)
}
