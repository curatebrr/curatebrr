// SPDX-License-Identifier: GPL-2.0-or-later

package api_test

import (
	"encoding/json/v2"
	"net/http"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/plex"
	"github.com/curatebrr/curatebrr/internal/silo"
	"github.com/curatebrr/curatebrr/internal/store"
)

func TestTitleLibraryIdentity(t *testing.T) {
	for _, kind := range []string{"silo", "plex"} {
		for _, series := range []bool{false, true} {
			name, identity, libraryType := "movie", "tmdb:969681", "movie"
			if series {
				name, identity, libraryType = "series", "tvdb:1234", "show"
			}
			t.Run(kind+"/"+name, func(t *testing.T) {
				transport := requestTransport(func(r *http.Request) (*http.Response, error) {
					require.Equal(t, http.MethodGet, r.Method)
					switch r.URL.Path {
					case "/api/v2/catalog":
						require.Equal(t, "chosen", r.URL.Query().Get("library_id"))
						id := "movie-tmdb-969681"
						if series {
							id = "episode-one"
						}
						return radarrResponse(200, `{"items":[{"content_id":"`+id+`"}],"page":{"has_more":false}}`), nil
					case "/api/v2/catalog/items/movie-tmdb-969681":
						return radarrResponse(200, `{"content_id":"movie-tmdb-969681","type":"movie","tmdb_id":"969681","versions":[{"file_path":"/media/library/held.mkv","file_size":42}]}`), nil
					case "/api/v2/catalog/items/episode-one":
						return radarrResponse(200, `{"content_id":"episode-one","type":"episode","series_id":"series-tvdb-1234","tvdb_id":"9999","versions":[{"file_path":"/media/library/held.mkv","file_size":42}]}`), nil
					case "/api/v2/catalog/items/series-tvdb-1234":
						return radarrResponse(200, `{"content_id":"series-tvdb-1234","type":"series","tmdb_id":"77","tvdb_id":"1234","versions":[]}`), nil
					case "/library/sections/chosen/all":
						guid := "tmdb://969681"
						if series && r.URL.Query().Get("type") == "4" {
							return radarrResponse(200, `{"MediaContainer":{"size":1,"Metadata":[{"ratingKey":"ep-key","grandparentRatingKey":"show-key","Media":[{"Part":[{"file":"/media/library/held.mkv","size":42}]}]}]}}`), nil
						}
						if series {
							guid = "tvdb://1234"
						}
						return radarrResponse(200, `{"MediaContainer":{"size":1,"Metadata":[{"ratingKey":"live-key","guid":"plex://movie/internal-id","Guid":[{"id":"`+guid+`"}],"Media":[{"Part":[{"file":"/media/library/held.mkv","size":42}]}]}]}}`), nil
					case "/library/metadata/show-key":
						return radarrResponse(200, `{"MediaContainer":{"size":1,"Metadata":[{"ratingKey":"show-key","Guid":[{"id":"tvdb://1234"}]}]}}`), nil
					case "/identity":
						return radarrResponse(200, `{"MediaContainer":{"machineIdentifier":"fixture-machine"}}`), nil
					default:
						t.Fatalf("unexpected upstream request: %s", r.URL)
						return nil, nil
					}
				})
				f := newMovieAPI(t, transport)
				source := f.connection
				if series {
					var err error
					source, err = f.db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Requests: true, Refreshes: true}, Kind: "sonarr", Name: "TV", URL: "http://sonarr.invalid"}, "secret")
					require.NoError(t, err)
				}
				if kind == "silo" {
					libraryType = "movies"
					if series {
						libraryType = "series"
					}
				}
				server, err := f.db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Requests: true, Refreshes: true}, Kind: kind, Name: kind, URL: "http://" + kind + ".invalid", Libraries: []store.Library{{ID: "chosen", Type: libraryType, Paths: []string{"/media"}}}, SelectedLibraries: []string{"chosen"}}, "secret")
				require.NoError(t, err)
				title := store.ArrTitle{ID: 31, Key: "/media/arr/title", Path: "/media/arr/title", ExternalID: identity, Files: []store.ArrFile{{Path: "/media/arr/title/different.mkv", Size: 99}}}
				require.NoError(t, f.db.SaveArrPoll(t.Context(), source, time.Now(), nil, []store.ArrTitle{title}, true))
				var files []store.LibraryFile
				if kind == "silo" {
					client, err := silo.New(server, "secret", time.Second, zerolog.Nop(), transport)
					require.NoError(t, err)
					seen, err := client.LibraryFiles(t.Context())
					require.NoError(t, err)
					for _, file := range seen {
						files = append(files, store.LibraryFile{LibraryID: file.LibraryID, Identities: file.Identities, Series: file.Series, Path: file.Path, Size: file.Size, ServerTitleID: file.TitleID})
					}
				} else {
					client, err := plex.New(server, "secret", time.Second, zerolog.Nop(), transport)
					require.NoError(t, err)
					seen, _, err := client.LibraryFiles(t.Context())
					require.NoError(t, err)
					for _, file := range seen {
						files = append(files, store.LibraryFile{LibraryID: file.LibraryID, Identities: file.Identities, Series: file.Series, Path: file.Path, Size: file.Size})
					}
				}
				require.NoError(t, f.db.SaveLibraryCompare(t.Context(), server, []store.CompareSource{{Connection: source, Titles: []store.ArrTitle{title}, Before: []store.ArrTitle{title}}}, files, nil, true, time.Now(), "2026-11-28", nil, ""))
				w := f.call("GET", "/api/requests/title?connectionId="+source.ID+"&identity="+identity, nil, true)
				require.Equal(t, 200, w.Code, w.Body.String())
				var status struct {
					ArrStatus    string `json:"arrStatus"`
					MediaServers []struct {
						Status    string `json:"status"`
						Kind      string `json:"kind"`
						NativeURL string `json:"nativeUrl"`
					} `json:"mediaServers"`
				}
				require.NoError(t, json.Unmarshal(w.Body.Bytes(), &status))
				require.Equal(t, "imported", status.ArrStatus)
				require.Len(t, status.MediaServers, 1, "an exact identity match must not depend on arr paths or confirmation receipts: %s", w.Body.String())
				require.Equal(t, "present", status.MediaServers[0].Status)
				require.Equal(t, kind, status.MediaServers[0].Kind)
				require.NotEmpty(t, status.MediaServers[0].NativeURL)
				require.NotContains(t, w.Body.String(), "secret")
			})
		}
	}
}

func TestTitleLibraryIdentityKeepsUnknownHonest(t *testing.T) {
	for _, row := range []struct {
		name                                  string
		identities                            []string
		series, stale, unselected, noSnapshot bool
		want                                  string
	}{
		{name: "no catalog snapshot", noSnapshot: true, want: "unknown"},
		{name: "empty identity is not absence", want: "unknown"},
		{name: "different identity", identities: []string{"tmdb:999"}, want: "unknown"},
		{name: "TV identity cannot match a movie", identities: []string{"tmdb:969681"}, series: true, want: "unknown"},
		{name: "stale connection snapshot", identities: []string{"tmdb:969681"}, stale: true, want: "unknown"},
		{name: "unselected library", identities: []string{"tmdb:969681"}, unselected: true, want: "unknown"},
		{name: "identity does not need an arr poll or a working native link", identities: []string{"tmdb:969681"}, want: "present"},
	} {
		t.Run(row.name, func(t *testing.T) {
			reads := 0
			f := newMovieAPI(t, requestTransport(func(r *http.Request) (*http.Response, error) {
				reads++
				require.Equal(t, http.MethodGet, r.Method)
				return radarrResponse(503, `{}`), nil
			}))
			server, err := f.db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Requests: true, Refreshes: true}, Kind: "silo", Name: "Silo", URL: "http://silo.invalid", Libraries: []store.Library{{ID: "chosen", Type: "movies", Paths: []string{"/media"}}, {ID: "other", Type: "movies", Paths: []string{"/other"}}}, SelectedLibraries: []string{"chosen"}}, "secret")
			require.NoError(t, err)
			library := "chosen"
			if row.unselected {
				library = "other"
			}
			if !row.noSnapshot {
				files := []store.LibraryFile{{LibraryID: library, Path: "/media/held.mkv", Size: 42, Identities: row.identities, Series: row.series}}
				require.NoError(t, f.db.SaveLibraryCompare(t.Context(), server, nil, files, nil, true, time.Now(), "2026-11-28", nil, ""))
			}
			if row.stale {
				server.URL = "http://replacement.invalid"
				_, err = f.db.UpdateConnection(t.Context(), server, nil)
				require.NoError(t, err)
			}
			w := f.call("GET", "/api/requests/title?connectionId="+f.connection.ID+"&identity=tmdb:969681", nil, true)
			require.Equal(t, 200, w.Code, w.Body.String())
			var result struct {
				MediaServers []struct {
					Status    string `json:"status"`
					Reason    string `json:"reason"`
					NativeURL string `json:"nativeUrl"`
				} `json:"mediaServers"`
			}
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &result))
			require.Len(t, result.MediaServers, 1)
			require.Equal(t, row.want, result.MediaServers[0].Status)
			require.Empty(t, result.MediaServers[0].NativeURL)
			if row.want == "unknown" {
				require.NotEmpty(t, result.MediaServers[0].Reason)
				require.Zero(t, reads)
			} else {
				require.Positive(t, reads)
			}
		})
	}
}

func TestTitleIdentityDoesNotReplaceCurrentFileAgreement(t *testing.T) {
	for _, sameFile := range []bool{false, true} {
		name, want := "different file", "imported"
		if sameFile {
			name, want = "same file", "confirmed"
		}
		t.Run(name, func(t *testing.T) {
			f := newMovieAPI(t, requestTransport(func(*http.Request) (*http.Response, error) { return radarrResponse(503, `{}`), nil }))
			owner, err := f.db.OwnerID(t.Context())
			require.NoError(t, err)
			rec, _, err := f.db.BeginMovieRequest(t.Context(), store.MovieRequest{OwnerID: owner, ConnectionID: f.connection.ID, ArrGeneration: f.connection.ArrGeneration, TMDBID: 969681})
			require.NoError(t, err)
			rec.Movie = []byte(`{"id":31,"tmdbId":969681,"title":"Held movie"}`)
			rec.State = "accepted"
			rec, err = f.db.SaveMovieRequest(t.Context(), rec)
			require.NoError(t, err)
			title := store.ArrTitle{ID: 31, Key: "/media/Title", Path: "/media/Title", ExternalID: "tmdb:969681", Files: []store.ArrFile{{Path: "/media/Title/current.mkv", Size: 42}}}
			require.NoError(t, f.db.SaveArrPoll(t.Context(), f.connection, time.Now(), nil, []store.ArrTitle{title}, true))
			server, err := f.db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Requests: true, Refreshes: true}, Kind: "silo", Name: "Silo", URL: "http://silo.invalid", Libraries: []store.Library{{ID: "chosen", Type: "movies", Paths: []string{"/media"}}}, SelectedLibraries: []string{"chosen"}}, "secret")
			require.NoError(t, err)
			filePath := "/media/Library/other.mkv"
			if sameFile {
				filePath = title.Files[0].Path
			}
			files := []store.LibraryFile{{LibraryID: "chosen", Path: filePath, Size: 42, Identities: []string{"tmdb:969681"}}}
			var observations []store.RefreshConfirmation
			if !sameFile {
				observations = []store.RefreshConfirmation{{Origin: "compare", ServerID: server.ID, ServerRevision: server.Revision, ConnectionID: f.connection.ID, SourceKind: "radarr", TitleID: title.ID, Title: title, Folder: title.Path, LibraryID: "chosen", TargetRevision: "compare", State: store.ConfirmationMismatch}}
			}
			require.NoError(t, f.db.SaveLibraryCompare(t.Context(), server, []store.CompareSource{{Connection: f.connection, Titles: []store.ArrTitle{title}, Before: []store.ArrTitle{title}}}, files, observations, true, time.Now(), "2026-11-28", nil, ""))
			w := f.call("GET", "/api/requests/"+rec.ID, nil, true)
			require.Equal(t, 200, w.Code, w.Body.String())
			var result struct {
				ProgressStatus string `json:"progressStatus"`
				MediaServers   []struct {
					Status    string `json:"status"`
					InLibrary bool   `json:"inLibrary"`
				} `json:"mediaServers"`
			}
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &result))
			require.Equal(t, want, result.ProgressStatus)
			require.Len(t, result.MediaServers, 1)
			require.True(t, result.MediaServers[0].InLibrary)
			if !sameFile {
				require.Equal(t, "mismatch", result.MediaServers[0].Status)
			}
		})
	}
}
