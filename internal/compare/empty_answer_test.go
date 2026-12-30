// SPDX-License-Identifier: GPL-2.0-or-later

package compare

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"path"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/dispatch"
	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
)

// listing answers for one media server and any number of arrs.
type listing struct {
	*compareFixture
	service *Service
	extra   map[string][]store.ArrTitle // More Radarrs by host.
	during  func()                      // Runs once while the media server answers.
}

func newListing(t *testing.T, kind string, reportOnly bool, movies, series []store.ArrTitle) *listing {
	t.Helper()
	f := &listing{compareFixture: newCompareFixture(t, movies, series, map[string][]string{}, map[string]store.ArrFile{}), extra: map[string][]store.ArrTitle{}}
	if kind == "plex" {
		var err error
		f.server, err = f.db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Refreshes: true}, Kind: kind, Name: "Plex", URL: "http://plex.test", Mapping: f.server.Mapping,
			Libraries: []store.Library{
				{ID: "movies", Type: "movie", Paths: []string{"/media/Movies"}},
				{ID: "tv", Type: "show", Paths: []string{"/media/TV"}},
			}, SelectedLibraries: []string{"movies", "tv"}}, "plex-key")
		require.NoError(t, err)
	}
	if reportOnly {
		settings, err := f.db.GroupSettings(t.Context())
		require.NoError(t, err)
		settings.Settings.Groups[groups.Refreshes].Options[groups.ReportOnly] = true
		require.NoError(t, f.db.SaveGroupSettings(t.Context(), settings, settings.Settings))
	}
	f.service = f.compareFixture.service()
	f.service.transport = f
	return f
}

func (f *listing) RoundTrip(r *http.Request) (*http.Response, error) {
	if during := f.during; during != nil && (r.URL.Host == "silo.test" || r.URL.Host == "plex.test") {
		f.during = nil
		during()
	}
	if titles, ok := f.extra[r.URL.Host]; ok {
		movies := f.movies
		f.movies = titles
		defer func() { f.movies = movies }()
		r.URL.Host = "radarr.test"
	}
	if r.URL.Host != "plex.test" {
		return f.compareFixture.RoundTrip(r)
	}
	require.Equal(f.t, http.MethodGet, r.Method)
	items := []any{}
	for _, id := range f.cards[path.Base(path.Dir(r.URL.Path))] {
		items = append(items, map[string]any{"ratingKey": id, "Media": []any{map[string]any{"Part": []any{map[string]any{"file": f.files[id].Path, "size": f.files[id].Size}}}}})
	}
	value := map[string]any{"MediaContainer": map[string]any{"size": len(items), "Metadata": items}}
	body, err := json.Marshal(value)
	require.NoError(f.t, err)
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(string(body))), Request: r}, nil
}

// put lists a title's file on the media server.
func (f *listing) put(library string, titles ...store.ArrTitle) {
	for _, title := range titles {
		id := library + "-" + title.Name
		f.files[id] = store.ArrFile{Path: f.server.Mapping.Apply(title.Files[0].Path), Size: title.Files[0].Size}
		f.cards[library] = append(f.cards[library], id)
	}
}

func (f *listing) compare(t *testing.T) {
	t.Helper()
	f.now = f.now.Add(time.Hour)
	require.NoError(t, f.service.Server(t.Context(), f.server.ID))
	require.Zero(t, f.refreshes)
}

// saved is everything the comparison left for one library's folders.
type saved struct {
	Pending, Held []string
	Rows          []store.RefreshConfirmation
	Files         []store.LibraryFile
	Titles        []store.ArrTitle
}

func (f *listing) saved(t *testing.T, library string, arr store.Connection) saved {
	t.Helper()
	root := map[string]string{"movies": "/Movies/", "tv": "/TV/"}[library]
	var s saved
	pending, err := f.db.PendingRefreshes(t.Context())
	require.NoError(t, err)
	for _, row := range pending {
		if strings.Contains(row.Folder, root) {
			s.Pending = append(s.Pending, row.Folder)
		}
	}
	held, err := f.db.HeldRefreshes(t.Context())
	require.NoError(t, err)
	for _, row := range held {
		if strings.Contains(row.Folder, root) {
			s.Held = append(s.Held, row.Folder)
		}
	}
	rows, err := f.db.RefreshConfirmations(t.Context())
	require.NoError(t, err)
	for _, row := range rows {
		if strings.Contains(row.Folder, root) {
			s.Rows = append(s.Rows, row)
		}
	}
	files, err := f.db.LibraryFiles(t.Context(), f.server.ID)
	require.NoError(t, err)
	for _, file := range files {
		if file.LibraryID == library {
			file.ObservedAt = time.Time{}
			s.Files = append(s.Files, file)
		}
	}
	s.Titles, err = f.db.ArrTitles(t.Context(), arr.ID)
	require.NoError(t, err)
	return s
}

func (f *listing) gaps(t *testing.T) []store.CompareGap {
	t.Helper()
	last, err := f.db.LibraryCompare(t.Context(), f.server.ID)
	require.NoError(t, err)
	require.Equal(t, f.now.UTC(), last.CompletedAt)
	return last.Gaps
}

func listedTitle(kind string, id int64, name string) store.ArrTitle {
	if kind == "radarr" {
		return compareMovie(id, "/arr/Movies/"+name, "file.mkv", 10)
	}
	folder := "/arr/TV/" + name
	return store.ArrTitle{ID: id, Key: folder, Name: name, Path: folder, Files: []store.ArrFile{{Path: folder + "/Season 1/1.mkv", Size: 10}}}
}

func withoutFiles(titles []store.ArrTitle) []store.ArrTitle {
	bare := make([]store.ArrTitle, 0, len(titles))
	for _, title := range titles {
		title.Files = nil
		bare = append(bare, title)
	}
	return bare
}

func TestEmptyAnswerChangesNothing(t *testing.T) {
	for _, server := range []string{"silo", "plex"} {
		for _, kind := range []string{"radarr", "sonarr"} {
			for _, reportOnly := range []bool{false, true} {
				for _, empty := range []string{"library", "arr", "arr titles without files"} {
					name := strings.Join([]string{server, kind, map[bool]string{false: "normal", true: "report only"}[reportOnly], empty}, "/")
					t.Run(name, func(t *testing.T) {
						synctest.Test(t, func(t *testing.T) { emptyAnswer(t, server, kind, reportOnly, empty) })
					})
				}
			}
		}
	}
}

func emptyAnswer(t *testing.T, server, kind string, reportOnly bool, empty string) {
	t.Helper()
	other, library, otherLibrary := "sonarr", "movies", "tv"
	if kind == "sonarr" {
		other, library, otherLibrary = "radarr", "tv", "movies"
	}
	title := func(id int64, name string) store.ArrTitle { return listedTitle(kind, id, name) }
	one, two, open, late, stray, last := title(1, "One"), title(2, "Two"), title(3, "Open"), title(4, "Late"), title(5, "Stray"), title(6, "Last")
	same, changed := listedTitle(other, 1, "Same"), listedTitle(other, 2, "Changed")
	titles, others := []store.ArrTitle{one, two, open}, []store.ArrTitle{same, changed}
	movies, series := titles, others
	if kind == "sonarr" {
		movies, series = others, titles
	}
	f := newListing(t, server, reportOnly, movies, series)
	list, arr, otherArr := &f.movies, f.radarr, f.sonarr
	if kind == "sonarr" {
		list, arr, otherArr = &f.series, f.sonarr, f.radarr
	}
	f.put(library, one, two)
	f.put(otherLibrary, same, changed)
	f.compare(t)
	*list = append(*list, late)
	f.put(library, stray)
	f.compare(t)
	require.Empty(t, f.gaps(t))
	before := f.saved(t, library, arr)
	require.Len(t, before.Files, 3)
	if reportOnly {
		require.Len(t, before.Rows, 3)
	} else {
		require.Len(t, before.Pending, 1)
		require.Len(t, before.Held, 1)
		require.Len(t, before.Rows, 1)
	}

	full, cards := *list, f.cards[library]
	f.cards[otherLibrary] = f.cards[otherLibrary][:1]
	gap := store.CompareGap{ConnectionID: arr.ID, ListedBefore: true, Expected: true}
	switch empty {
	case "library":
		f.cards[library] = nil
		gap = store.CompareGap{ConnectionID: f.server.ID, LibraryID: library, ListedBefore: true, Expected: true}
	case "arr":
		*list = nil
	default:
		*list = withoutFiles(full)
	}
	for range 2 {
		f.compare(t)
		require.Equal(t, before, f.saved(t, library, arr), "an empty answer proves nothing")
		require.Equal(t, []store.CompareGap{gap}, f.gaps(t))
		elsewhere := f.saved(t, otherLibrary, otherArr)
		if reportOnly {
			require.Len(t, elsewhere.Rows, 1, "the other library is still compared")
		} else {
			require.Len(t, elsewhere.Pending, 1, "the other library is still compared")
		}
	}

	full = append(full, last)
	*list, f.cards[library] = full, cards
	f.compare(t)
	require.Empty(t, f.gaps(t))
	after := f.saved(t, library, arr)
	require.Len(t, after.Titles, len(before.Titles)+1)
	if reportOnly {
		require.Empty(t, after.Pending)
		require.Empty(t, after.Held)
		require.Len(t, after.Rows, 4, "a normal answer still reports a real difference")
	} else {
		require.Len(t, after.Pending, 2, "a normal answer still queues a real difference")
		require.Equal(t, before.Held, after.Held)
		require.Equal(t, before.Rows, after.Rows)
	}
}

// Each arr answers for itself, even beside another arr of its kind.
func TestEmptyArrBesideAnotherOfItsKind(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		one, two, stray := listedTitle("radarr", 1, "One"), listedTitle("radarr", 2, "Two"), listedTitle("radarr", 9, "Stray")
		third := listedTitle("radarr", 1, "Third")
		f := newListing(t, "silo", false, []store.ArrTitle{one, two}, nil)
		second, err := f.db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Refreshes: true}, Kind: "radarr", URL: "http://second.test"}, "radarr-key")
		require.NoError(t, err)
		f.extra["second.test"] = []store.ArrTitle{third}
		require.NoError(t, f.db.SaveArrPoll(t.Context(), second, f.now, nil, f.extra["second.test"], true))
		f.put("movies", one, two, third)
		f.compare(t)

		full := f.movies
		f.movies = nil
		f.cards["movies"] = []string{"movies-One", "movies-Two"}
		f.put("movies", stray)
		f.compare(t)
		got := f.saved(t, "movies", f.radarr)
		require.Equal(t, []string{third.Path}, got.Pending, "the other Radarr is still compared")
		require.Empty(t, got.Held, "no list shows whether the empty Radarr has this file")
		require.Contains(t, f.gaps(t), store.CompareGap{ConnectionID: f.radarr.ID, ListedBefore: true, Expected: true})

		f.movies = full
		f.compare(t)
		got = f.saved(t, "movies", f.radarr)
		require.Equal(t, []string{third.Path}, got.Pending)
		require.Equal(t, []string{stray.Path}, got.Held, "both Radarrs answered, so the file is unknown to them")
	})
}

// Another arr's answer cannot show who owns a file in the folder of a title
// that is listed without files.
func TestFilesOfTitlesWithoutFilesBesideAnotherArr(t *testing.T) {
	for _, tc := range []struct {
		name string
		more []store.ArrTitle
		held []string
	}{
		{"no title has files", nil, nil},
		{"another title has files", []store.ArrTitle{listedTitle("radarr", 3, "Three")}, []string{"/arr/Movies/Bare"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				one, bare := listedTitle("radarr", 1, "One"), listedTitle("radarr", 2, "Bare")
				f := newListing(t, "silo", false, []store.ArrTitle{one}, nil)
				second, err := f.db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Refreshes: true}, Kind: "radarr", URL: "http://second.test"}, "radarr-key")
				require.NoError(t, err)
				titles := append(withoutFiles([]store.ArrTitle{bare}), tc.more...)
				f.extra["second.test"] = titles
				require.NoError(t, f.db.SaveArrPoll(t.Context(), second, f.now, nil, titles, true))
				f.put("movies", append([]store.ArrTitle{one}, tc.more...)...)
				f.compare(t)

				f.put("movies", bare)
				f.compare(t)
				got := f.saved(t, "movies", f.radarr)
				require.Equal(t, tc.held, got.Held)
				require.Empty(t, got.Pending)
				if tc.held == nil {
					require.Empty(t, got.Rows)
				}
			})
		})
	}
}

// Files in the folders of an arr without files stay its own, also once it no
// longer names the titles. Its first files are then recorded without refreshes.
func TestFoldersOfAnUnusedArrStayItsOwn(t *testing.T) {
	for _, reportOnly := range []bool{false, true} {
		for _, then := range []string{"no titles", "first files", "no titles, then first files"} {
			t.Run(fmt.Sprintf("report only %t/%s", reportOnly, then), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					one, bare, three := listedTitle("radarr", 1, "One"), listedTitle("radarr", 2, "Bare"), listedTitle("radarr", 3, "Three")
					f := newListing(t, "silo", reportOnly, []store.ArrTitle{one}, nil)
					second, err := f.db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Refreshes: true}, Kind: "radarr", URL: "http://second.test"}, "radarr-key")
					require.NoError(t, err)
					titles := withoutFiles([]store.ArrTitle{bare})
					f.extra["second.test"] = titles
					require.NoError(t, f.db.SaveArrPoll(t.Context(), second, f.now, nil, titles, true))
					f.put("movies", one, bare, three)
					f.compare(t)
					f.compare(t)

					rows := 0
					if strings.HasPrefix(then, "no titles") {
						f.extra["second.test"] = nil
						f.compare(t)
						f.compare(t)
						got := f.saved(t, "movies", f.radarr)
						require.NotContains(t, got.Held, bare.Path)
						for _, r := range got.Rows {
							require.NotEqual(t, bare.Path, r.Folder)
						}
					}
					if strings.HasSuffix(then, "first files") {
						f.extra["second.test"] = append(titles, three)
						rows = 1
						f.compare(t)
						f.compare(t)
					}
					got := f.saved(t, "movies", f.radarr)
					require.Empty(t, got.Pending)
					require.NotContains(t, got.Held, bare.Path)
					recorded := 0
					for _, r := range got.Rows {
						if r.Folder == bare.Path {
							recorded++
							require.Equal(t, store.ConfirmationMismatch, r.State)
						}
					}
					require.Equal(t, rows, recorded)
				})
			})
		}
	}
}

// A repaired difference needs no files from an emptied library.
func TestSettledDifferencesDoNotKeepAnEmptiedLibraryOpen(t *testing.T) {
	for _, state := range []store.ConfirmationState{store.ConfirmationPending, store.ConfirmationConfirmed, store.ConfirmationSent} {
		t.Run(string(state), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				settled := state != store.ConfirmationPending
				one, stray := listedTitle("radarr", 1, "One"), listedTitle("radarr", 9, "Stray")
				f := newListing(t, "silo", false, []store.ArrTitle{one}, nil)
				f.put("movies", one)
				f.compare(t)
				f.put("movies", stray)
				f.compare(t)
				held, err := f.db.HeldRefresh(t.Context(), f.server.ID, stray.Path)
				require.NoError(t, err)
				require.NotNil(t, held)
				targets, err := f.db.RefreshTargets(t.Context(), f.server, stray.Path, nil)
				require.NoError(t, err)
				require.Len(t, targets, 1)
				if state == store.ConfirmationConfirmed {
					targets[0].MarkConfirmed(f.now)
				}
				targets[0].State = state
				require.NoError(t, f.db.RecordRefreshSent(t.Context(), f.server, targets, f.now, false))
				require.NoError(t, f.db.CompleteHeldRefresh(t.Context(), f.server, *held))

				event := store.ArrEvent{Type: "movieFileDeleted", Date: f.now, TitleID: one.ID, TitleKey: one.Key, HistoryID: 1, Payload: []byte(`{"data":{"deletedPath":"` + one.Files[0].Path + `"}}`)}
				f.movies = withoutFiles(f.movies)
				require.NoError(t, f.db.SaveArrPoll(t.Context(), f.radarr, f.now, []store.ArrEvent{event}, f.movies, false))
				f.cards["movies"] = nil
				f.compare(t)
				f.compare(t)
				require.Contains(t, f.gaps(t), store.CompareGap{ConnectionID: f.server.ID, LibraryID: "movies", ListedBefore: true, Expected: !settled})
				got := f.saved(t, "movies", f.radarr)
				require.Equal(t, settled, len(got.Files) == 0)
			})
		})
	}
}

// An open difference, with or without a waiting Retry, stays visible when its
// file changes in the arr while the library lists nothing.
func TestEmptyLibraryKeepsDifferencesOfChangedFiles(t *testing.T) {
	for _, work := range []string{"mismatch", "waiting retry"} {
		for _, change := range []string{"moved", "renamed", "replaced"} {
			t.Run(work+"/"+change, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					one, open := listedTitle("radarr", 1, "One"), listedTitle("radarr", 2, "Open")
					f := newListing(t, "silo", false, []store.ArrTitle{one, open}, nil)
					f.put("movies", one)
					f.compare(t)
					if work == "waiting retry" {
						rows, err := f.db.RefreshConfirmations(t.Context())
						require.NoError(t, err)
						require.Len(t, rows, 1)
						media := dispatch.New(f.db, 24*time.Hour, zerolog.Nop(), &unreachable{}, dispatch.WithClock(f.db.RequestTime), dispatch.WithAvailability(&unreachable{}))
						require.NoError(t, media.RefreshNow(t.Context(), f.server.ID, store.UIRefreshTitleID(rows[0])))
						require.Equal(t, []string{open.Path}, f.saved(t, "movies", f.radarr).Held)
					}
					before := f.saved(t, "movies", f.radarr)
					require.Len(t, before.Rows, 1)

					switch change {
					case "moved":
						open.Path, open.Key = "/arr/Movies/Elsewhere", "/arr/Movies/Elsewhere"
						open.Files = []store.ArrFile{{Path: "/arr/Movies/Elsewhere/file.mkv", Size: 10}}
					case "renamed":
						open.Files = []store.ArrFile{{Path: "/arr/Movies/Open/renamed.mkv", Size: 10}}
					case "replaced":
						open.Files = []store.ArrFile{{Path: open.Files[0].Path, Size: 999}}
					}
					f.movies = []store.ArrTitle{one, open}
					cards := f.cards["movies"]
					f.cards["movies"] = nil
					for range 2 {
						f.compare(t)
						during := f.saved(t, "movies", f.radarr)
						require.Equal(t, before.Rows, during.Rows)
						require.Equal(t, before.Held, during.Held)
						require.Empty(t, during.Pending)
					}

					f.cards["movies"] = cards
					f.compare(t)
					got := f.saved(t, "movies", f.radarr)
					require.Equal(t, before.Held, got.Held)
					if work == "waiting retry" && change != "moved" {
						require.Empty(t, got.Pending, "the waiting Retry covers the changed file")
						require.Len(t, got.Rows, 1)
						require.Equal(t, store.ConfirmationMismatch, got.Rows[0].State)
						return
					}
					require.Equal(t, []string{open.Path}, got.Pending, "the changed file is still missing")
				})
			})
		}
	}
}

// An arr can still list a file without its size. That settles no difference.
func TestEmptyLibraryKeepsDifferencesOfUnmeasuredFiles(t *testing.T) {
	for _, empty := range []bool{false, true} {
		t.Run(fmt.Sprintf("empty %t", empty), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				one, resized := listedTitle("radarr", 1, "One"), listedTitle("radarr", 2, "Resized")
				f := newListing(t, "silo", false, []store.ArrTitle{one, resized}, nil)
				listed := resized
				listed.Files = []store.ArrFile{{Path: resized.Files[0].Path, Size: 20}}
				f.put("movies", one, listed)
				f.compare(t)
				require.Equal(t, []string{resized.Path}, rowFolders(f.saved(t, "movies", f.radarr).Rows))

				resized.Files = []store.ArrFile{{Path: resized.Files[0].Path}}
				f.movies = []store.ArrTitle{one, resized}
				if empty {
					f.cards["movies"] = nil
				}
				for range 2 {
					f.compare(t)
					got := f.saved(t, "movies", f.radarr)
					require.Equal(t, []string{resized.Path}, rowFolders(got.Rows))
					require.Empty(t, got.Pending)
				}
			})
		})
	}
}

// A file the arr no longer has leaves no difference to wait for, whatever else
// the show still has. A file in a new folder of the show may still be missing.
func TestEmptyLibraryFollowsTheFilesOfAShow(t *testing.T) {
	for _, kind := range []string{"silo", "plex"} {
		for _, tc := range []struct {
			name            string
			before, arrived []string // The show's other files at each normal comparison.
			listed          []string
			after           []string // All the show has once the library lists nothing.
			want            []string
		}{
			{"removed beside a listed file of its season", []string{"Season 1/2.mkv"}, nil, []string{"Season 1/2.mkv"}, []string{"Season 1/2.mkv"}, nil},
			{"removed beside a missing season", []string{"Season 2/1.mkv"}, nil, nil, []string{"Season 2/1.mkv"}, []string{"Season 2"}},
			{"removed after another file arrived", nil, []string{"Season 1/2.mkv"}, []string{"Season 1/2.mkv"}, []string{"Season 1/2.mkv"}, nil},
			{"season folder renamed", []string{"Season 2/1.mkv"}, nil, []string{"Season 2/1.mkv"}, []string{"Season 2/1.mkv", "S01/1.mkv"}, []string{"Season 1"}},
		} {
			t.Run(kind+"/"+tc.name, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					show, other := listedTitle("sonarr", 1, "Show"), listedTitle("sonarr", 2, "Other")
					missing := show.Files[0]
					with := func(names []string, files ...store.ArrFile) store.ArrTitle {
						title := show
						for _, name := range names {
							files = append(files, store.ArrFile{Path: show.Path + "/" + name, Size: 20})
						}
						title.Files = files
						return title
					}
					f := newListing(t, kind, false, nil, []store.ArrTitle{with(tc.before, missing), other})
					f.put("tv", other)
					f.compare(t)
					for i, name := range tc.listed {
						file := with([]string{name})
						file.Name = fmt.Sprint("Listed ", i)
						f.put("tv", file)
					}
					f.series[0] = with(append(slices.Clone(tc.before), tc.arrived...), missing)
					f.compare(t)
					require.Contains(t, rowFolders(f.saved(t, "tv", f.sonarr).Rows), path.Dir(missing.Path))
					want := make([]string, 0, len(tc.want))
					for _, season := range tc.want {
						want = append(want, show.Path+"/"+season)
					}

					f.series[0] = with(tc.after)
					f.cards["tv"] = nil
					for range 2 {
						f.compare(t)
						require.ElementsMatch(t, want, rowFolders(f.saved(t, "tv", f.sonarr).Rows))
						require.Empty(t, f.saved(t, "tv", f.sonarr).Pending)
						require.Empty(t, f.saved(t, "tv", f.sonarr).Held)
					}
				})
			})
		}
	}
}

// A library or arr that never listed a file is no fault. Its first files are
// recorded like a first comparison, and later differences are repaired.
func TestFirstFilesAfterEmptyAnswersAreStateOnly(t *testing.T) {
	for _, late := range []string{"library", "arr"} {
		t.Run(late, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				one, two, three, four := listedTitle("radarr", 1, "One"), listedTitle("radarr", 2, "Two"), listedTitle("radarr", 3, "Three"), listedTitle("radarr", 4, "Four")
				resized := listedTitle("radarr", 5, "Resized")
				var movies []store.ArrTitle
				if late == "library" {
					movies = []store.ArrTitle{one, two}
				}
				f := newListing(t, "silo", false, movies, nil)
				if late == "arr" {
					f.put("movies", one, two, resized)
					resized.Files = []store.ArrFile{{Path: resized.Files[0].Path, Size: 11}}
				}
				for range 2 {
					f.compare(t)
					for _, gap := range f.gaps(t) {
						require.False(t, gap.ListedBefore)
					}
					got := f.saved(t, "movies", f.radarr)
					require.Empty(t, got.Pending)
					require.Empty(t, got.Held)
					require.Empty(t, got.Rows)
				}
				if late == "library" {
					f.put("movies", one)
				} else {
					f.movies = []store.ArrTitle{one, three, resized}
				}
				f.compare(t)
				got := f.saved(t, "movies", f.radarr)
				require.Empty(t, got.Pending)
				require.Empty(t, got.Held)
				differences := []string{two.Path}
				if late == "arr" {
					differences = []string{two.Path, three.Path, resized.Path}
				}
				require.ElementsMatch(t, differences, rowFolders(got.Rows), "the first files leave their differences on record")
				f.movies = append(f.movies, four)
				f.compare(t)
				got = f.saved(t, "movies", f.radarr)
				require.Equal(t, []string{four.Path}, got.Pending)
				require.Empty(t, got.Held)
			})
		})
	}
}

// An arr's own inventory arrives before its first comparison. That is no earlier
// comparison, so its first files are still recorded without refreshes.
func TestFirstFilesAfterAnEmptyFirstComparisonAreStateOnly(t *testing.T) {
	for _, server := range []string{"silo", "plex"} {
		for _, second := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/second arr %t", server, second), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					one, two, missing, later := listedTitle("radarr", 1, "One"), listedTitle("radarr", 2, "Two"), listedTitle("radarr", 3, "Missing"), listedTitle("radarr", 4, "Later")
					stored, all := []store.ArrTitle{two, missing}, []store.ArrTitle{two, missing, later}
					first := stored
					if second {
						first = []store.ArrTitle{one}
					}
					f := newListing(t, server, false, first, nil)
					list := func(titles ...store.ArrTitle) { f.movies = titles }
					arr := f.radarr
					f.put("movies", one, two)
					if second {
						f.compare(t)
						var err error
						arr, err = f.db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Refreshes: true}, Kind: "radarr", URL: "http://second.test"}, "radarr-key")
						require.NoError(t, err)
						require.NoError(t, f.db.SaveArrPoll(t.Context(), arr, f.now, nil, stored, true))
						list = func(titles ...store.ArrTitle) { f.extra["second.test"] = titles }
					}
					before := f.saved(t, "movies", arr)
					list()
					for range 2 {
						f.compare(t)
						require.Contains(t, f.gaps(t), store.CompareGap{ConnectionID: arr.ID, Expected: true})
					}
					list(stored...)
					f.compare(t)
					got := f.saved(t, "movies", arr)
					require.Equal(t, before.Pending, got.Pending)
					require.Equal(t, before.Held, got.Held)
					require.Contains(t, rowFolders(got.Rows), missing.Path)

					list(all...)
					f.compare(t)
					require.Equal(t, []string{later.Path}, f.saved(t, "movies", arr).Pending)
				})
			})
		}
	}
}

// A pause does not undo that an arr was compared before. A replaced arr was not.
func TestEmptyListAfterAPauseKeepsTheArrsHistory(t *testing.T) {
	for _, kind := range []string{"radarr", "sonarr"} {
		for _, replaced := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/replaced %t", kind, replaced), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					movies := []store.ArrTitle{listedTitle("radarr", 1, "One"), listedTitle("radarr", 2, "Two")}
					series := []store.ArrTitle{listedTitle("sonarr", 1, "One"), listedTitle("sonarr", 2, "Two")}
					f := newListing(t, "silo", false, movies, series)
					f.put("movies", movies...)
					f.put("tv", series...)
					library, arr, list, titles := "movies", f.radarr, &f.movies, movies
					if kind == "sonarr" {
						library, arr, list, titles = "tv", f.sonarr, &f.series, series
					}
					pause := func(paused bool) {
						settings, err := f.db.GroupSettings(t.Context())
						require.NoError(t, err)
						settings.Settings.Connections[arr.ID] = groups.Uses{Refreshes: true, Paused: paused}
						require.NoError(t, f.db.SaveGroupSettings(t.Context(), settings, settings.Settings))
					}
					f.compare(t)
					pause(true)
					for range 2 {
						f.compare(t)
						require.Contains(t, f.gaps(t), store.CompareGap{ConnectionID: arr.ID, ListedBefore: true})
					}
					if replaced {
						arr.URL = "https://" + kind + ".test"
						var err error
						arr, err = f.db.UpdateConnection(t.Context(), arr, nil)
						require.NoError(t, err)
					}
					pause(false)
					if replaced {
						require.NoError(t, f.db.SaveArrPoll(t.Context(), arr, f.now, nil, titles, true))
					}
					*list = nil
					f.compare(t)
					require.Contains(t, f.gaps(t), store.CompareGap{ConnectionID: arr.ID, ListedBefore: !replaced, Expected: true})

					*list = titles
					f.cards[library] = f.cards[library][:1]
					f.compare(t)
					got := f.saved(t, library, arr)
					if replaced {
						require.Empty(t, got.Pending)
						require.Len(t, got.Rows, 1)
						return
					}
					require.Empty(t, got.Rows)
					require.Len(t, got.Pending, 1)
				})
			})
		}
	}
}

func rowFolders(rows []store.RefreshConfirmation) []string {
	folders := make([]string, 0, len(rows))
	for _, row := range rows {
		folders = append(folders, row.Folder)
	}
	return folders
}

// An arr's first import queues its own refresh, which a comparison leaves alone.
func TestFirstImportKeepsItsRefresh(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		one, two := listedTitle("radarr", 1, "One"), listedTitle("radarr", 2, "Two")
		f := newListing(t, "silo", false, nil, nil)
		f.put("movies", one)
		f.compare(t)
		f.compare(t)
		f.now = f.now.Add(time.Minute)
		event := store.ArrEvent{Type: "downloadFolderImported", Date: f.now, TitleID: two.ID, TitleKey: two.Key, HistoryID: 1, Payload: []byte(`{"data":{"importedPath":"` + two.Files[0].Path + `"}}`)}
		f.movies = []store.ArrTitle{two}
		require.NoError(t, f.db.SaveArrPoll(t.Context(), f.radarr, f.now, []store.ArrEvent{event}, f.movies, false))
		before, err := f.db.PendingRefreshes(t.Context())
		require.NoError(t, err)
		require.Len(t, before, 1)
		require.False(t, before[0].CompareOnly)
		for range 2 {
			f.compare(t)
			after, err := f.db.PendingRefreshes(t.Context())
			require.NoError(t, err)
			require.Equal(t, before, after)
		}
	})
}

// The owner removed every movie. Radarr's own removals say so, which ends the
// notice without anyone listing a file again.
func TestRemovalsExplainEmptyLists(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		one, two := listedTitle("radarr", 1, "One"), listedTitle("radarr", 2, "Two")
		f := newListing(t, "silo", false, []store.ArrTitle{one, two}, nil)
		f.put("movies", one, two)
		f.compare(t)
		f.cards["movies"] = nil
		f.compare(t)
		require.Contains(t, f.gaps(t), store.CompareGap{ConnectionID: f.server.ID, LibraryID: "movies", ListedBefore: true, Expected: true})

		events := make([]store.ArrEvent, 0, 2)
		for i, title := range []store.ArrTitle{one, two} {
			events = append(events, store.ArrEvent{Type: "movieFileDeleted", Date: f.now, TitleID: title.ID, TitleKey: title.Key, HistoryID: int64(i + 1), Payload: []byte(`{"data":{"deletedPath":"` + title.Files[0].Path + `"}}`)})
		}
		require.NoError(t, f.db.SaveArrPoll(t.Context(), f.radarr, f.now, events, withoutFiles(f.movies), false))
		removals := f.saved(t, "movies", f.radarr).Pending
		require.Len(t, removals, 2, "each removal still queues its refresh")
		f.movies = nil
		f.compare(t)
		require.ElementsMatch(t, []store.CompareGap{{ConnectionID: f.radarr.ID, ListedBefore: true}, {ConnectionID: f.sonarr.ID}, {ConnectionID: f.server.ID, LibraryID: "movies", ListedBefore: true}, {ConnectionID: f.server.ID, LibraryID: "tv"}}, f.gaps(t))
		got := f.saved(t, "movies", f.radarr)
		require.Equal(t, removals, got.Pending)
		require.Empty(t, got.Files, "nothing needs the last list any more")

		three, four := listedTitle("radarr", 3, "Three"), listedTitle("radarr", 4, "Four")
		f.movies = []store.ArrTitle{three, four}
		f.put("movies", three)
		f.compare(t)
		require.ElementsMatch(t, append(removals, four.Path), f.saved(t, "movies", f.radarr).Pending, "both lists were in use before, so this is no first comparison")
	})
}

// Without its mapping no arr file belongs to the library. That is no proof that
// the library was never in use.
func TestEmptyLibraryKeepsItsHistoryThroughMappingEdits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		one, two := listedTitle("radarr", 1, "One"), listedTitle("radarr", 2, "Two")
		f := newListing(t, "silo", false, []store.ArrTitle{one, two}, nil)
		f.put("movies", one, two)
		f.compare(t)
		mapping := f.server.Mapping
		remap := func(mapping store.PathMapping) {
			f.server.Mapping = mapping
			var err error
			f.server, err = f.db.UpdateConnection(t.Context(), f.server, nil)
			require.NoError(t, err)
		}
		movies := func(expected bool) store.CompareGap {
			return store.CompareGap{ConnectionID: f.server.ID, LibraryID: "movies", ListedBefore: true, Expected: expected}
		}
		f.cards["movies"] = nil
		remap(store.PathMapping{})
		f.compare(t)
		require.Contains(t, f.gaps(t), movies(false))
		remap(mapping)
		f.compare(t)
		require.Contains(t, f.gaps(t), movies(true))
		f.put("movies", one)
		f.compare(t)
		require.Equal(t, []string{two.Path}, f.saved(t, "movies", f.radarr).Pending)
	})
}

// accepting is a media server that takes every refresh.
type accepting struct{}

func (*accepting) Available(context.Context, store.Connection) (bool, error)    { return true, nil }
func (*accepting) RecordRefresh(context.Context, store.Connection, error) error { return nil }
func (*accepting) RoundTrip(r *http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader("{}")), Request: r}, nil
}

type unreachable struct{ accepting }

func (*unreachable) Available(context.Context, store.Connection) (bool, error) { return false, nil }

// Work that lands while an empty answer is being read keeps its own result.
func TestEmptyAnswerOverlapsOtherWork(t *testing.T) {
	for _, empty := range []string{"library", "arr", "arr titles without files"} {
		for _, work := range []string{"confirmation pass", "import", "retry"} {
			t.Run(work+"/"+empty, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					one, two, open := listedTitle("radarr", 1, "One"), listedTitle("radarr", 2, "Two"), listedTitle("radarr", 3, "Open")
					f := newListing(t, "silo", false, []store.ArrTitle{one, two, open}, nil)
					f.put("movies", one, two)
					f.compare(t)
					imported := func(id int64) {
						event := store.ArrEvent{Type: "downloadFolderImported", Date: f.now, TitleID: one.ID, TitleKey: one.Key, HistoryID: id, Payload: []byte(`{"data":{"importedPath":"` + one.Files[0].Path + `"}}`)}
						require.NoError(t, f.db.SaveArrPoll(t.Context(), f.radarr, f.now, []store.ArrEvent{event}, []store.ArrTitle{one, two, open}, false))
					}
					var landed saved
					switch work {
					case "confirmation pass":
						imported(1)
						pending, err := f.db.PendingRefreshFolder(t.Context(), one.Path)
						require.NoError(t, err)
						targets, err := f.db.RefreshTargets(t.Context(), f.server, one.Path, pending)
						require.NoError(t, err)
						require.NoError(t, f.db.RecordRefreshSent(t.Context(), f.server, targets, f.now, false))
						require.NoError(t, f.db.CompleteRefresh(t.Context(), pending, []store.Connection{f.server}))
						f.during = func() {
							due, err := f.db.PendingConfirmations(t.Context())
							require.NoError(t, err)
							require.Len(t, due, 1)
							next := due[0]
							next.Seen = []store.ArrFile{{Path: "/media/Movies/One/file.mkv", Size: 10}}
							next.MarkConfirmed(f.now)
							changed, err := f.db.AdvanceConfirmation(t.Context(), due[0], next)
							require.NoError(t, err)
							require.True(t, changed)
						}
					case "import":
						f.during = func() {
							one.Files[0].Size = 11
							imported(1)
						}
					case "retry":
						f.during = func() {
							rows, err := f.db.RefreshConfirmations(t.Context())
							require.NoError(t, err)
							require.Len(t, rows, 1)
							media := dispatch.New(f.db, 24*time.Hour, zerolog.Nop(), &accepting{}, dispatch.WithClock(f.db.RequestTime), dispatch.WithAvailability(&accepting{}))
							require.NoError(t, media.RefreshNow(t.Context(), f.server.ID, store.UIRefreshTitleID(rows[0])))
						}
					}
					act := f.during
					f.during = func() { act(); landed = f.saved(t, "movies", f.radarr) }
					switch empty {
					case "library":
						f.cards["movies"] = nil
					case "arr":
						f.movies = nil
					default:
						f.movies = withoutFiles(f.movies)
					}
					f.now = f.now.Add(time.Hour)
					err := f.service.Server(t.Context(), f.server.ID)
					if work == "import" {
						require.ErrorIs(t, err, store.ErrArrPollStale)
						require.Len(t, landed.Pending, 1)
					} else {
						require.NoError(t, err)
					}
					require.NotEmpty(t, landed.Rows)
					require.Equal(t, landed, f.saved(t, "movies", f.radarr))
					f.compare(t)
					require.Equal(t, landed, f.saved(t, "movies", f.radarr))
				})
			})
		}
	}
}
