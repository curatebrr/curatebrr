// SPDX-License-Identifier: GPL-2.0-or-later

package api_test

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
)

func TestListSavedRequests(t *testing.T) {
	for _, row := range []struct {
		name, unreadableKind                                   string
		populated, restart, touch, managedMusic, replacedMusic bool
		catalogFailure                                         string
	}{
		{name: "empty list"},
		{name: "catalog load failure returns server error", populated: true, catalogFailure: "connections"},
		{name: "server file-list failure returns server error", populated: true, catalogFailure: "files"},
		{name: "unreadable movie is skipped", populated: true, unreadableKind: "movie"},
		{name: "unreadable series is skipped", populated: true, unreadableKind: "series"},
		{name: "unreadable artist is skipped", populated: true, unreadableKind: "artist"},
		{name: "unreadable release is skipped", populated: true, unreadableKind: "release"},
		{name: "all kinds newest first with owner scoping", populated: true},
		{name: "saved requests survive restart", populated: true, restart: true},
		{name: "updates do not reorder creation", populated: true, touch: true},
		{name: "music saved links use original connection", populated: true, managedMusic: true},
		{name: "replaced music connection has no links", populated: true, managedMusic: true, replacedMusic: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newMovieAPI(t, requestTransport(func(r *http.Request) (*http.Response, error) {
				t.Fatalf("list must not poll upstream: %s", r.URL.Path)
				return nil, nil
			}))
			owner, err := f.db.OwnerID(t.Context())
			require.NoError(t, err)
			seed, err := sql.Open("sqlite", f.path)
			require.NoError(t, err)
			_, err = seed.ExecContext(t.Context(), `INSERT INTO users (id,username,password_hash,role,created_at) VALUES ('another-owner','other','unused','user',CURRENT_TIMESTAMP)`)
			require.NoError(t, err)
			require.NoError(t, seed.Close())
			musicConnection := store.Connection{ID: "saved-lidarr"}
			if row.managedMusic {
				musicConnection, err = f.db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Requests: true}, Kind: "lidarr", Name: "Music", URL: "http://user:pass@lidarr.invalid/base?token=secret#private"}, "secret") //nolint:gosec // Deliberate URL credentials verify that saved music links omit private URL components.
				require.NoError(t, err)
			}
			ids := []string{}
			if row.populated {
				for _, who := range []string{owner, "another-owner"} {
					movie, _, err := f.db.BeginMovieRequest(t.Context(), store.MovieRequest{OwnerID: who, ConnectionID: f.connection.ID, ArrGeneration: f.connection.ArrGeneration, TMDBID: 329865})
					require.NoError(t, err)
					movie.Movie = json.RawMessage(`{"id":31,"tmdbId":329865,"title":"Arrival","titleSlug":"arrival-329865","images":[{"coverType":"poster","remoteUrl":"https://images.invalid/movie.jpg"}]}`)
					movie.State = "accepted"
					movie, err = f.db.SaveMovieRequest(t.Context(), movie)
					require.NoError(t, err)
					series, err := f.db.BeginSeriesRequest(t.Context(), store.SeriesRequest{OwnerID: who, ConnectionID: "saved-sonarr", TVDBID: 1234})
					require.NoError(t, err)
					series.Series = json.RawMessage(`{"id":32,"tvdbId":1234,"title":"Example TV"}`)
					series.State = "failed"
					series, err = f.db.SaveSeriesRequest(t.Context(), series)
					require.NoError(t, err)
					for _, release := range []string{"", musicReleaseID} {
						music, err := f.db.BeginMusicRequest(t.Context(), store.MusicRequest{OwnerID: who, ConnectionID: musicConnection.ID, ArrGeneration: musicConnection.ArrGeneration, ArtistMbid: musicArtistID, ReleaseGroupID: release})
						require.NoError(t, err)
						music.Artist = json.RawMessage(`{"foreignArtistId":"` + musicArtistID + `","artistName":"Example artist","images":[{"coverType":"poster","remoteUrl":"https://images.invalid/artist.jpg"}]}`)
						music.Album = json.RawMessage(`{"foreignAlbumId":"` + musicReleaseID + `","title":"Example release","images":[{"coverType":"cover","remoteUrl":"https://images.invalid/release.jpg"}]}`)
						if row.managedMusic {
							var artist, album map[string]any
							require.NoError(t, json.Unmarshal(music.Artist, &artist))
							require.NoError(t, json.Unmarshal(music.Album, &album))
							artist["id"], album["id"] = 7, 42
							music.Artist, err = json.Marshal(artist)
							require.NoError(t, err)
							music.Album, err = json.Marshal(album)
							require.NoError(t, err)
						}
						music, err = f.db.SaveMusicRequest(t.Context(), music)
						require.NoError(t, err)
						if who == owner {
							ids = append(ids, music.ID)
						}
					}
					if who == owner {
						ids = append([]string{movie.ID, series.ID}, ids...)
					}
				}
			}
			if row.touch {
				rec, err := f.db.MovieRequest(t.Context(), ids[0], owner)
				require.NoError(t, err)
				rec.State = "failed"
				_, err = f.db.SaveMovieRequest(t.Context(), rec)
				require.NoError(t, err)
			}
			if row.replacedMusic {
				musicConnection.URL = "http://replacement.invalid"
				_, err = f.db.UpdateConnection(t.Context(), musicConnection, nil)
				require.NoError(t, err)
			}
			if row.restart {
				f.restart()
			}
			kinds := []string{"release", "artist", "series", "movie"}
			titles := []string{"Example release", "Example artist", "Example TV", "Arrival"}
			if row.unreadableKind != "" {
				i := slices.Index(kinds, row.unreadableKind)
				j := len(ids) - 1 - i
				unreadableID := ids[j]
				query := `UPDATE music_requests SET artist='"unreadable"' WHERE id=?`
				switch row.unreadableKind {
				case "movie":
					query = `UPDATE requests SET movie='"unreadable"' WHERE id=?`
				case "series":
					query = `UPDATE series_requests SET series='"unreadable"' WHERE id=?`
				case "release":
					query = `UPDATE music_requests SET album='"unreadable"' WHERE id=?`
				}
				seed, err := sql.Open("sqlite", f.path)
				require.NoError(t, err)
				_, err = seed.ExecContext(t.Context(), query, unreadableID)
				require.NoError(t, err)
				require.NoError(t, seed.Close())
				ids = slices.Delete(ids, j, j+1)
				kinds = slices.Delete(kinds, i, i+1)
				titles = slices.Delete(titles, i, i+1)
			}
			if row.catalogFailure != "" {
				query := `UPDATE connections SET url=X'00' WHERE id=?`
				id := f.connection.ID
				if row.catalogFailure == "files" {
					server, err := f.db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Requests: true, Refreshes: true}, Kind: "silo", Name: "Movies", URL: "http://silo.invalid", SelectedLibraries: []string{"chosen"}, Libraries: []store.Library{{ID: "chosen", Paths: []string{"/media"}}}}, "secret")
					require.NoError(t, err)
					files := []store.LibraryFile{{LibraryID: "chosen", Path: "/media/Arrival/movie.mkv", Size: 42}}
					title := store.ArrTitle{ID: 31, ExternalID: "tmdb:329865", Files: []store.ArrFile{{Path: files[0].Path, Size: 42}}}
					require.NoError(t, f.db.SaveArrPoll(t.Context(), f.connection, time.Now(), nil, []store.ArrTitle{title}, true))
					require.NoError(t, f.db.SaveLibraryCompare(t.Context(), server, []store.CompareSource{{Connection: f.connection, Titles: []store.ArrTitle{title}, Before: []store.ArrTitle{title}}}, files, nil, true, time.Now(), "2026-11-15", nil, ""))
					query, id = `UPDATE library_files SET observed_at='unreadable' WHERE server_id=?`, server.ID
				}
				seed, err := sql.Open("sqlite", f.path)
				require.NoError(t, err)
				_, err = seed.ExecContext(t.Context(), query, id)
				require.NoError(t, err)
				require.NoError(t, seed.Close())
			}
			w := f.call("GET", "/api/requests", nil, true)
			if row.catalogFailure != "" {
				require.Equal(t, 500, w.Code, w.Body.String())
				return
			}
			require.Equal(t, 200, w.Code, w.Body.String())
			var records []map[string]any
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &records))
			require.NotNil(t, records)
			require.Len(t, records, len(ids))
			for i, record := range records {
				require.Equal(t, ids[len(ids)-1-i], record["id"])
				require.Equal(t, owner, record["ownerId"])
				require.Equal(t, kinds[i], record["kind"])
				require.Equal(t, titles[i], record["title"])
				if kinds[i] != "series" {
					require.Equal(t, "https://images.invalid/"+kinds[i]+".jpg", record["posterUrl"])
				}
				if row.managedMusic && (kinds[i] == "artist" || kinds[i] == "release") {
					if row.replacedMusic {
						require.NotContains(t, record, "arrUrl")
					} else {
						path, identity := "artist", musicArtistID
						if kinds[i] == "release" {
							path, identity = "album", musicReleaseID
						}
						require.Equal(t, "http://lidarr.invalid/base/"+path+"/"+identity, record["arrUrl"])
					}
					require.NotContains(t, w.Body.String(), "secret")
					require.NotContains(t, w.Body.String(), "user:pass")
					continue
				}
				detail := f.call("GET", "/api/requests/"+record["id"].(string), nil, true)
				require.Equal(t, 200, detail.Code, detail.Body.String())
				var saved map[string]any
				require.NoError(t, json.Unmarshal(detail.Body.Bytes(), &saved))
				// Music detail retains its existing live library evidence; list is saved data only.
				delete(saved, "libraryStatus")
				require.Equal(t, saved, record)
			}
		})
	}
}

func TestReadLookupMetadata(t *testing.T) {
	for _, row := range []struct {
		name, kind, body, poster, managed string
		statistics, multiple              bool
	}{
		{name: "movie remote poster", kind: "radarr", body: `[{"tmdbId":1,"images":[{"coverType":"fanart","remoteUrl":"https://images.invalid/fan.jpg"},{"coverType":"poster","url":"/local.jpg","remoteUrl":"https://user:pass@images.invalid/poster.jpg?apikey=secret#fragment"}]}]`, poster: "https://images.invalid/poster.jpg"}, //nolint:gosec // Deliberate URL credentials verify that lookup posters omit private URL components.
		{name: "movie local image is not remote poster", kind: "radarr", body: `[{"tmdbId":1,"images":[{"coverType":"poster","url":"/local.jpg"}]}]`},
		{name: "series managed season statistics", kind: "sonarr", body: `[{"id":31,"tvdbId":1234,"images":[{"coverType":"poster","remoteUrl":"https://images.invalid/tv.jpg"}],"seasons":[{"seasonNumber":0,"monitored":false},{"seasonNumber":1,"monitored":true}]}]`, managed: `{"id":31,"tvdbId":1234,"seasons":[{"seasonNumber":0,"monitored":false,"statistics":{"episodeFileCount":0,"episodeCount":2}},{"seasonNumber":1,"monitored":true,"statistics":{"episodeFileCount":8,"episodeCount":10}}]}`, poster: "https://images.invalid/tv.jpg", statistics: true},
		{name: "several managed hits share one availability read", kind: "sonarr", body: `[{"id":31,"tvdbId":1234},{"id":32,"tvdbId":5678},{"tvdbId":9012,"seasons":[{"seasonNumber":1}]}]`, managed: `[{"id":32,"tvdbId":5678,"seasons":[{"seasonNumber":1,"statistics":{"episodeFileCount":3,"episodeCount":5}}]},{"id":31,"tvdbId":1234,"seasons":[{"seasonNumber":1,"statistics":{"episodeFileCount":8,"episodeCount":10}}]}]`, multiple: true},
		{name: "series absent has no availability", kind: "sonarr", body: `[{"tvdbId":1234,"seasons":[{"seasonNumber":1,"monitored":false}]}]`},
		{name: "series absent discards lookup statistics", kind: "sonarr", body: `[{"tvdbId":1234,"seasons":[{"seasonNumber":1,"statistics":{"episodeFileCount":0,"episodeCount":10}}]}]`},
		{name: "series managed without statistics stays unknown", kind: "sonarr", body: `[{"id":31,"tvdbId":1234,"seasons":[{"seasonNumber":1,"monitored":true}]}]`, managed: `{"id":31,"tvdbId":1234,"seasons":[{"seasonNumber":1,"monitored":true}]}`},
		{name: "invalid poster scheme omitted", kind: "radarr", body: `[{"tmdbId":1,"images":[{"coverType":"poster","remoteUrl":"javascript:alert(1)"}]}]`},
	} {
		t.Run(row.name, func(t *testing.T) {
			calls := 0
			f := newMovieAPI(t, requestTransport(func(r *http.Request) (*http.Response, error) {
				calls++
				require.Equal(t, "GET", r.Method)
				if r.URL.Path == "/api/v3/series" || r.URL.Path == "/api/v3/series/31" {
					require.NotEmpty(t, row.managed)
					if row.multiple {
						require.Equal(t, "/api/v3/series", r.URL.Path)
					} else {
						require.Equal(t, "/api/v3/series/31", r.URL.Path)
					}
					return radarrResponse(200, row.managed), nil
				}
				require.Contains(t, r.URL.Path, "/lookup")
				return radarrResponse(200, row.body), nil
			}))
			c := f.connection
			if row.kind == "sonarr" {
				var err error
				c, err = f.db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Requests: true, Refreshes: true}, Kind: "sonarr", Name: "TV", URL: "http://sonarr.invalid"}, "sonarr-secret")
				require.NoError(t, err)
			}
			w := f.call("GET", "/api/requests/search?connectionId="+c.ID+"&term=example", nil, true)
			require.Equal(t, 200, w.Code, w.Body.String())
			wantCalls := 1
			if row.managed != "" {
				wantCalls = 2
			}
			var hits []map[string]any
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &hits))
			if row.multiple {
				require.Len(t, hits, 3)
				for i, want := range []int{8, 3} {
					season := hits[i]["seasons"].([]any)[0].(map[string]any)
					require.EqualValues(t, want, season["statistics"].(map[string]any)["episodeFileCount"])
				}
				require.NotContains(t, hits[2]["seasons"].([]any)[0].(map[string]any), "statistics")
				require.Equal(t, wantCalls, calls)
				return
			}
			require.Len(t, hits, 1)
			if row.poster != "" {
				require.Equal(t, row.poster, hits[0]["posterUrl"])
			} else {
				require.NotContains(t, hits[0], "posterUrl")
			}
			if row.kind == "sonarr" {
				seasons := hits[0]["seasons"].([]any)
				if row.statistics {
					require.EqualValues(t, 0, seasons[0].(map[string]any)["seasonNumber"])
					require.Equal(t, false, seasons[0].(map[string]any)["monitored"])
					require.Contains(t, seasons[0].(map[string]any), "statistics")
					require.EqualValues(t, 0, seasons[0].(map[string]any)["statistics"].(map[string]any)["episodeFileCount"])
					require.EqualValues(t, 8, seasons[1].(map[string]any)["statistics"].(map[string]any)["episodeFileCount"])
					require.EqualValues(t, 10, seasons[1].(map[string]any)["statistics"].(map[string]any)["episodeCount"])
				} else {
					for _, season := range seasons {
						require.NotContains(t, season.(map[string]any), "statistics")
					}
				}
			}
			require.Equal(t, wantCalls, calls)
			require.NotContains(t, w.Body.String(), "secret")
			require.NotContains(t, w.Body.String(), "user:pass")
		})
	}
}

func TestReadRequestLibraryEvidence(t *testing.T) {
	for _, row := range []struct {
		name, kind, arrStatus, serverStatus                                                                        string
		missing, removed, unknown, replaced, deleted, staleServer, unselected, catalog, wrongSize, nested, readded bool
		native, unavailable, noRequest, listFirst                                                                  bool
		empty                                                                                                      string
	}{
		{name: "managed movie without saved request", kind: "radarr", native: true, noRequest: true, arrStatus: "imported", serverStatus: "confirmed"},
		{name: "managed series without saved request", kind: "sonarr", native: true, noRequest: true, arrStatus: "imported", serverStatus: "confirmed"},
		{name: "movie list before detail never resolves links", kind: "radarr", native: true, listFirst: true, arrStatus: "imported", serverStatus: "confirmed"},
		{name: "movie native links resolve live without credentials", kind: "radarr", native: true, arrStatus: "imported", serverStatus: "confirmed"},
		{name: "series native links resolve live without credentials", kind: "sonarr", native: true, arrStatus: "imported", serverStatus: "confirmed"},
		{name: "unreachable native identity has no link", kind: "radarr", native: true, unavailable: true, arrStatus: "imported", serverStatus: "confirmed"},
		{name: "agreeing movie catalog without confirmation receipt", kind: "radarr", catalog: true, arrStatus: "imported", serverStatus: "matched"},
		{name: "agreeing TV catalog without confirmation receipt", kind: "sonarr", catalog: true, arrStatus: "imported", serverStatus: "matched"},
		{name: "movie library that lost its files is unknown", kind: "radarr", catalog: true, empty: "library", arrStatus: "imported", serverStatus: "unknown"},
		{name: "TV library that lost its files is unknown", kind: "sonarr", catalog: true, empty: "library", arrStatus: "imported", serverStatus: "unknown"},
		{name: "library that never had files proves nothing", kind: "radarr", catalog: true, empty: "always", arrStatus: "imported"},
		{name: "Silo catalog presence agrees despite size difference while Plex does not", kind: "radarr", catalog: true, wrongSize: true, arrStatus: "imported", serverStatus: "matched"},
		{name: "unselected nested catalog library", kind: "radarr", catalog: true, nested: true, arrStatus: "imported"},
		{name: "re-added movie prefers active incarnation", kind: "radarr", readded: true, arrStatus: "imported", serverStatus: "confirmed"},
		{name: "movie imported and confirmed", kind: "radarr", arrStatus: "imported", serverStatus: "confirmed"},
		{name: "movie missing with mismatch", kind: "radarr", missing: true, arrStatus: "missing", serverStatus: "mismatch"},
		{name: "removed movie omits arr link", kind: "radarr", removed: true, arrStatus: "removed", serverStatus: "deleted"},
		{name: "no library observation is omitted", kind: "radarr", unknown: true},
		{name: "replaced arr cannot lend evidence", kind: "radarr", replaced: true},
		{name: "deleted connection retains request", kind: "radarr", deleted: true},
		{name: "obsolete media server observation is omitted", kind: "radarr", staleServer: true, arrStatus: "imported"},
		{name: "unselected library evidence is omitted", kind: "radarr", unselected: true, arrStatus: "imported"},
	} {
		t.Run(row.name, func(t *testing.T) {
			var nativeReads atomic.Int32
			f := newMovieAPI(t, requestTransport(func(r *http.Request) (*http.Response, error) {
				if row.native {
					nativeReads.Add(1)
					if row.unavailable {
						return radarrResponse(503, `{}`), nil
					}
					switch r.URL.Path {
					case "/base/identity":
						return radarrResponse(200, `{"MediaContainer":{"machineIdentifier":"current-machine"}}`), nil
					case "/base/library/sections/chosen/all":
						guid := "tmdb://329865"
						if row.kind == "sonarr" {
							guid = "tvdb://1234"
						}
						require.Empty(t, r.URL.Query().Get("guid"))
						require.Equal(t, "1", r.URL.Query().Get("includeGuids"))
						wantType := "1"
						if row.kind == "sonarr" {
							wantType = "2"
						}
						require.Equal(t, wantType, r.URL.Query().Get("type"))
						return radarrResponse(200, `{"MediaContainer":{"size":2,"Metadata":[{"ratingKey":"wrong-key","Guid":[{"id":"tmdb://999"}]},{"ratingKey":"current-key","Guid":[{"id":"`+guid+`"}]}]}}`), nil
					case "/base/api/v2/catalog/items/movie-tmdb-329865":
						return radarrResponse(200, `{"content_id":"movie-tmdb-329865","type":"movie"}`), nil
					case "/base/api/v2/catalog/items/series-tvdb-1234":
						return radarrResponse(200, `{"content_id":"series-tvdb-1234","type":"series"}`), nil
					}
				}
				t.Fatalf("saved read must not poll: %s", r.URL.Path)
				return nil, nil
			}), "http://user:pass@radarr.invalid/base?apikey=secret#private")
			c := f.connection
			if row.kind == "sonarr" {
				var err error
				c, err = f.db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Requests: true, Refreshes: true}, Kind: "sonarr", Name: "TV", URL: "http://user:pass@sonarr.invalid/base?apikey=secret#private"}, "secret") //nolint:gosec // Deliberate URL credentials verify that arr links omit private URL components.
				require.NoError(t, err)
			}
			owner, err := f.db.OwnerID(t.Context())
			require.NoError(t, err)
			var id string
			switch {
			case row.noRequest:
				// The title is read by its arr identity instead of a saved request.
			case row.kind == "radarr":
				rec, _, err := f.db.BeginMovieRequest(t.Context(), store.MovieRequest{OwnerID: owner, ConnectionID: c.ID, ArrGeneration: c.ArrGeneration, TMDBID: 329865})
				require.NoError(t, err)
				rec.Movie = json.RawMessage(`{"id":31,"tmdbId":329865,"title":"Arrival","titleSlug":"arrival-329865","images":[{"coverType":"poster","remoteUrl":"https://images.invalid/movie.jpg"}]}`)
				rec.State = "accepted"
				rec, err = f.db.SaveMovieRequest(t.Context(), rec)
				require.NoError(t, err)
				id = rec.ID
			default:
				rec, err := f.db.BeginSeriesRequest(t.Context(), store.SeriesRequest{OwnerID: owner, ConnectionID: c.ID, ArrGeneration: c.ArrGeneration, TVDBID: 1234})
				require.NoError(t, err)
				rec.Series = json.RawMessage(`{"id":31,"tvdbId":1234,"title":"Example TV","titleSlug":"example-tv","posterUrl":"https://images.invalid/movie.jpg"}`)
				rec.State = "accepted"
				rec, err = f.db.SaveSeriesRequest(t.Context(), rec)
				require.NoError(t, err)
				id = rec.ID
			}
			external := "tmdb:329865"
			if row.kind == "sonarr" {
				external = "tvdb:1234"
			}
			title := store.ArrTitle{ID: 31, Key: "/media/Example", Path: "/media/Example", Name: "Example", ExternalID: external, Files: []store.ArrFile{{Path: "/media/Example/file.mkv", Size: 42}}}
			if row.missing || row.removed {
				title.Files = []store.ArrFile{}
			}
			title.Removed = row.removed
			titles := []store.ArrTitle{title}
			if !row.unknown {
				if row.readded {
					titles[0].Removed, titles[0].Files = true, []store.ArrFile{}
					title.ID = 32
					titles = append(titles, title)
				}
				require.NoError(t, f.db.SaveArrPoll(t.Context(), c, time.Now(), nil, titles, true))
			}
			for _, kind := range []string{"silo", "plex"} {
				server, err := f.db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Requests: true, Refreshes: true}, Kind: kind, Name: kind, URL: "https://user:pass@" + kind + ".invalid/base?token=secret#private", SelectedLibraries: []string{"chosen"}, Libraries: []store.Library{{ID: "chosen", Paths: []string{"/media"}}}}, "secret")
				require.NoError(t, err)
				if row.native {
					server.Libraries[0].Type = "movies"
					if kind == "plex" {
						server.Libraries[0].Type = "movie"
					}
					server, err = f.db.UpdateConnection(t.Context(), server, nil)
					require.NoError(t, err)
				}
				if row.nested {
					server.Libraries = append(server.Libraries, store.Library{ID: "nested", Paths: []string{"/media/Example"}})
					server, err = f.db.UpdateConnection(t.Context(), server, nil)
					require.NoError(t, err)
				}
				if !row.unknown {
					state := store.ConfirmationState(row.serverStatus)
					if state == "" {
						state = store.ConfirmationConfirmed
					}
					lib := "chosen"
					if row.unselected {
						lib = "other"
					}
					observation := store.RefreshConfirmation{Origin: "compare", ServerID: server.ID, ServerRevision: server.Revision, ConnectionID: c.ID, SourceKind: c.Kind, TitleID: title.ID, Title: title, Folder: title.Path, LibraryID: lib, TargetRevision: "compare", State: state}
					observations := []store.RefreshConfirmation{observation}
					var files []store.LibraryFile
					if row.catalog {
						observations = nil
						size := int64(42)
						if row.wrongSize {
							size = 24
						}
						files = []store.LibraryFile{{LibraryID: "chosen", Path: "/media/Example/file.mkv", Size: size}}
					}
					if row.empty == "always" {
						files = nil
					}
					source := store.CompareSource{Connection: c, Titles: titles, Before: titles}
					require.NoError(t, f.db.SaveLibraryCompare(t.Context(), server, []store.CompareSource{source}, files, observations, true, time.Now(), "2026-11-15", nil, ""))
					if row.empty == "library" {
						require.NoError(t, f.db.SaveLibraryCompare(t.Context(), server, []store.CompareSource{source}, nil, nil, false, time.Now(), "2026-11-15", nil, ""))
					}
				}
				if row.staleServer {
					server.URL = "https://new-" + kind + ".invalid"
					_, err = f.db.UpdateConnection(t.Context(), server, nil)
					require.NoError(t, err)
				}
			}
			if row.replaced {
				c.URL = "http://replacement.invalid"
				_, err = f.db.UpdateConnection(t.Context(), c, nil)
				require.NoError(t, err)
			}
			if row.deleted {
				require.NoError(t, f.db.DeleteConnection(t.Context(), c.ID))
			}
			if row.listFirst {
				list := f.call("GET", "/api/requests", nil, true)
				require.Equal(t, 200, list.Code, list.Body.String())
				require.Zero(t, nativeReads.Load(), "list must never resolve native links, including on a cold read")
				require.NotContains(t, list.Body.String(), "nativeUrl")
			}
			detailPath := "/api/requests/" + id
			if row.noRequest {
				slug := "arrival-329865"
				if row.kind == "sonarr" {
					slug = "example-tv"
				}
				detailPath = "/api/requests/title?connectionId=" + c.ID + "&identity=" + url.QueryEscape(external) + "&slug=" + slug
			}
			detail := f.call("GET", detailPath, nil, true)
			require.Equal(t, 200, detail.Code, detail.Body.String())
			var record map[string]any
			require.NoError(t, json.Unmarshal(detail.Body.Bytes(), &record))
			if !row.noRequest {
				require.Equal(t, "https://images.invalid/movie.jpg", record["posterUrl"])
				require.Equal(t, "accepted", record["state"])
			}
			if row.arrStatus != "" {
				require.Equal(t, row.arrStatus, record["arrStatus"])
			} else {
				require.NotContains(t, record, "arrStatus")
			}
			if row.deleted || row.replaced || row.removed {
				require.NotContains(t, record, "arrUrl")
			} else {
				want := "http://radarr.invalid/base/movie/arrival-329865"
				if row.kind == "sonarr" {
					want = "http://sonarr.invalid/base/series/example-tv"
				}
				require.Equal(t, want, record["arrUrl"])
			}
			if row.serverStatus != "" {
				require.Contains(t, record, "mediaServers")
				evidence := record["mediaServers"].([]any)
				if row.wrongSize {
					require.Len(t, evidence, 1)
					require.Equal(t, "silo", evidence[0].(map[string]any)["kind"])
				} else {
					require.Len(t, evidence, 2)
				}
				for _, entry := range evidence {
					server := entry.(map[string]any)
					require.Equal(t, row.serverStatus, server["status"])
					require.Equal(t, "https://"+server["kind"].(string)+".invalid/base", server["url"])
					if row.native && !row.unavailable {
						address, err := url.Parse(server["nativeUrl"].(string))
						require.NoError(t, err)
						require.Nil(t, address.User)
						require.Empty(t, address.RawQuery)
						if server["kind"] == "plex" {
							require.Equal(t, "/base/web/index.html", address.Path)
							require.Contains(t, address.Fragment, "!/server/current-machine/details?key=")
							require.Contains(t, address.Fragment, "current-key")
						} else {
							id := "movie-tmdb-329865"
							if row.kind == "sonarr" {
								id = "series-tvdb-1234"
							}
							require.Equal(t, "/base/item/"+id, address.Path)
							require.Empty(t, address.Fragment)
						}
					} else {
						require.NotContains(t, server, "nativeUrl")
					}
				}
			} else {
				require.NotContains(t, record, "mediaServers")
			}
			require.NotContains(t, detail.Body.String(), "secret")
			require.NotContains(t, detail.Body.String(), "user:pass")
			require.NotContains(t, detail.Body.String(), "private")
			afterDetail := nativeReads.Load()
			if row.noRequest {
				list := f.call("GET", "/api/requests", nil, true)
				require.Equal(t, 200, list.Code)
				require.JSONEq(t, "[]", list.Body.String())
				return
			}
			if evidence, ok := record["mediaServers"].([]any); ok {
				for _, entry := range evidence {
					delete(entry.(map[string]any), "nativeUrl")
				}
			}
			for range 2 {
				list := f.call("GET", "/api/requests", nil, true)
				require.Equal(t, 200, list.Code, list.Body.String())
				var records []map[string]any
				require.NoError(t, json.Unmarshal(list.Body.Bytes(), &records))
				require.Equal(t, []map[string]any{record}, records)
			}
			require.Equal(t, afterDetail, nativeReads.Load())
		})
	}
}
