// SPDX-License-Identifier: GPL-2.0-or-later

package api_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"path"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
)

func confirmationAPI(t *testing.T) *movieAPI {
	t.Helper()
	return newMovieAPI(t, requestTransport(func(r *http.Request) (*http.Response, error) {
		t.Fatalf("unexpected upstream read %s", r.URL.Path)
		return nil, nil
	}))
}

func addVideoServer(t *testing.T, f *movieAPI, kind, name, root string) store.Connection {
	t.Helper()
	server, err := f.db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Requests: true, Refreshes: true, Playback: true},
		Name: name, Kind: kind, URL: "http://" + strings.ToLower(name) + ".invalid",
		Mapping:   store.PathMapping{From: "/arr", To: "/mounted"},
		Libraries: []store.Library{{ID: "video", Paths: []string{root}}}, SelectedLibraries: []string{"video"},
	}, "secret")
	require.NoError(t, err)
	return server
}

func compareRequestFiles(t *testing.T, f *movieAPI, server store.Connection, at time.Time, files ...store.LibraryFile) {
	t.Helper()
	titles, err := f.db.ArrTitles(t.Context(), f.connection.ID)
	require.NoError(t, err)
	source := store.CompareSource{Connection: f.connection, Before: titles, Titles: titles}
	require.NoError(t, f.db.SaveLibraryCompare(t.Context(), server, []store.CompareSource{source}, files, nil, true, at, "", nil, ""))
}

func readConfirmation(t *testing.T, f *movieAPI, id, status, server string) map[string]any {
	t.Helper()
	detail := f.call("GET", "/api/requests/"+id, nil, true)
	require.Equal(t, http.StatusOK, detail.Code, detail.Body.String())
	var record map[string]any
	require.NoError(t, json.Unmarshal(detail.Body.Bytes(), &record))
	list := f.call("GET", "/api/requests", nil, true)
	require.Equal(t, http.StatusOK, list.Code, list.Body.String())
	var records []map[string]any
	require.NoError(t, json.Unmarshal(list.Body.Bytes(), &records))
	require.Len(t, records, 1)
	identity := fmt.Sprintf("tmdb:%.0f", record["tmdbId"])
	if record["kind"] == "series" {
		identity = fmt.Sprintf("tvdb:%.0f", record["tvdbId"])
	}
	filtered := f.call("GET", "/api/requests?identity="+identity, nil, true)
	require.Equal(t, http.StatusOK, filtered.Code)
	require.JSONEq(t, list.Body.String(), filtered.Body.String())
	require.Equal(t, record, records[0])
	require.Equal(t, status, record["progressStatus"], record["progressProblems"])
	if server == "" {
		require.NotContains(t, record, "confirmedBy")
		require.NotEmpty(t, record["progressProblems"])
	} else {
		require.Equal(t, server, record["confirmedBy"])
		require.NotContains(t, record, "progressProblems")
	}
	return record
}

func saveMovieImport(t *testing.T, f *movieAPI, size int64) (string, store.ArrTitle) {
	t.Helper()
	owner, err := f.db.OwnerID(t.Context())
	require.NoError(t, err)
	rec, _, err := f.db.BeginMovieRequest(t.Context(), store.MovieRequest{OwnerID: owner, ConnectionID: f.connection.ID, ArrGeneration: f.connection.ArrGeneration, TMDBID: 329865})
	require.NoError(t, err)
	rec.State = "accepted"
	_, err = f.db.SaveMovieRequest(t.Context(), rec)
	require.NoError(t, err)
	title := store.ArrTitle{ID: 31, Key: "/arr/Arrival", Path: "/arr/Arrival", ExternalID: "tmdb:329865", Files: []store.ArrFile{{Path: "/arr/Arrival/movie.mkv", Size: size}}}
	require.NoError(t, f.db.SaveArrPoll(t.Context(), f.connection, time.Now(), nil, []store.ArrTitle{title}, true))
	return rec.ID, title
}

func TestMovieRequestCatalogConfirmation(t *testing.T) {
	for _, tc := range []struct {
		name           string
		wanted, actual int64
		change, by     string
	}{
		{"current mapped Plex file", 42, 42, "", "Cinema"},
		{"Plex size differs", 42, 41, "", ""},
		{"missing Plex size", 42, 0, "", ""},
		{"both sizes unknown", 0, 0, "", ""},
		{"both sizes negative", -1, -1, "", ""},
		{"identity alone", 42, 42, "path", ""},
		{"previous local day", 42, 42, "old", ""},
		{"offline Plex", 42, 42, "offline", ""},
		{"new Plex revision", 42, 42, "revised", ""},
		{"Silo covers another folder", 42, 42, "other", "Cinema"},
		{"covering Silo has no evidence", 42, 42, "silo", ""},
		{"offline covering Silo", 42, 42, "offline silo", ""},
		{"Silo path wins despite size", 42, 42, "silo match", "Primary"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := confirmationAPI(t)
			id, _ := saveMovieImport(t, f, tc.wanted)
			plex := addVideoServer(t, f, "plex", "Cinema", "/mounted")
			file := store.LibraryFile{LibraryID: "video", Path: "/mounted/Arrival/movie.mkv", Size: tc.actual, Identities: []string{"tmdb:329865"}}
			now := time.Now()
			if tc.change == "old" {
				now = now.AddDate(0, 0, -1)
			}
			if tc.change == "path" {
				file.Path = "/arr/Arrival/movie.mkv"
			}
			compareRequestFiles(t, f, plex, now, file)
			switch tc.change {
			case "offline":
				require.NoError(t, f.db.SaveServerHealth(t.Context(), plex, store.ServerHealth{Failures: 1}))
			case "revised":
				plex.URL = "http://new.invalid"
				_, err := f.db.UpdateConnection(t.Context(), plex, nil)
				require.NoError(t, err)
			case "other":
				addVideoServer(t, f, "silo", "Primary", "/other")
			case "silo", "offline silo", "silo match":
				silo := addVideoServer(t, f, "silo", "Primary", "/mounted")
				if tc.change == "offline silo" {
					require.NoError(t, f.db.SaveServerHealth(t.Context(), silo, store.ServerHealth{Unhealthy: true}))
				}
				if tc.change == "silo match" {
					file.Size = 0
					compareRequestFiles(t, f, silo, now, file)
				}
			}
			status := "imported"
			if tc.by != "" {
				status = "confirmed"
			}
			record := readConfirmation(t, f, id, status, tc.by)
			if tc.change == "offline silo" || tc.change == "silo" {
				problem := record["progressProblems"].([]any)[0]
				require.Contains(t, problem, "Primary")
				require.Contains(t, problem, "Silo")
				require.Contains(t, problem, "Plex")
			}
		})
	}
}

func TestMovieRequestNestedLibraryCoverage(t *testing.T) {
	for _, tc := range []struct {
		name        string
		offline     bool
		library, by string
	}{
		{"offline parent blocks Plex", true, "video", ""},
		{"selected parent confirms", false, "video", "Primary"},
		{"unselected child cannot confirm", false, "nested", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := confirmationAPI(t)
			id, _ := saveMovieImport(t, f, 42)
			plex := addVideoServer(t, f, "plex", "Cinema", "/mounted")
			silo := addVideoServer(t, f, "silo", "Primary", "/mounted")
			silo.Libraries = append(silo.Libraries, store.Library{ID: "nested", Paths: []string{"/mounted/Arrival"}})
			silo, err := f.db.UpdateConnection(t.Context(), silo, nil)
			require.NoError(t, err)
			file := store.LibraryFile{LibraryID: "video", Path: "/mounted/Arrival/movie.mkv", Size: 42}
			compareRequestFiles(t, f, plex, time.Now(), file)
			file.LibraryID = tc.library
			compareRequestFiles(t, f, silo, time.Now(), file)
			if tc.offline {
				require.NoError(t, f.db.SaveServerHealth(t.Context(), silo, store.ServerHealth{Unhealthy: true}))
			}
			if tc.by != "" {
				readConfirmation(t, f, id, "confirmed", tc.by)
				return
			}
			record := readConfirmation(t, f, id, "imported", "")
			require.Contains(t, record["progressProblems"].([]any)[0], "Primary")
		})
	}
}

func TestMovieRequestRefreshConfirmation(t *testing.T) {
	for _, tc := range []struct {
		name       string
		seen       store.ArrFile
		change, by string
	}{
		{"refresh beats older missing catalog", store.ArrFile{Path: "/mounted/Arrival/movie.mkv", Size: 42}, "older", "Cinema"},
		{"pending refresh blocks matching catalog", store.ArrFile{}, "pending", ""},
		{"mismatch blocks matching catalog", store.ArrFile{}, "mismatch", ""},
		{"missing observed size", store.ArrFile{Path: "/mounted/Arrival/movie.mkv"}, "", ""},
		{"different observed size", store.ArrFile{Path: "/mounted/Arrival/movie.mkv", Size: 40}, "", ""},
		{"unmapped observed path", store.ArrFile{Path: "/arr/Arrival/movie.mkv", Size: 42}, "", ""},
		{"upgrade invalidates receipt", store.ArrFile{Path: "/mounted/Arrival/movie.mkv", Size: 42}, "upgrade", ""},
		{"new revision invalidates receipt", store.ArrFile{Path: "/mounted/Arrival/movie.mkv", Size: 42}, "server", ""},
		{"new generation invalidates receipt", store.ArrFile{Path: "/mounted/Arrival/movie.mkv", Size: 42}, "source", ""},
		{"movie removed", store.ArrFile{Path: "/mounted/Arrival/movie.mkv", Size: 42}, "removed", ""},
		{"completed play after refresh", store.ArrFile{Path: "/mounted/Arrival/movie.mkv", Size: 42}, "watched", "Cinema"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := confirmationAPI(t)
			id, title := saveMovieImport(t, f, 42)
			server := addVideoServer(t, f, "plex", "Cinema", "/mounted")
			now := time.Now()
			switch tc.change {
			case "older":
				compareRequestFiles(t, f, server, now.Add(-time.Minute))
			case "pending", "mismatch":
				compareRequestFiles(t, f, server, now, store.LibraryFile{LibraryID: "video", Path: "/mounted/Arrival/movie.mkv", Size: 42})
			}
			event := store.ArrEvent{HistoryID: 1, TitleID: title.ID, TitleKey: title.Key, Type: "downloadFolderImported", Date: now, Payload: json.RawMessage(`{"data":{"importedPath":"/arr/Arrival/movie.mkv"}}`)}
			require.NoError(t, f.db.SaveArrPoll(t.Context(), f.connection, now, []store.ArrEvent{event}, []store.ArrTitle{title}, false))
			pending, err := f.db.PendingRefreshFolder(t.Context(), title.Path)
			require.NoError(t, err)
			rows, err := f.db.RefreshTargets(t.Context(), server, title.Path, pending)
			require.NoError(t, err)
			require.NoError(t, f.db.CompleteRefresh(t.Context(), pending, []store.Connection{server}))
			require.NoError(t, f.db.RecordRefreshSent(t.Context(), server, rows, now, false))
			owed, err := f.db.PendingConfirmations(t.Context())
			require.NoError(t, err)
			require.Len(t, owed, 1)
			if tc.change != "pending" {
				next := owed[0]
				next.Seen = []store.ArrFile{tc.seen}
				next.MarkConfirmed(now)
				if tc.change == "mismatch" {
					next.State = store.ConfirmationMismatch
				}
				ok, err := f.db.AdvanceConfirmation(t.Context(), owed[0], next)
				require.NoError(t, err)
				require.True(t, ok)
			}
			status := "imported"
			switch tc.change {
			case "upgrade", "removed":
				title.Files[0].Size = 84
				if tc.change == "removed" {
					title.Files = nil
					title.Removed = true
					status = "searching"
				}
				require.NoError(t, f.db.SaveArrPoll(t.Context(), f.connection, now, nil, []store.ArrTitle{title}, false))
			case "source", "server":
				c := server
				if tc.change == "source" {
					c = f.connection
					status = "requested"
				}
				c.URL = "http://replacement.invalid"
				_, err = f.db.UpdateConnection(t.Context(), c, nil)
				require.NoError(t, err)
			case "watched":
				play := store.Play{NativeID: "movie", ServerKind: "plex", ServerID: "installation", Source: "recorder", StartedAt: "2026-12-01T12:00:00.000000000Z", EndedAt: "2026-12-01T13:00:00.000000000Z", Completed: new(true), TMDBID: new(int64(329865))}
				require.NoError(t, f.db.BeginWatchSync(t.Context(), server, "installation"))
				require.NoError(t, f.db.SaveWatchPage(t.Context(), server, "installation", []store.ViewerPlay{{Viewer: store.Viewer{NativeID: "soren", Name: "Soren"}, Play: play}}, nil, true))
			}
			if tc.by != "" {
				status = "confirmed"
			}
			record := readConfirmation(t, f, id, status, tc.by)
			if tc.change == "watched" {
				require.EqualValues(t, 1, record["watch"].(map[string]any)["watched"])
			}
		})
	}
}

func TestSeriesRequestServerCoverage(t *testing.T) {
	for _, tc := range []struct {
		name, scenario, by string
		confirmed          int
	}{
		{"requested special and regular episode", "all", "Cinema", 2},
		{"partial season on Plex", "partial", "", 1},
		{"two partial Plex servers", "split", "", 2},
		{"two partial Silo servers", "split Silo", "", 2},
		{"Plex has both but Silo owns one", "mixed", "", 2},
		{"unreadable Silo covers only the special", "offline", "", 1},
		{"one complete Plex despite partial server", "complete", "Second", 2},
		{"future special does not block aired episode", "future", "Cinema", 1},
		{"unknown air date", "unknown", "", 2},
		{"missing Sonarr episode", "missing", "", 1},
		{"special removed from inventory", "removed", "", 1},
		{"one file serves two episodes", "shared", "Cinema", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := confirmationAPI(t)
			owner, err := f.db.OwnerID(t.Context())
			require.NoError(t, err)
			f.connection, err = f.db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Requests: true, Refreshes: true}, Kind: "sonarr", Name: "Series", URL: "http://sonarr.invalid"}, "secret")
			require.NoError(t, err)
			record, err := f.db.BeginSeriesRequest(t.Context(), store.SeriesRequest{OwnerID: owner, ConnectionID: f.connection.ID, ArrGeneration: f.connection.ArrGeneration, TVDBID: 1234})
			require.NoError(t, err)
			record.State = "accepted"
			record.Seasons = []int{0, 1}
			first := store.ArrFile{Path: "/arr/Series/Season 1/one.mkv", Size: 42}
			special := store.ArrFile{Path: "/arr/Series/Specials/two.mkv", Size: 43}
			aired := "2000-01-01T00:00:00Z"
			record.Progress = store.SeriesProgress{Total: 2, Current: 2, Episodes: []store.RequestEpisode{
				{ID: 1, Season: 1, AirDateUTC: aired, File: &first},
				{ID: 2, Season: 0, AirDateUTC: aired, File: &special},
			}}
			title := store.ArrTitle{ID: 31, Key: "/arr/Series", Path: "/arr/Series", ExternalID: "tvdb:1234", Files: []store.ArrFile{first, special}}
			switch tc.scenario {
			case "future":
				record.Progress.Episodes[1].AirDateUTC = "2099-01-01T00:00:00Z"
			case "unknown":
				record.Progress.Episodes[1].AirDateUTC = ""
			case "missing":
				record.Progress.Episodes = record.Progress.Episodes[:1]
			case "removed":
				title.Files = title.Files[:1]
			case "shared":
				title.Files = title.Files[:1]
				record.Progress.Episodes[1].File = &first
				record.Progress.Episodes[1].Season = 1
			}
			_, err = f.db.SaveSeriesRequest(t.Context(), record)
			require.NoError(t, err)
			now := time.Now()
			require.NoError(t, f.db.SaveArrPoll(t.Context(), f.connection, now, nil, []store.ArrTitle{title}, true))
			kind := "plex"
			if tc.scenario == "split Silo" {
				kind = "silo"
			}
			main := addVideoServer(t, f, kind, "Cinema", "/mounted")
			one := store.LibraryFile{LibraryID: "video", Path: "/mounted/Series/Season 1/one.mkv", Size: 42, Series: true}
			two := store.LibraryFile{LibraryID: "video", Path: "/mounted/Series/Specials/two.mkv", Size: 43, Series: true}
			switch tc.scenario {
			case "split", "split Silo", "complete":
				compareRequestFiles(t, f, main, now, one)
				other := addVideoServer(t, f, kind, "Second", "/mounted")
				if tc.scenario == "complete" {
					compareRequestFiles(t, f, other, now, one, two)
				} else {
					compareRequestFiles(t, f, other, now, two)
				}
			case "mixed", "offline":
				compareRequestFiles(t, f, main, now, one, two)
				silo := addVideoServer(t, f, "silo", "Primary", "/mounted/Series/Specials")
				compareRequestFiles(t, f, silo, now, two)
				if tc.scenario == "offline" {
					require.NoError(t, f.db.SaveServerHealth(t.Context(), silo, store.ServerHealth{Failures: 1}))
				}
			case "partial", "future", "shared":
				compareRequestFiles(t, f, main, now, one)
			default:
				compareRequestFiles(t, f, main, now, one, two)
			}
			status := "imported"
			if tc.by != "" {
				status = "confirmed"
			}
			result := readConfirmation(t, f, record.ID, status, tc.by)
			counts := result["progressCounts"].(map[string]any)
			require.EqualValues(t, tc.confirmed, counts["confirmed"])
			switch tc.scenario {
			case "mixed", "split", "split Silo":
				require.Contains(t, result["progressProblems"].([]any)[0], "split")
			case "future":
				require.EqualValues(t, 1, counts["unaired"])
				require.Equal(t, true, result["ongoing"])
			case "unknown", "missing":
				require.NotZero(t, counts["unknown"])
			}
		})
	}
}

func TestMovieRequestNeedsOneServerForAllFiles(t *testing.T) {
	f := confirmationAPI(t)
	id, title := saveMovieImport(t, f, 42)
	title.Files = append(title.Files, store.ArrFile{Path: "/arr/Arrival/extra.mkv", Size: 43})
	now := time.Now()
	require.NoError(t, f.db.SaveArrPoll(t.Context(), f.connection, now, nil, []store.ArrTitle{title}, false))
	first := addVideoServer(t, f, "plex", "Cinema", "/mounted")
	second := addVideoServer(t, f, "plex", "Second", "/mounted")
	movie := store.LibraryFile{LibraryID: "video", Path: "/mounted/Arrival/movie.mkv", Size: 42}
	extra := store.LibraryFile{LibraryID: "video", Path: "/mounted/Arrival/extra.mkv", Size: 43}
	compareRequestFiles(t, f, first, now, movie)
	compareRequestFiles(t, f, second, now, extra)
	result := readConfirmation(t, f, id, "imported", "")
	require.Contains(t, result["progressProblems"].([]any)[0], "split")
	compareRequestFiles(t, f, first, now, movie, extra)
	readConfirmation(t, f, id, "confirmed", "Cinema")
}

func TestSiloRequestRetainsLastMatchingCatalog(t *testing.T) {
	f := confirmationAPI(t)
	id, _ := saveMovieImport(t, f, 42)
	server := addVideoServer(t, f, "silo", "Primary", "/mounted")
	compareRequestFiles(t, f, server, time.Now().AddDate(0, 0, -1), store.LibraryFile{
		LibraryID: "video", Path: "/mounted/Arrival/movie.mkv", Size: 42,
	})
	readConfirmation(t, f, id, "confirmed", "Primary")
}

func TestSiloPresenceConfirmsRequestDespiteComparisonSizeDifference(t *testing.T) {
	for _, tc := range []struct {
		name string
		seen int64
	}{
		{"different positive sizes", 41},
		{"legacy zero size", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := confirmationAPI(t)
			id, title := saveMovieImport(t, f, 42)
			server := addVideoServer(t, f, "silo", "Primary", "/mounted")
			now := time.Now()
			seen := store.LibraryFile{LibraryID: "video", Path: "/mounted/Arrival/movie.mkv", Size: tc.seen}
			row := store.RefreshConfirmation{
				Origin: "compare", TargetRevision: "compare", State: store.ConfirmationMismatch, Difference: "size differs",
				ServerID: server.ID, ServerRevision: server.Revision, LibraryID: seen.LibraryID,
				ConnectionID: f.connection.ID, SourceKind: f.connection.Kind, TitleID: title.ID, Title: title,
				Folder: title.Path, Expected: title.Files, Seen: []store.ArrFile{{Path: seen.Path, Size: seen.Size}}, FinishedAt: now,
			}
			source := store.CompareSource{Connection: f.connection, Before: []store.ArrTitle{title}, Titles: []store.ArrTitle{title}}
			require.NoError(t, f.db.SaveLibraryCompare(t.Context(), server, []store.CompareSource{source}, []store.LibraryFile{seen}, []store.RefreshConfirmation{row}, true, now, "", nil, ""))
			readConfirmation(t, f, id, "confirmed", "Primary")
			rows, err := f.db.RefreshConfirmations(t.Context())
			require.NoError(t, err)
			require.Len(t, rows, 1)
			require.Equal(t, store.ConfirmationMismatch, rows[0].State)
			require.Equal(t, "size differs", rows[0].Difference)
		})
	}
}

func TestHistoricalPlexSizeNeedsFreshEvidence(t *testing.T) {
	for _, tc := range []struct {
		name    string
		size    int64
		state   store.ConfirmationState
		sibling bool
	}{
		{"two zeros", 0, store.ConfirmationConfirmed, false},
		{"zero observed", 42, store.ConfirmationMismatch, false},
		{"old comparison omitted matching sibling", 42, store.ConfirmationMismatch, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			f := confirmationAPI(t)
			id, title := saveMovieImport(t, f, tc.size)
			plex := addVideoServer(t, f, "plex", "Cinema", "/mounted")
			const name = "/mounted/Arrival/movie.mkv"
			seen := []store.LibraryFile{{LibraryID: "video", Path: name, Size: 42}}
			if tc.sibling {
				title.Files = append(title.Files, store.ArrFile{Path: title.Path + "/second.mkv", Size: 23})
				seen = append(seen, store.LibraryFile{LibraryID: "video", Path: "/mounted/Arrival/second.mkv", Size: 23})
			}
			recordFileRefresh(t, f, title, []store.Connection{plex}, func(r *store.RefreshConfirmation) {
				r.State = tc.state
				r.FinishedAt = f.db.RequestTime()
				r.Seen = []store.ArrFile{{Path: name}}
			})
			original, err := f.db.RefreshConfirmations(ctx)
			require.NoError(t, err)
			record := readConfirmation(t, f, id, "imported", "")
			require.Equal(t, "unknown", record["mediaServers"].([]any)[0].(map[string]any)["status"])
			for _, problem := range record["progressProblems"].([]any) {
				require.NotContains(t, problem, "Refresh the title")
			}
			if tc.size > 0 {
				// A catalog at the same instant cannot replace the receipt.
				compareRequestFiles(t, f, plex, original[0].FinishedAt, seen...)
				older := readConfirmation(t, f, id, "imported", "")
				require.Equal(t, "unknown", older["mediaServers"].([]any)[0].(map[string]any)["status"])
			} else {
				res := f.call("GET", "/api/activity?state=confirmed&since="+url.QueryEscape(original[0].FinishedAt.Add(-time.Hour).Format(time.RFC3339Nano)), nil, true)
				require.Equal(t, http.StatusOK, res.Code)
				var digest struct{ Movies []json.RawMessage }
				require.NoError(t, json.Unmarshal(res.Body.Bytes(), &digest))
				require.Empty(t, digest.Movies, "a zero receipt cannot announce a new download")
			}
			title.Files[0].Size = 42
			require.NoError(t, f.db.SaveArrPoll(ctx, f.connection, f.db.RequestTime(), nil, []store.ArrTitle{title}, false))
			compareRequestFiles(t, f, plex, f.db.RequestTime(), seen...)
			record = readConfirmation(t, f, id, "confirmed", "Cinema")
			require.Equal(t, "matched", record["mediaServers"].([]any)[0].(map[string]any)["status"])
			after, err := f.db.RefreshConfirmations(ctx)
			require.NoError(t, err)
			require.Equal(t, original, after)
		})
	}
}

func TestCatalogMissingSiblingTakesPriorityOverUnknownSize(t *testing.T) {
	for _, zeroFirst := range []bool{true, false} {
		f := confirmationAPI(t)
		id, title := saveMovieImport(t, f, 42)
		plex := addVideoServer(t, f, "plex", "Cinema", "/mounted")
		other := title.Files[0]
		other.Path = title.Path + "/second.mkv"
		if zeroFirst {
			title.Files = append(title.Files, other)
		} else {
			title.Files = append([]store.ArrFile{other}, title.Files...)
		}
		require.NoError(t, f.db.SaveArrPoll(t.Context(), f.connection, f.db.RequestTime(), nil, []store.ArrTitle{title}, false))
		compareRequestFiles(t, f, plex, f.db.RequestTime(), store.LibraryFile{LibraryID: "video", Path: "/mounted/Arrival/movie.mkv", Identities: []string{title.ExternalID}})
		record := readConfirmation(t, f, id, "imported", "")
		require.Equal(t, "present", record["mediaServers"].([]any)[0].(map[string]any)["status"], "zero first: %t", zeroFirst)
	}
}

func TestManualRefreshReplacesComparisonForRequests(t *testing.T) {
	for _, kind := range []string{"plex", "silo"} {
		t.Run(kind, func(t *testing.T) {
			ctx := t.Context()
			f := confirmationAPI(t)
			id, title := saveMovieImport(t, f, 42)
			server := addVideoServer(t, f, kind, "Cinema", "/mounted")
			now := f.db.RequestTime()
			earlier := now.AddDate(0, 0, -1)
			backlog := store.RefreshConfirmation{
				ServerID: server.ID, ServerRevision: server.Revision, ConnectionID: f.connection.ID, SourceKind: f.connection.Kind,
				TitleID: title.ID, Title: title, Folder: title.Path, Expected: title.Files, LibraryID: "video",
				State: store.ConfirmationMismatch, Origin: "compare", TargetRevision: "compare", FinishedAt: earlier, Difference: "missing on server",
			}
			source := store.CompareSource{Connection: f.connection, Before: []store.ArrTitle{title}, Titles: []store.ArrTitle{title}}
			require.NoError(t, f.db.SaveLibraryCompare(ctx, server, []store.CompareSource{source}, nil, []store.RefreshConfirmation{backlog}, true, earlier, "", nil, ""))
			readConfirmation(t, f, id, "imported", "")
			held, err := f.db.ResetMismatch(ctx, backlog, time.Time{})
			require.NoError(t, err)
			require.NoError(t, f.db.RecordUIRefreshSent(ctx, server, held.Folder, now, false))
			require.NoError(t, f.db.CompleteHeldRefresh(ctx, server, *held))
			rows, err := f.db.PendingConfirmations(ctx)
			require.NoError(t, err)
			require.Len(t, rows, 1)
			pass := rows[0]
			pass.Seen = []store.ArrFile{{Path: "/mounted/Arrival/movie.mkv", Size: 42}}
			pass.MarkConfirmed(now)
			saved, err := f.db.AdvanceConfirmation(ctx, rows[0], pass)
			require.NoError(t, err)
			require.True(t, saved)
			readConfirmation(t, f, id, "confirmed", "Cinema")
		})
	}
}

func TestSiloDigestRetainsTimeWithoutPathMapping(t *testing.T) {
	f := confirmationAPI(t)
	_, title := saveMovieImport(t, f, 42)
	server := addVideoServer(t, f, "silo", "Cinema", "/mounted")
	recordFileRefresh(t, f, title, []store.Connection{server}, func(row *store.RefreshConfirmation) {
		row.Seen = []store.ArrFile{{Path: "/mounted/Arrival/movie.mkv", Size: 42}}
	})
	query := "/api/activity?state=confirmed&since=" + url.QueryEscape(f.db.RequestTime().Add(-time.Hour).Format(time.RFC3339Nano))
	digest := func() (time.Time, string) {
		t.Helper()
		res := f.call("GET", query, nil, true)
		require.Equal(t, http.StatusOK, res.Code)
		var result struct {
			Movies []struct {
				ConfirmedAt  time.Time
				MediaServers []struct{ NativeURL string }
			}
		}
		require.NoError(t, json.Unmarshal(res.Body.Bytes(), &result))
		require.Len(t, result.Movies, 1)
		movie := result.Movies[0]
		require.Len(t, movie.MediaServers, 1)
		return movie.ConfirmedAt, movie.MediaServers[0].NativeURL
	}
	at, native := digest()
	require.False(t, at.IsZero())
	require.NotEmpty(t, native)
	settings, err := f.db.GroupSettings(t.Context())
	require.NoError(t, err)
	settings.Settings.Groups[groups.Refreshes].Options[groups.Mapping] = false
	require.NoError(t, f.db.SaveGroupSettings(t.Context(), settings, settings.Settings))
	after, native := digest()
	require.Equal(t, at, after)
	require.Empty(t, native)
}

func TestFreshCatalogResolvesEachSeasonReceipt(t *testing.T) {
	ctx := t.Context()
	f := confirmationAPI(t)
	series, err := f.db.CreateConnection(ctx, store.Connection{Kind: "sonarr", URL: "http://sonarr.invalid", Uses: &groups.Uses{Requests: true, Refreshes: true}}, "secret")
	require.NoError(t, err)
	f.connection = series
	plex := addVideoServer(t, f, "plex", "Cinema", "/mounted")
	title := store.ArrTitle{ID: 31, Key: "/arr/Series", Path: "/arr/Series", ExternalID: "tvdb:1234", Files: []store.ArrFile{
		{Path: "/arr/Series/S1/a.mkv", Size: 42}, {Path: "/arr/Series/S2/b.mkv", Size: 43},
	}}
	now := f.db.RequestTime()
	require.NoError(t, f.db.SaveArrPoll(ctx, series, now, nil, []store.ArrTitle{title}, true))
	record, err := f.db.BeginSeriesRequest(ctx, store.SeriesRequest{OwnerID: "owner", ConnectionID: series.ID, ArrGeneration: series.ArrGeneration, TVDBID: 1234})
	require.NoError(t, err)
	record.State, record.Accepted, record.Seasons = "accepted", true, []int{1, 2}
	record.Progress.Total = 2
	for i := range title.Files {
		record.Progress.Episodes = append(record.Progress.Episodes, store.RequestEpisode{ID: int64(i + 1), Season: i + 1, File: &title.Files[i], AirDateUTC: now.Add(-time.Hour).Format(time.RFC3339)})
	}
	_, err = f.db.SaveSeriesRequest(ctx, record)
	require.NoError(t, err)
	catalog := make([]store.LibraryFile, 0, len(title.Files))
	for i, file := range title.Files {
		event := store.ArrEvent{HistoryID: int64(i + 1), TitleID: title.ID, TitleKey: title.Key, Type: "downloadFolderImported", Date: now, Payload: []byte(`{"data":{"importedPath":"` + file.Path + `"}}`)}
		require.NoError(t, f.db.SaveArrPoll(ctx, series, now, []store.ArrEvent{event}, []store.ArrTitle{title}, false))
		folder := path.Dir(file.Path)
		pending, err := f.db.PendingRefreshFolder(ctx, folder)
		require.NoError(t, err)
		rows, err := f.db.RefreshTargets(ctx, plex, folder, pending)
		require.NoError(t, err)
		require.Len(t, rows, 1)
		mapped := "/mounted" + strings.TrimPrefix(file.Path, "/arr")
		rows[0].Seen = []store.ArrFile{{Path: mapped}}
		rows[0].State, rows[0].FinishedAt = store.ConfirmationMismatch, now
		require.NoError(t, f.db.RecordRefreshSent(ctx, plex, rows, now, false))
		require.NoError(t, f.db.CompleteRefresh(ctx, pending, []store.Connection{plex}))
		catalog = append(catalog, store.LibraryFile{Path: mapped, LibraryID: "video", Series: true, Size: file.Size})
	}
	check := func(want ...string) {
		t.Helper()
		res := f.call("GET", "/api/requests/title?connectionId="+series.ID+"&identity="+title.ExternalID, nil, true)
		require.Equal(t, http.StatusOK, res.Code)
		var record struct{ MediaServers []struct{ Status string } }
		require.NoError(t, json.Unmarshal(res.Body.Bytes(), &record))
		statuses := make([]string, 0, len(record.MediaServers))
		for _, server := range record.MediaServers {
			statuses = append(statuses, server.Status)
		}
		for _, suffix := range []string{"", "?identity=tvdb:1234"} {
			list := f.call("GET", "/api/requests"+suffix, nil, true)
			require.Equal(t, 200, list.Code)
			var result []struct{ MediaServers []struct{ Status string } }
			require.NoError(t, json.Unmarshal(list.Body.Bytes(), &result))
			require.Len(t, result, 1)
			require.Equal(t, record.MediaServers, result[0].MediaServers)
		}
		require.Equal(t, want, statuses)
	}
	check("unknown", "unknown")
	compareRequestFiles(t, f, plex, f.db.RequestTime(), catalog[1])
	check("unknown", "matched")
	compareRequestFiles(t, f, plex, f.db.RequestTime(), catalog...)
	check("matched", "matched")
}

func TestRequestedSeasonSharesFolderWithUnrequestedEpisodes(t *testing.T) {
	for _, tc := range []struct {
		name                                string
		firstSeen, secondWanted, secondSeen int64
		state                               store.ConfirmationState
	}{
		{"both unknown", 0, 13, 0, store.ConfirmationMismatch},
		{"other season differs", 0, 13, 99, store.ConfirmationMismatch},
		{"other season unknown", 12, 0, 0, store.ConfirmationConfirmed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := confirmationAPI(t)
			ctx := t.Context()
			owner, err := f.db.OwnerID(ctx)
			require.NoError(t, err)
			series, err := f.db.CreateConnection(ctx, store.Connection{Kind: "sonarr", URL: "http://series.invalid", Uses: &groups.Uses{Refreshes: true, Requests: true}}, "fixture")
			require.NoError(t, err)
			f.connection = series
			request, err := f.db.BeginSeriesRequest(ctx, store.SeriesRequest{OwnerID: owner, ConnectionID: series.ID, ArrGeneration: series.ArrGeneration, TVDBID: 1234})
			require.NoError(t, err)
			title := store.ArrTitle{ID: 31, Path: "/arr/Show", Key: "/arr/Show", ExternalID: "tvdb:1234", Files: []store.ArrFile{
				{Path: "/arr/Show/S01E01.mkv", Size: 12}, {Path: "/arr/Show/S02E01.mkv", Size: tc.secondWanted},
			}}
			request.State, request.Seasons = "accepted", []int{1}
			request.Progress = store.SeriesProgress{Total: 1, Current: 1, Episodes: []store.RequestEpisode{{ID: 1, Season: 1, AirDateUTC: "2000-01-01T00:00:00Z", File: &title.Files[0]}}}
			_, err = f.db.SaveSeriesRequest(ctx, request)
			require.NoError(t, err)
			plex := addVideoServer(t, f, "plex", "Cinema", "/mounted")
			recordFileRefresh(t, f, title, []store.Connection{plex}, func(row *store.RefreshConfirmation) {
				row.State, row.FinishedAt = tc.state, f.db.RequestTime()
				row.Seen = []store.ArrFile{{Path: "/mounted/Show/S01E01.mkv", Size: tc.firstSeen}, {Path: "/mounted/Show/S02E01.mkv", Size: tc.secondSeen}}
			})
			if tc.firstSeen > 0 {
				result := readConfirmation(t, f, request.ID, "confirmed", "Cinema")
				require.Equal(t, "confirmed", result["mediaServers"].([]any)[0].(map[string]any)["status"])
				return
			}
			readConfirmation(t, f, request.ID, "imported", "")
			compareRequestFiles(t, f, plex, f.db.RequestTime(), store.LibraryFile{LibraryID: "video", Series: true, Path: "/mounted/Show/S01E01.mkv", Size: 12})
			result := readConfirmation(t, f, request.ID, "confirmed", "Cinema")
			require.Equal(t, "matched", result["mediaServers"].([]any)[0].(map[string]any)["status"])
		})
	}
}

func TestPartialSiloComparisonUsesCurrentPaths(t *testing.T) {
	f := confirmationAPI(t)
	id, title := saveMovieImport(t, f, 42)
	before := []store.ArrTitle{title}
	title.Files = append(title.Files, store.ArrFile{Path: title.Path + "/extra.mkv", Size: 23})
	server := addVideoServer(t, f, "silo", "Primary", "/mounted")
	files := []store.LibraryFile{{LibraryID: "video", Path: "/mounted/Arrival/movie.mkv", Size: 41}, {LibraryID: "video", Path: "/mounted/Arrival/extra.mkv", Size: 23}}
	// Older comparisons listed both expectations but omitted a matching sibling.
	row := store.RefreshConfirmation{Origin: "compare", TargetRevision: "compare", State: store.ConfirmationMismatch, Difference: "size differs",
		ServerID: server.ID, ServerRevision: server.Revision, LibraryID: "video", ConnectionID: f.connection.ID, SourceKind: f.connection.Kind,
		TitleID: title.ID, Title: title, Folder: title.Path, Expected: title.Files, Seen: []store.ArrFile{{Path: files[0].Path, Size: 41}}, FinishedAt: f.db.RequestTime()}
	source := store.CompareSource{Connection: f.connection, Before: before, Titles: []store.ArrTitle{title}}
	require.NoError(t, f.db.SaveLibraryCompare(t.Context(), server, []store.CompareSource{source}, files, []store.RefreshConfirmation{row}, true, row.FinishedAt, "", nil, ""))
	readConfirmation(t, f, id, "confirmed", "Primary")
	compareRequestFiles(t, f, server, f.db.RequestTime(), files[0])
	readConfirmation(t, f, id, "imported", "")
}
