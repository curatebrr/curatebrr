// SPDX-License-Identifier: GPL-2.0-or-later

package compare

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/discord"
	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
	"github.com/curatebrr/curatebrr/internal/store/storetest"
)

type compareFixture struct {
	t         *testing.T
	db        *store.Store
	server    store.Connection
	radarr    store.Connection
	sonarr    store.Connection
	movies    []store.ArrTitle
	series    []store.ArrTitle
	cards     map[string][]string
	files     map[string]store.ArrFile
	now       time.Time
	latency   time.Duration
	gets      int
	refreshes int
	summaries []string
}

func newCompareFixture(t *testing.T, movies, series []store.ArrTitle, cards map[string][]string, files map[string]store.ArrFile) *compareFixture {
	t.Helper()
	f := &compareFixture{t: t, movies: movies, series: series, cards: cards, files: files,
		now: time.Date(2030, 1, 2, 6, 0, 0, 0, time.FixedZone("EST", -5*60*60))}
	var err error
	f.db, err = storetest.Open(t.Context(), filepath.Join(t.TempDir(), "compare.db"), store.WithClock(func() time.Time { return f.now }))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, f.db.Close()) })
	f.server, err = f.db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Refreshes: true}, Kind: "silo", Name: "Silo", URL: "http://silo.test", ProfileID: "admin",
		Mapping: store.PathMapping{From: "/arr", To: "/media"},
		Libraries: []store.Library{
			{ID: "movies", Type: "movies", Paths: []string{"/media/Movies"}},
			{ID: "tv", Type: "series", Paths: []string{"/media/TV"}},
			{ID: "hidden", Type: "movies", Paths: []string{"/media/Hidden"}},
			{ID: "music", Type: "music", Paths: []string{"/media/Music"}},
		}, SelectedLibraries: []string{"movies", "tv", "music"}}, "silo-key")
	require.NoError(t, err)
	f.radarr, err = f.db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Refreshes: true}, Kind: "radarr", URL: "http://radarr.test"}, "radarr-key")
	require.NoError(t, err)
	f.sonarr, err = f.db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Refreshes: true}, Kind: "sonarr", URL: "http://sonarr.test"}, "sonarr-key")
	require.NoError(t, err)
	require.NoError(t, f.db.SaveArrPoll(t.Context(), f.radarr, f.now, nil, movies, true))
	require.NoError(t, f.db.SaveArrPoll(t.Context(), f.sonarr, f.now, nil, series, true))
	_, err = f.db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Refreshes: true}, Kind: "discord", URL: "http://discord.test/webhook"}, "")
	require.NoError(t, err)
	return f
}

func (f *compareFixture) service(options ...Option) *Service {
	f.t.Helper()
	schedule, err := ParseSchedule("06:00", "America/New_York")
	require.NoError(f.t, err)
	s := New(f.db, schedule, zerolog.Nop(), f, options...)
	s.now = func() time.Time { return f.now }
	return s
}

func (f *compareFixture) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Method == http.MethodGet {
		f.gets++
		if f.latency > 0 {
			timer := time.NewTimer(f.latency)
			defer timer.Stop()
			select {
			case <-timer.C:
			case <-r.Context().Done():
				return nil, r.Context().Err()
			}
		}
	} else if r.URL.Host != "discord.test" {
		f.refreshes++
		f.t.Errorf("compare sent unexpected %s %s", r.Method, r.URL)
	}
	var value any
	switch r.URL.Host {
	case "radarr.test":
		assert.Equal(f.t, "/api/v3/movie", r.URL.Path)
		assert.Equal(f.t, "radarr-key", r.Header.Get("X-Api-Key"))
		resources := make([]any, 0, len(f.movies))
		for _, title := range f.movies {
			row := map[string]any{"id": title.ID, "title": title.Name, "path": title.Path, "hasFile": len(title.Files) > 0}
			if len(title.Files) > 0 {
				row["movieFile"] = title.Files[0]
			}
			resources = append(resources, row)
		}
		value = resources
	case "sonarr.test":
		assert.Equal(f.t, "sonarr-key", r.Header.Get("X-Api-Key"))
		resources := []any{}
		switch r.URL.Path {
		case "/api/v3/series":
			for _, title := range f.series {
				resources = append(resources, map[string]any{"id": title.ID, "title": title.Name, "path": title.Path})
			}
		case "/api/v3/episodefile":
			id, err := strconv.ParseInt(r.URL.Query().Get("seriesId"), 10, 64)
			require.NoError(f.t, err)
			for _, title := range f.series {
				if title.ID == id {
					for _, file := range title.Files {
						resources = append(resources, file)
					}
				}
			}
		default:
			f.t.Errorf("unexpected Sonarr request: %s", r.URL)
		}
		value = resources
	case "silo.test":
		assert.Equal(f.t, "Bearer silo-key", r.Header.Get("Authorization"))
		assert.Equal(f.t, "admin", r.Header.Get("X-Profile-Id"))
		library := r.URL.Query().Get("library_id")
		assert.Contains(f.t, []string{"movies", "tv"}, library, "unselected and music libraries must receive no reads")
		switch {
		case r.URL.Path == "/api/v2/catalog":
			kind := "movie"
			if library == "tv" {
				kind = "episode"
			}
			assert.Equal(f.t, kind, r.URL.Query().Get("type"))
			start := 0
			if cursor := r.URL.Query().Get("cursor"); cursor != "" {
				var err error
				start, err = strconv.Atoi(cursor)
				require.NoError(f.t, err)
			}
			all := f.cards[library]
			end := min(start+50, len(all))
			items := []any{}
			for _, id := range all[start:end] {
				items = append(items, map[string]string{"content_id": id})
			}
			next := ""
			if end < len(all) {
				next = strconv.Itoa(end)
			}
			value = map[string]any{"items": items, "page": map[string]any{"has_more": end < len(all), "next_cursor": next}}
		case strings.HasPrefix(r.URL.Path, "/api/v2/catalog/items/"):
			id := strings.TrimPrefix(r.URL.Path, "/api/v2/catalog/items/")
			file, ok := f.files[id]
			assert.True(f.t, ok, "unknown catalog detail %s", id)
			value = map[string]any{"type": "movie", "versions": []any{map[string]any{"file_path": file.Path, "file_size": file.Size}}}
		default:
			f.t.Errorf("unexpected Silo request: %s", r.URL)
		}
	case "discord.test":
		assert.Equal(f.t, http.MethodPost, r.Method)
		var body struct {
			Content string `json:"content"`
		}
		require.NoError(f.t, json.NewDecoder(r.Body).Decode(&body))
		f.summaries = append(f.summaries, body.Content)
		return &http.Response{StatusCode: http.StatusNoContent, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
	default:
		f.t.Errorf("unexpected compare endpoint: %s", r.URL)
	}
	body, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(string(body))), Request: r}, nil
}

// otherMovie and otherFile keep Radarr and the movies library from answering
// with nothing.
var (
	otherMovie = compareMovie(90, "/arr/Movies/Other", "other.mkv", 20)
	otherFile  = store.ArrFile{Path: "/media/Movies/Other/other.mkv", Size: 20}
)

func compareMovie(id int64, folder, name string, size int64) store.ArrTitle {
	return store.ArrTitle{ID: id, Key: folder, Name: path.Base(folder), Path: folder, Files: []store.ArrFile{{Path: path.Join(folder, name), Size: size}}}
}

func TestFirstRunSummaryLinksToConfiguredMismatchesScreen(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newCompareFixture(t, nil, nil, nil, nil)
		s := f.service(WithPublicURL("https://curatebrr.example/"))
		require.NoError(t, s.Tick(t.Context()))
		require.Len(t, f.summaries, 1)
		require.Contains(t, f.summaries[0], "https://curatebrr.example/mismatches")
	})
}

func TestFirstCompareStoresSelectedStateAndOneSummaryWithoutRefresh(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		movies := []store.ArrTitle{
			compareMovie(1, "/arr/Movies/Agree", "agree.mkv", 100),
			compareMovie(2, "/arr/Movies/Missing", "missing.mkv", 200),
			compareMovie(3, "/arr/Movies/Differs", "differs.mkv", 300),
			compareMovie(4, "/arr/Hidden/Excluded", "excluded.mkv", 400),
		}
		f := newCompareFixture(t, movies, nil, map[string][]string{"movies": {"agree", "differs", "unknown"}}, map[string]store.ArrFile{
			"agree":   {Path: "/media/Movies/Agree/agree.mkv", Size: 100},
			"differs": {Path: "/media/Movies/Differs/differs.mkv", Size: 299},
			"unknown": {Path: "/media/Movies/Unknown/unknown.mkv", Size: 500},
		})
		s := f.service()
		require.NoError(t, s.Tick(t.Context()))
		require.Zero(t, f.refreshes)
		require.Len(t, f.summaries, 1)
		stored, err := f.db.PendingCompareSummaries(t.Context(), "destination-without-receipt")
		require.NoError(t, err)
		require.Len(t, stored, 1)
		var summary discord.Summary
		require.NoError(t, json.Unmarshal(stored[0].Data, &summary))
		summary.Examples = nil
		require.Equal(t, discord.Summary{Server: discord.MediaServer{ID: f.server.ID, Name: "Silo"}, Titles: 3, Mismatches: 3, Agreeing: 1, Missing: 1, SizeDiffers: 1, Unknown: 1, EventID: "first-run"}, summary)
		files, err := f.db.LibraryFiles(t.Context(), f.server.ID)
		require.NoError(t, err)
		require.Len(t, files, 3)
		for _, file := range files {
			require.Equal(t, "movies", file.LibraryID)
			require.Equal(t, time.UTC, file.ObservedAt.Location())
			require.True(t, file.ObservedAt.Equal(f.now))
		}
		records, err := f.db.RefreshConfirmations(t.Context())
		require.NoError(t, err)
		require.Len(t, records, 3, "first-run differences use mismatch records")
		for _, record := range records {
			require.Equal(t, store.ConfirmationMismatch, record.State)
			require.Equal(t, f.server.ID, record.ServerID)
		}
		pending, err := f.db.PendingRefreshes(t.Context())
		require.NoError(t, err)
		require.Empty(t, pending, "first compare must not enqueue a later refresh")
		held, err := f.db.HeldRefreshes(t.Context())
		require.NoError(t, err)
		require.Empty(t, held, "first compare must not enqueue a server-specific refresh")
		before := f.gets
		require.NoError(t, s.Tick(t.Context()))
		require.NoError(t, f.service().Tick(t.Context()), "restart preserves compare and summary receipts")
		require.Equal(t, before, f.gets)
		require.Len(t, f.summaries, 1)
		progress, err := f.db.LibraryCompare(t.Context(), f.server.ID)
		require.NoError(t, err)
		require.Equal(t, time.UTC, progress.CompletedAt.Location())
	})
}

func TestCheckNowReadsLiveArrChangesAndQueuesNormalConfirmation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newCompareFixture(t, []store.ArrTitle{compareMovie(1, "/arr/Movies/Agree", "agree.mkv", 100)}, nil,
			map[string][]string{"movies": {"agree"}}, map[string]store.ArrFile{"agree": {Path: "/media/Movies/Agree/agree.mkv", Size: 100}})
		s := f.service()
		require.NoError(t, s.Tick(t.Context()))
		// No history event arrives. The full compare must reread the current file.
		f.movies[0].Files[0].Size = 200
		require.NoError(t, s.RequestNow())
		require.NoError(t, s.Tick(t.Context()))
		require.Zero(t, f.refreshes)
		require.Len(t, f.summaries, 1)
		pending, err := f.db.PendingRefreshes(t.Context())
		require.NoError(t, err)
		require.Len(t, pending, 1)
		require.Equal(t, "/arr/Movies/Agree", pending[0].Folder)
		targets, err := f.db.RefreshTargets(t.Context(), f.server, pending[0].Folder, pending)
		require.NoError(t, err)
		require.Len(t, targets, 1)
		require.Equal(t, []store.ArrFile{{Path: "/arr/Movies/Agree/agree.mkv", Size: 200}}, targets[0].Expected)
	})
}

func TestFullSiloCompareAtLibraryScaleFinishesInsideFifteenMinutes(t *testing.T) {
	for _, latency := range []time.Duration{0, 50 * time.Millisecond} {
		t.Run(latency.String(), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				const movieCount, episodeCount, episodesPerSeries = 600, 5200, 24
				movies := make([]store.ArrTitle, 0, movieCount)
				series := make([]store.ArrTitle, 0, (episodeCount+episodesPerSeries-1)/episodesPerSeries)
				cards := map[string][]string{}
				files := map[string]store.ArrFile{}
				for i := range movieCount {
					folder := fmt.Sprintf("/arr/Movies/Movie %04d", i+1)
					movie := compareMovie(int64(i+1), folder, "movie.mkv", 8_000_000_000+int64(i))
					movies = append(movies, movie)
					id := fmt.Sprintf("movie-%04d", i+1)
					cards["movies"] = append(cards["movies"], id)
					files[id] = store.ArrFile{Path: strings.Replace(movie.Files[0].Path, "/arr/", "/media/", 1), Size: movie.Files[0].Size}
				}
				for i := 0; i < episodeCount; i += episodesPerSeries {
					id := int64(len(series) + 1)
					folder := fmt.Sprintf("/arr/TV/Series %04d", id)
					title := store.ArrTitle{ID: id, Key: folder, Name: path.Base(folder), Path: folder, Files: []store.ArrFile{}}
					for j := i; j < min(i+episodesPerSeries, episodeCount); j++ {
						file := store.ArrFile{Path: fmt.Sprintf("%s/Season 01/episode-%04d.mkv", folder, j+1), Size: 2_000_000_000 + int64(j)}
						title.Files = append(title.Files, file)
						contentID := fmt.Sprintf("episode-%04d", j+1)
						cards["tv"] = append(cards["tv"], contentID)
						files[contentID] = store.ArrFile{Path: strings.Replace(file.Path, "/arr/", "/media/", 1), Size: file.Size}
					}
					series = append(series, title)
				}
				f := newCompareFixture(t, movies, series, cards, files)
				f.latency = latency
				started := time.Now()
				service := f.service()
				var requests []time.Time
				maxSecond, maxMinute := 0, 0
				service.transport = rateLimitTransport(func(r *http.Request) (*http.Response, error) {
					if r.URL.Host == "silo.test" {
						now := time.Now()
						requests = append(requests, now)
						second, minute := 0, 0
						for _, at := range requests {
							if at.After(now.Add(-time.Second)) {
								second++
							}
							if at.After(now.Add(-time.Minute)) {
								minute++
							}
						}
						maxSecond, maxMinute = max(maxSecond, second), max(maxMinute, minute)
						// Silo aa8b53eb internal/ratelimit/config.go:80-82.
						require.LessOrEqual(t, second, 20, "standard key requests per second and burst")
						require.LessOrEqual(t, minute, 1200, "standard key requests per minute")
					}
					return f.RoundTrip(r)
				})
				require.NoError(t, service.Tick(t.Context()))
				elapsed := time.Since(started)
				t.Logf("Simulated full compare: %d movies, %d episodes, %d series, %d GETs, %s latency per GET, catalog pages of 50, sequential requests, measured %s", movieCount, episodeCount, len(series), f.gets, latency, elapsed)
				require.Less(t, elapsed, 15*time.Minute)
				require.Equal(t, 6135, f.gets, "2 arr catalogs + 217 episode lists + 116 Silo pages + 5800 item details")
				t.Logf("Silo pacing: %d requests, peak %d/second and %d/minute; default limits 20/second, 1200/minute, burst 20", len(requests), maxSecond, maxMinute)
				require.Len(t, requests, 5916)
				require.GreaterOrEqual(t, elapsed, 354*time.Second)
				observed, err := f.db.LibraryFiles(t.Context(), f.server.ID)
				require.NoError(t, err)
				require.Len(t, observed, movieCount+episodeCount)
				require.Zero(t, f.refreshes)
				require.Len(t, f.summaries, 1)
				require.Contains(t, f.summaries[0], "Agreeing: 5800")
				records, err := f.db.RefreshConfirmations(t.Context())
				require.NoError(t, err)
				require.Empty(t, records)
			})
		})
	}
}

func TestNewArrBackfillProducesOnlyOneAdditionalSummary(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newCompareFixture(t, []store.ArrTitle{compareMovie(1, "/arr/Movies/Missing", "missing.mkv", 100)}, nil, map[string][]string{}, map[string]store.ArrFile{})
		s := f.service()
		require.NoError(t, s.Tick(t.Context()))
		require.Len(t, f.summaries, 1)
		source, err := f.db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Refreshes: true}, Kind: "sonarr", URL: "http://sonarr.test"}, "sonarr-key")
		require.NoError(t, err)
		require.NoError(t, f.db.SaveArrPoll(t.Context(), source, f.now, nil, []store.ArrTitle{}, true))
		require.NoError(t, s.Tick(t.Context()))
		require.Len(t, f.summaries, 2)
		require.Zero(t, f.refreshes)
		pending, err := f.db.PendingRefreshes(t.Context())
		require.NoError(t, err)
		require.Empty(t, pending)
		held, err := f.db.HeldRefreshes(t.Context())
		require.NoError(t, err)
		require.Empty(t, held)
		require.NoError(t, s.Tick(t.Context()))
		require.NoError(t, f.service().Tick(t.Context()))
		require.Len(t, f.summaries, 2)
	})
}

func TestDailyCompareLeavesOpenMismatchesAndQueuesOnlyNewDifference(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newCompareFixture(t, []store.ArrTitle{
			compareMovie(1, "/arr/Movies/Missing", "missing.mkv", 100),
			compareMovie(2, "/arr/Movies/Differs", "differs.mkv", 200),
		}, nil, map[string][]string{"movies": {"differs", "unknown"}}, map[string]store.ArrFile{
			"differs": {Path: "/media/Movies/Differs/differs.mkv", Size: 199},
			"unknown": {Path: "/media/Movies/Unknown/unknown.mkv", Size: 300},
		})
		s := f.service()
		require.NoError(t, s.Tick(t.Context()))
		first, err := f.db.RefreshConfirmations(t.Context())
		require.NoError(t, err)
		require.Len(t, first, 3)
		require.Zero(t, f.refreshes)

		f.now = f.now.Add(24 * time.Hour)
		require.NoError(t, f.service().Tick(t.Context()), "daily compare after scheduler restart")
		pending, err := f.db.PendingRefreshes(t.Context())
		require.NoError(t, err)
		require.Empty(t, pending)
		held, err := f.db.HeldRefreshes(t.Context())
		require.NoError(t, err)
		require.Empty(t, held)
		later, err := f.db.RefreshConfirmations(t.Context())
		require.NoError(t, err)
		require.Equal(t, first, later, "same mismatches retain their identities")

		f.movies = append(f.movies, compareMovie(3, "/arr/Movies/New", "new.mkv", 400))
		require.NoError(t, s.RequestNow())
		require.NoError(t, s.Tick(t.Context()))
		pending, err = f.db.PendingRefreshes(t.Context())
		require.NoError(t, err)
		require.Len(t, pending, 1)
		require.Equal(t, "/arr/Movies/New", pending[0].Folder)
		held, err = f.db.HeldRefreshes(t.Context())
		require.NoError(t, err)
		require.Empty(t, held)
		require.Zero(t, f.refreshes, "compare queues work for the normal quiet period")
		require.Len(t, f.summaries, 1, "old mismatches do not notify again")
		require.Contains(t, f.summaries[0], "Files compared: 2")
	})
}

func TestChangedDesiredFileAfterTerminalMismatchQueuesNormalFlow(t *testing.T) {
	for _, change := range []string{"path", "size"} {
		t.Run(change, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				title := compareMovie(1, "/arr/Movies/Missing", "old.mkv", 100)
				f := newCompareFixture(t, []store.ArrTitle{title, otherMovie}, nil, map[string][]string{"movies": {"other"}}, map[string]store.ArrFile{"other": otherFile})
				require.NoError(t, f.service().Tick(t.Context()))
				first, err := f.db.RefreshConfirmations(t.Context())
				require.NoError(t, err)
				require.Len(t, first, 1)
				require.Equal(t, store.ConfirmationMismatch, first[0].State)
				if change == "path" {
					f.movies[0].Files = []store.ArrFile{{Path: "/arr/Movies/Missing/new.mkv", Size: 200}}
				} else {
					f.movies[0].Files = []store.ArrFile{{Path: "/arr/Movies/Missing/old.mkv", Size: 200}}
				}
				f.now = f.now.Add(24 * time.Hour)
				require.NoError(t, f.service().Tick(t.Context()))
				pending, err := f.db.PendingRefreshes(t.Context())
				require.NoError(t, err)
				records, err := f.db.RefreshConfirmations(t.Context())
				require.NoError(t, err)
				require.Equal(t, first, records, "the old observation remains until the new quiet-period dispatch")
				require.Len(t, pending, 1, "a new desired file must enter normal flow despite an older terminal mismatch")
				targets, err := f.db.RefreshTargets(t.Context(), f.server, pending[0].Folder, pending)
				require.NoError(t, err)
				require.Len(t, targets, 1)
				want, got := f.movies[0].Files, targets[0].Expected
				require.Equal(t, want, got)
			})
		})
	}
}

func TestInvalidArrFilePreservesTitleAndExcludesDifferences(t *testing.T) {
	for _, kind := range []string{"radarr", "sonarr"} {
		for _, invalid := range []string{"path", "size"} {
			for _, present := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/%s/present=%t", kind, invalid, present), func(t *testing.T) {
					synctest.Test(t, func(t *testing.T) {
						folder, library := "/arr/Movies/One", "movies"
						if kind == "sonarr" {
							folder, library = "/arr/TV/One/Season 01", "tv"
						}
						title := compareMovie(1, folder, "one.mkv", 100)
						if kind == "sonarr" {
							title.Path = "/arr/TV/One"
							title.Files = append(title.Files, store.ArrFile{Path: folder + "/two.mkv", Size: 200})
						}
						var movies, series []store.ArrTitle
						if kind == "radarr" {
							movies = []store.ArrTitle{title}
						} else {
							series = []store.ArrTitle{title}
						}
						cards, files := map[string][]string{}, map[string]store.ArrFile{}
						if present {
							cards[library] = []string{"one"}
							files["one"] = store.ArrFile{Path: strings.Replace(title.Files[0].Path, "/arr/", "/media/", 1), Size: 100}
						}
						f := newCompareFixture(t, movies, series, cards, files)
						s := f.service()
						require.NoError(t, s.Server(t.Context(), f.server.ID))
						before, err := f.db.RefreshConfirmations(t.Context())
						require.NoError(t, err)
						source := f.radarr
						live := f.movies
						if kind == "sonarr" {
							source, live = f.sonarr, f.series
						}
						stored, err := f.db.ArrTitles(t.Context(), source.ID)
						require.NoError(t, err)
						if invalid == "path" {
							live[0].Files[0].Path = "relative.mkv"
						} else {
							live[0].Files[0].Size = -1
						}
						for range 2 {
							require.NoError(t, s.Server(t.Context(), f.server.ID))
						}
						after, err := f.db.ArrTitles(t.Context(), source.ID)
						require.NoError(t, err)
						require.Equal(t, stored, after, "unreadable title must keep its previous file inventory")
						rows, err := f.db.RefreshConfirmations(t.Context())
						require.NoError(t, err)
						require.Equal(t, before, rows, "unreadable titles neither create unknown-to-arr differences nor retire existing mismatches")
						pending, err := f.db.PendingRefreshes(t.Context())
						require.NoError(t, err)
						require.Empty(t, pending)
						held, err := f.db.HeldRefreshes(t.Context())
						require.NoError(t, err)
						require.Empty(t, held, "no absence refresh for an unreadable title")
					})
				})
			}
		}
	}
}

func TestFirstCompareSkipsNewUnreadableTitle(t *testing.T) {
	f := newCompareFixture(t, nil, nil, map[string][]string{"movies": {"one"}}, map[string]store.ArrFile{"one": {Path: "/media/Movies/One/one.mkv", Size: 100}})
	f.movies = []store.ArrTitle{compareMovie(1, "/arr/Movies/One", "one.mkv", -1)}
	require.NoError(t, f.service().Server(t.Context(), f.server.ID))
	titles, err := f.db.ArrTitles(t.Context(), f.radarr.ID)
	require.NoError(t, err)
	require.Empty(t, titles, "a new unreadable title cannot be stored as fileless")
	rows, err := f.db.RefreshConfirmations(t.Context())
	require.NoError(t, err)
	require.Empty(t, rows, "its real file must not become unknown to arr")
	pending, err := f.db.PendingRefreshes(t.Context())
	require.NoError(t, err)
	require.Empty(t, pending)
	held, err := f.db.HeldRefreshes(t.Context())
	require.NoError(t, err)
	require.Empty(t, held)
}
