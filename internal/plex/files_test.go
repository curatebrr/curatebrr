// SPDX-License-Identifier: GPL-2.0-or-later

package plex_test

import (
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/plex"
)

func TestFilesResolvesMusicByPathThenExternalID(t *testing.T) {
	for _, tc := range []struct {
		name  string
		title plex.Title
		want  []plex.File
		album bool
	}{
		{name: "album path", title: plex.Title{Path: "/media/Music/Artist/Album"}, want: []plex.File{{Path: "/media/Music/Artist/Album/01.flac", Size: 101}, {Path: "/media/Music/Artist/Album/02.flac", Size: 202}}},
		{name: "file path", title: plex.Title{Path: "/media/Music/Artist/Album/02.flac"}, want: []plex.File{{Path: "/media/Music/Artist/Album/02.flac", Size: 202}}},
		{name: "path wins", title: plex.Title{Path: "/media/Music/Artist/Album", ExternalID: "mbid://album-id"}, want: []plex.File{{Path: "/media/Music/Artist/Album/01.flac", Size: 101}, {Path: "/media/Music/Artist/Album/02.flac", Size: 202}}},
		{name: "external id fallback", title: plex.Title{Path: "/media/Music/Old Artist/Album", ExternalID: "mbid://album-id"}, want: []plex.File{{Path: "/media/Music/New Artist/Album/01.flac", Size: 303}}, album: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			key := "80"
			var leaves []string
			client, err := plex.New(musicConnection(), "owner-secret", time.Second, zerolog.Nop(), roundTripFunc(func(r *http.Request) (*http.Response, error) {
				require.Equal(t, http.MethodGet, r.Method)
				require.Equal(t, "owner-secret", r.Header.Get("X-Plex-Token"))
				query := r.URL.Query()
				body := ""
				if strings.HasPrefix(r.URL.Path, "/library/metadata/") {
					require.True(t, tc.album, "path identity must not need a ratingKey")
					require.Equal(t, "/library/metadata/"+key+"/allLeaves", r.URL.Path)
					leaves = append(leaves, key)
					body = `{"MediaContainer":{"size":1,"Metadata":[{"Media":[{"Part":[{"file":"/media/Music/New Artist/Album/01.flac","size":303}]}]}]}}`
				} else {
					require.Equal(t, "/library/sections/3/all", r.URL.Path, "only selected library metadata is read")
					require.Equal(t, "1", query.Get("includeGuids"))
					switch query.Get("type") {
					case "10":
						start := query.Get("X-Plex-Container-Start")
						if start == "" || start == "0" {
							body = `{"MediaContainer":{"size":1,"offset":0,"totalSize":2,"Metadata":[{"ratingKey":"old-key","Media":[{"Part":[{"file":"/media/Music/Artist/Album/01.flac","size":101},{"file":"/media/Music/Artist/Album2/bonus.flac","size":999}]}]}]}}`
						} else {
							require.Equal(t, "1", start)
							require.Equal(t, "1", query.Get("X-Plex-Container-Size"), "continue with the page size Plex returned")
							body = `{"MediaContainer":{"size":1,"offset":1,"totalSize":2,"Metadata":[{"ratingKey":"new-key","Media":[{"Part":[{"file":"/media/Music/Artist/Album/02.flac","size":202}]}]}]}}`
						}
					case "9":
						require.True(t, tc.album, "external fallback runs only after no path matches")
						body = `{"MediaContainer":{"size":1,"Metadata":[{"ratingKey":"` + key + `","Guid":[{"id":"mbid://album-id"}]}]}}`
					default:
						t.Fatalf("unexpected query %s", r.URL.String())
					}
				}
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
			}))
			require.NoError(t, err)
			for _, currentKey := range []string{"80", "900"} {
				key = currentKey
				files, err := client.Files(t.Context(), tc.title)
				require.NoError(t, err)
				require.Equal(t, tc.want, files)
			}
			if tc.album {
				require.Equal(t, []string{"80", "900"}, leaves, "resolve fresh identity on every call")
			}
		})
	}
}

func TestFilesReturnsTypedFailuresWithoutUpstreamSecrets(t *testing.T) {
	for _, tc := range []struct {
		status int
		body   string
		want   error
	}{
		{status: 200, body: `{"MediaContainer":{"size":0}}`, want: plex.ErrNotFound},
		{status: 200, body: `{"MediaContainer":{"size":1,"Metadata":[{"Media":[{"Part":[{"file":"/media/Music/Artist/Album/01.flac"}]}]}]}}`, want: plex.ErrResponse},
		{status: 200, body: `{"MediaContainer":{"size":2,"Metadata":[{"Media":[{"Part":[{"file":"/media/Music/Artist/Album/01.flac","size":101}]}]}]}}`, want: plex.ErrResponse},
		{status: 200, body: `{"MediaContainer":{"size":0,"offset":0,"totalSize":2}}`, want: plex.ErrResponse},
		{status: 200, body: `owner-secret`, want: plex.ErrResponse},
		{status: 401, body: `owner-secret`, want: plex.ErrUnauthorized},
		{status: 503, body: `owner-secret`, want: plex.ErrUnreachable},
		{status: 302, body: `owner-secret`, want: plex.ErrResponse},
	} {
		t.Run(strconv.Itoa(tc.status)+tc.body, func(t *testing.T) {
			calls := 0
			client, err := plex.New(musicConnection(), "owner-secret", time.Second, zerolog.Nop(), roundTripFunc(func(*http.Request) (*http.Response, error) {
				calls++
				return &http.Response{StatusCode: tc.status, Body: io.NopCloser(strings.NewReader(tc.body)), Header: http.Header{"Location": {"https://changed.invalid/"}}}, nil
			}))
			require.NoError(t, err)
			_, err = client.Files(t.Context(), plex.Title{Path: "/media/Music/Artist/Album"})
			require.ErrorIs(t, err, tc.want)
			require.NotContains(t, err.Error(), "owner-secret")
			require.Equal(t, 1, calls)
		})
	}
}

func TestFilesPagesWhenPlexOmitsPageSize(t *testing.T) {
	calls := 0
	client, err := plex.New(musicConnection(), "owner-secret", time.Second, zerolog.Nop(), roundTripFunc(func(r *http.Request) (*http.Response, error) {
		calls++
		body := `{"MediaContainer":{"offset":0,"totalSize":2,"Metadata":[{"Media":[{"Part":[{"file":"/media/Music/Artist/Album/01.flac","size":101}]}]}]}}`
		if r.URL.Query().Get("X-Plex-Container-Start") != "" {
			require.Equal(t, "1", r.URL.Query().Get("X-Plex-Container-Start"))
			require.Equal(t, "1", r.URL.Query().Get("X-Plex-Container-Size"))
			body = `{"MediaContainer":{"offset":1,"totalSize":2,"Metadata":[{"Media":[{"Part":[{"file":"/media/Music/Artist/Album/02.flac","size":202}]}]}]}}`
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
	}))
	require.NoError(t, err)

	files, err := client.Files(t.Context(), plex.Title{Path: "/media/Music/Artist/Album"})
	require.NoError(t, err)
	require.Equal(t, []plex.File{{Path: "/media/Music/Artist/Album/01.flac", Size: 101}, {Path: "/media/Music/Artist/Album/02.flac", Size: 202}}, files)
	require.Equal(t, 2, calls)
}

func TestFilesAcceptsFinalPageWithoutPlexSizeOrTotal(t *testing.T) {
	calls := 0
	client, err := plex.New(musicConnection(), "owner-secret", time.Second, zerolog.Nop(), roundTripFunc(func(r *http.Request) (*http.Response, error) {
		calls++
		body := `{"MediaContainer":{"Metadata":[{"Media":[{"Part":[{"file":"/media/Music/Artist/Album/01.flac","size":101}]}]}]}}`
		if r.URL.Query().Get("X-Plex-Container-Start") != "" {
			require.Equal(t, "1", r.URL.Query().Get("X-Plex-Container-Start"))
			require.Equal(t, "1", r.URL.Query().Get("X-Plex-Container-Size"))
			body = `{"MediaContainer":{"offset":1,"Metadata":[]}}`
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
	}))
	require.NoError(t, err)

	files, err := client.Files(t.Context(), plex.Title{Path: "/media/Music/Artist/Album"})
	require.NoError(t, err)
	require.Equal(t, []plex.File{{Path: "/media/Music/Artist/Album/01.flac", Size: 101}}, files)
	require.Equal(t, 2, calls)
}

func TestFilesStopsAtShortPageWithoutPlexSizeOrTotal(t *testing.T) {
	calls := 0
	client, err := plex.New(musicConnection(), "owner-secret", time.Second, zerolog.Nop(), roundTripFunc(func(r *http.Request) (*http.Response, error) {
		calls++
		body := `{"MediaContainer":{"offset":0,"Metadata":[{"Media":[{"Part":[{"file":"/media/Music/Artist/Album/01.flac","size":101}]}]},{"Media":[{"Part":[{"file":"/media/Music/Artist/Album/02.flac","size":102}]}]}]}}`
		if r.URL.Query().Get("X-Plex-Container-Start") != "" {
			require.Equal(t, "2", r.URL.Query().Get("X-Plex-Container-Start"))
			require.Equal(t, "2", r.URL.Query().Get("X-Plex-Container-Size"))
			body = `{"MediaContainer":{"offset":2,"Metadata":[{"Media":[{"Part":[{"file":"/media/Music/Artist/Album/03.flac","size":103}]}]}]}}`
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
	}))
	require.NoError(t, err)

	files, err := client.Files(t.Context(), plex.Title{Path: "/media/Music/Artist/Album"})
	require.NoError(t, err)
	require.Equal(t, []plex.File{{Path: "/media/Music/Artist/Album/01.flac", Size: 101}, {Path: "/media/Music/Artist/Album/02.flac", Size: 102}, {Path: "/media/Music/Artist/Album/03.flac", Size: 103}}, files)
	require.Equal(t, 2, calls)
}

func TestFilesExternalTrackAndArtistIDs(t *testing.T) {
	for _, kind := range []string{"track", "artist"} {
		t.Run(kind, func(t *testing.T) {
			client, err := plex.New(musicConnection(), "owner-secret", time.Second, zerolog.Nop(), roundTripFunc(func(r *http.Request) (*http.Response, error) {
				body := `{"MediaContainer":{"size":0}}`
				switch r.URL.Path {
				case "/library/sections/3/all":
					if kind == "track" && r.URL.Query().Get("type") == "10" {
						body = `{"MediaContainer":{"size":1,"Metadata":[{"Guid":[{"id":"mbid://track-id"}],"Media":[{"Part":[{"file":"/media/Music/Artist/Album/01.flac","size":101}]}]}]}}`
					}
					if kind == "artist" && r.URL.Query().Get("type") == "8" {
						body = `{"MediaContainer":{"size":1,"Metadata":[{"ratingKey":"fresh-artist","guid":"mbid://artist-id"}]}}`
					}
				case "/library/metadata/fresh-artist/allLeaves":
					require.Equal(t, "artist", kind)
					body = `{"MediaContainer":{"size":1,"Metadata":[{"Media":[{"Part":[{"file":"/media/Music/Artist/Album/01.flac","size":101}]}]}]}}`
				default:
					t.Fatalf("unexpected Plex path %s", r.URL.Path)
				}
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
			}))
			require.NoError(t, err)
			files, err := client.Files(t.Context(), plex.Title{ExternalID: "mbid://" + kind + "-id"})
			require.NoError(t, err)
			require.Equal(t, []plex.File{{Path: "/media/Music/Artist/Album/01.flac", Size: 101}}, files)
		})
	}
}
