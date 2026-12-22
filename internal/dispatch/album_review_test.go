// SPDX-License-Identifier: GPL-2.0-or-later

package dispatch_test

import (
	"encoding/json/v2"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/dispatch"
	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/requests"
	"github.com/curatebrr/curatebrr/internal/store"
)

type reviewTransport func(*http.Request) (*http.Response, error)

func (f reviewTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func reviewService(t *testing.T, f *albumFixture, transport http.RoundTripper) *dispatch.Service {
	t.Helper()
	anchor := filepath.Join(t.TempDir(), "mounted.bin")
	require.NoError(t, os.WriteFile(anchor, nil, 0600))
	return dispatch.New(f.db, 2*time.Minute, zerolog.Nop(), nil, dispatch.WithAnchorPath(anchor), dispatch.WithAlbumReader(requests.NewMusicLookup(f.db, zerolog.Nop(), transport, time.Now)))
}

func TestLargeCompleteAlbumFitsTwoRequests(t *testing.T) {
	f := newAlbumFixture(t, true, 2)
	calls := 0
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		items := []map[string]any{{"ratingKey": "album", "type": "album", "title": "Album", "parentTitle": "Artist", "guid": "mbid://" + importedGroup}}
		total := 1
		if strings.HasSuffix(r.URL.Path, "/children") {
			total = 60
			items = nil
			limit, err := strconv.Atoi(r.URL.Query().Get("X-Plex-Container-Size"))
			assert.NoError(t, err)
			start, _ := strconv.Atoi(r.URL.Query().Get("X-Plex-Container-Start"))
			for i := start; i < min(start+limit, total); i++ {
				items = append(items, map[string]any{"ratingKey": "t" + strconv.Itoa(i), "type": "track", "index": i + 1})
			}
		}
		assert.NoError(t, json.MarshalWrite(w, map[string]any{"MediaContainer": map[string]any{"size": len(items), "offset": 0, "totalSize": total, "Metadata": items}}))
	}))
	t.Cleanup(remote.Close)
	c, err := f.db.CreateConnection(t.Context(), store.Connection{Kind: "plex", Uses: &groups.Uses{Refreshes: true}, URL: remote.URL, Libraries: []store.Library{{ID: "music", Type: "artist", Paths: []string{"/Music"}}}, SelectedLibraries: []string{"music"}}, "token")
	require.NoError(t, err)
	observed, complete, _, err := requests.NewMusicLookup(f.db, zerolog.Nop(), nil, time.Now).AlbumTracks(t.Context(), c, "token", albumCheck(t, f), store.AlbumScope{Tracks: 60})
	require.NoError(t, err, "a valid complete 60-track album should fit its two-request album+tracks read")
	require.True(t, complete)
	require.Equal(t, 60, observed)
	require.Equal(t, 2, calls)
}

func TestRenameDoesNotRecheckAConfirmedImport(t *testing.T) {
	f := newAlbumFixture(t, true, 2)
	_, err := f.service.CheckAlbums(t.Context(), f.now.Add(2*time.Minute))
	require.NoError(t, err)
	confirmed := f.confirmations(t)
	require.Len(t, confirmed, 1)
	original := confirmed[0]
	source, _, err := f.db.ConnectionWithCredential(t.Context(), original.ConnectionID)
	require.NoError(t, err)
	payload := []byte(`{"eventType":"Rename","renamedTrackFiles":[{"previousPath":"/Music/Artist/Album/01.flac","path":"/Music/Artist/Album/01 - New.flac"}]}`)
	require.NoError(t, f.db.SaveLidarrWebhook(t.Context(), source, store.ArrEvent{Type: "Rename", Date: f.now.Add(3 * time.Minute), Payload: payload}, []string{"/Music/Artist/Album"}))
	f.now = f.now.Add(time.Hour)
	require.NoError(t, f.service.Dispatch(t.Context(), f.now))
	_, err = f.service.CheckAlbums(t.Context(), f.now.Add(2*time.Minute))
	require.NoError(t, err)
	require.Len(t, f.plex.seen(), 4, "two refreshes plus only two album reads for the single import")
	require.EqualValues(t, 1, f.lidarr.Load())
	require.Equal(t, confirmed, f.confirmations(t))
}

func TestMultiDiscChecksOwedTogetherShareOneScope(t *testing.T) {
	f := newAlbumFixture(t, true, 2)
	existing := albumCheck(t, f)
	source, _, err := f.db.ConnectionWithCredential(t.Context(), existing.ConnectionID)
	require.NoError(t, err)
	one, _, err := f.db.ConnectionWithCredential(t.Context(), existing.ServerID)
	require.NoError(t, err)
	remote := httptest.NewServer(f.plex)
	t.Cleanup(remote.Close)
	two, err := f.db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Refreshes: true}, Kind: "plex", URL: remote.URL, Libraries: one.Libraries, SelectedLibraries: one.SelectedLibraries}, "token")
	require.NoError(t, err)
	folders := []string{"/Music/Artist/Album/CD1", "/Music/Artist/Album/CD2"}
	payload := []byte(`{"eventType":"Download","artist":{"name":"Artist"},"album":{"mbId":"` + importedGroup + `","title":"Album"},"trackFiles":[{"path":"/Music/Artist/Album/CD1/01.flac"},{"path":"/Music/Artist/Album/CD2/02.flac"}]}`)
	require.NoError(t, f.db.SaveLidarrWebhook(t.Context(), source, store.ArrEvent{Type: "Download", Date: f.now.Add(time.Minute), Payload: payload}, folders))
	// Both folders are refreshed on both servers. Their HTTP responses finish
	// in opposite orders, leaving a different folder as each server's last one.
	for _, folder := range folders {
		require.NoError(t, f.db.RecordAlbumRefreshSent(t.Context(), one, folder, f.now.Add(2*time.Minute), f.now.Add(4*time.Minute)))
	}
	for i := len(folders) - 1; i >= 0; i-- {
		require.NoError(t, f.db.RecordAlbumRefreshSent(t.Context(), two, folders[i], f.now.Add(2*time.Minute), f.now.Add(4*time.Minute)))
	}
	_, err = f.service.CheckAlbums(t.Context(), f.now.Add(5*time.Minute))
	require.NoError(t, err)
	require.Len(t, f.confirmations(t), 2)
	require.EqualValues(t, 1, f.lidarr.Load(), "the folder finishing last must not turn one import into different scope identities")
}

func TestAlbumReadableUnresolvedResponsesMoveToDaily(t *testing.T) {
	for _, answer := range []string{"identity", "tracks", "budget", "unauthorized"} {
		t.Run(answer, func(t *testing.T) {
			f := newAlbumFixture(t, true, 2, store.WithLocation(time.UTC))
			service := reviewService(t, f, reviewTransport(func(r *http.Request) (*http.Response, error) {
				if strings.HasSuffix(r.URL.Path, "/refresh") || strings.HasPrefix(r.URL.Path, "/api/") {
					return http.DefaultTransport.RoundTrip(r)
				}
				body := `{"MediaContainer":{"size":1,"Metadata":[{"ratingKey":"album","type":"album","title":"Album","parentTitle":"Artist","guid":"mbid://99999999-9999-9999-9999-999999999999"}]}}`
				if answer == "tracks" && strings.HasSuffix(r.URL.Path, "/all") {
					return http.DefaultTransport.RoundTrip(r)
				}
				if answer == "tracks" {
					body = `{"MediaContainer":{"size":1,"Metadata":[{"ratingKey":"t","type":"track"}]}}`
				}
				if answer == "budget" {
					body = `{"MediaContainer":{"size":1,"offset":0,"totalSize":501,"Metadata":[{"ratingKey":"album","type":"album","title":"Album","parentTitle":"Artist"}]}}`
				}
				status := http.StatusOK
				if answer == "unauthorized" {
					status = http.StatusUnauthorized
				}
				return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body)), Header: http.Header{}, Request: r}, nil
			}))
			at := f.now.Add(2 * time.Minute)
			for pass := range 3 {
				next, _ := service.CheckAlbums(t.Context(), at)
				checks, err := f.db.AlbumChecks(t.Context())
				require.NoError(t, err)
				if pass < 2 {
					require.Len(t, checks, 1)
					require.Equal(t, pass+1, checks[0].Reads)
					at = next
				} else {
					require.Len(t, checks, 1, "readable unresolved answers stay owed on daily cadence")
					require.Equal(t, 3, checks[0].Reads)
					require.Equal(t, 5, next.Hour())
					require.True(t, next.After(at))
				}
			}
			require.Empty(t, f.confirmations(t))
		})
	}
}

func TestAlbumWithoutWebhookTitleUsesLidarrTitle(t *testing.T) {
	f := newAlbumFixture(t, true, 2)
	old := albumCheck(t, f)
	source, _, err := f.db.ConnectionWithCredential(t.Context(), old.ConnectionID)
	require.NoError(t, err)
	payload := []byte(`{"album":{"mbId":"` + importedGroup + `"},"artist":{"name":"Artist"}}`)
	require.NoError(t, f.db.SaveLidarrWebhook(t.Context(), source, store.ArrEvent{Type: "Download", Date: f.now.Add(time.Minute), Payload: payload}, []string{old.Folder}))
	server, _, err := f.db.ConnectionWithCredential(t.Context(), old.ServerID)
	require.NoError(t, err)
	require.NoError(t, f.db.RecordAlbumRefreshSent(t.Context(), server, old.Folder, f.now.Add(2*time.Minute), f.now.Add(4*time.Minute)))
	checks, err := f.db.AlbumChecks(t.Context())
	require.NoError(t, err)
	require.Len(t, checks, 1)
	require.Empty(t, checks[0].Title)
	_, err = f.service.CheckAlbums(t.Context(), f.now.Add(4*time.Minute))
	require.NoError(t, err)
	rows := f.confirmations(t)
	require.Len(t, rows, 1)
	require.Equal(t, "Album", rows[0].Title)
	for _, address := range f.plex.seen() {
		if strings.Contains(address, "/all?") {
			require.Contains(t, address, "title=Album")
		}
	}
}

func TestAlbumRecoversLegacyLibraryType(t *testing.T) {
	for _, recovered := range []string{"artist", "movie", ""} {
		t.Run(recovered, func(t *testing.T) {
			f := newAlbumFixture(t, true, 2)
			check := albumCheck(t, f)
			server, _, err := f.db.ConnectionWithCredential(t.Context(), check.ServerID)
			require.NoError(t, err)
			server.Libraries[0].Type = ""
			metadataReads, reads := 0, 0
			reader := requests.NewMusicLookup(f.db, zerolog.Nop(), reviewTransport(func(r *http.Request) (*http.Response, error) {
				reads++
				if r.URL.Path == "/library/sections" {
					metadataReads++
					body := `{"MediaContainer":{"Directory":[{"key":"music","title":"Music","type":"` + recovered + `","Location":[{"path":"/Music"}]}]}}`
					return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body)), Header: http.Header{}, Request: r}, nil
				}
				return http.DefaultTransport.RoundTrip(r)
			}), time.Now)
			_, complete, _, err := reader.AlbumTracks(t.Context(), server, "token", check, store.AlbumScope{Tracks: 2, ReleaseIDs: []string{"44444444-4444-4444-4444-444444444444"}})
			require.Equal(t, 1, metadataReads)
			if recovered == "artist" {
				require.NoError(t, err)
				require.True(t, complete)
				require.Equal(t, 3, reads)
			} else {
				require.Error(t, err)
				require.False(t, complete)
				require.Equal(t, 1, reads)
			}
			require.Empty(t, server.Libraries[0].Type, "recovery must not mutate saved metadata")
		})
	}
}

type failingAlbumBody struct{}

func (failingAlbumBody) Read([]byte) (int, error) { return 0, io.ErrUnexpectedEOF }
func (failingAlbumBody) Close() error             { return nil }

func TestAlbumTransportFailuresDoNotConsumeReads(t *testing.T) {
	for _, endpoint := range []string{"/api/v1/album", "/library/sections/music/all", "/library/metadata/album/children"} {
		for _, failure := range []string{"transport", "body", "500"} {
			t.Run(endpoint+"/"+failure, func(t *testing.T) {
				f := newAlbumFixture(t, true, 2)
				failed := false
				service := reviewService(t, f, reviewTransport(func(r *http.Request) (*http.Response, error) {
					if r.URL.Path == endpoint && !failed {
						failed = true
						if failure == "transport" {
							return nil, io.ErrUnexpectedEOF
						}
						response := &http.Response{StatusCode: 500, Body: http.NoBody, Header: http.Header{}, Request: r}
						if failure == "body" {
							response.StatusCode = 200
							response.Body = failingAlbumBody{}
						}
						return response, nil
					}
					return http.DefaultTransport.RoundTrip(r)
				}))
				next, err := service.CheckAlbums(t.Context(), f.now.Add(2*time.Minute))
				require.Error(t, err)
				checks, err := f.db.AlbumChecks(t.Context())
				require.NoError(t, err)
				require.Len(t, checks, 1)
				require.Zero(t, checks[0].Reads)
				_, err = service.CheckAlbums(t.Context(), next)
				require.NoError(t, err)
				require.Len(t, f.confirmations(t), 1)
			})
		}
	}
}

func TestAlbumKnownCoveringTypeSkipsDiscovery(t *testing.T) {
	f := newAlbumFixture(t, true, 2)
	check := albumCheck(t, f)
	server, _, err := f.db.ConnectionWithCredential(t.Context(), check.ServerID)
	require.NoError(t, err)
	server.Libraries = append(server.Libraries, store.Library{ID: "other", Paths: []string{"/Other"}})
	server.SelectedLibraries = append(server.SelectedLibraries, "other")
	reads := 0
	reader := requests.NewMusicLookup(f.db, zerolog.Nop(), reviewTransport(func(r *http.Request) (*http.Response, error) {
		reads++
		require.NotEqual(t, "/library/sections", r.URL.Path, "only the covering library's missing type permits discovery")
		return http.DefaultTransport.RoundTrip(r)
	}), time.Now)
	_, complete, _, err := reader.AlbumTracks(t.Context(), server, "token", check, store.AlbumScope{Tracks: 2, ReleaseIDs: []string{"44444444-4444-4444-4444-444444444444"}})
	require.NoError(t, err)
	require.True(t, complete)
	require.Equal(t, 2, reads)
}
