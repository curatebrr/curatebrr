// SPDX-License-Identifier: GPL-2.0-or-later

package webui_test

import (
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
)

type confirmedTitle struct {
	fixture
	title store.ArrTitle
}

const (
	confirmedOne = "/Media/Test/one.mkv"
	confirmedTwo = "/Media/Test/two.mkv"
)

func confirmed(t *testing.T, kind string) *confirmedTitle {
	t.Helper()
	return delivered(t, kind, func(r *store.RefreshConfirmation, at time.Time) {
		r.Seen = r.Title.Files
		r.MarkConfirmed(at)
	})
}

// delivered records a refresh for the title's two files and its last pass.
func delivered(t *testing.T, kind string, pass func(*store.RefreshConfirmation, time.Time)) *confirmedTitle {
	t.Helper()
	ctx := t.Context()
	f := &confirmedTitle{fixture: setup(t, "radarr")}
	f.at = f.db.RequestTime()
	if kind != "plex" {
		var err error
		require.NoError(t, f.db.DeleteConnection(ctx, f.server.ID))
		f.server, err = f.db.CreateConnection(ctx, store.Connection{Uses: &groups.Uses{Refreshes: true}, Kind: kind, Name: kind, URL: "http://" + kind,
			Libraries: f.server.Libraries, SelectedLibraries: f.server.SelectedLibraries}, "secret")
		require.NoError(t, err)
	}
	f.title = store.ArrTitle{ID: 1, Key: "/Media/Test", Path: "/Media/Test", Name: "Test", ExternalID: "tmdb:42",
		Files: []store.ArrFile{{Path: confirmedOne, Size: 12}, {Path: confirmedTwo, Size: 20}}}
	event := store.ArrEvent{Type: "downloadFolderImported", Date: f.at, TitleID: 1, TitleKey: f.title.Key, HistoryID: 1, Payload: []byte(`{"data":{"importedPath":"/Media/Test/one.mkv"}}`)}
	require.NoError(t, f.db.SaveArrPoll(ctx, f.source, f.at, []store.ArrEvent{event}, []store.ArrTitle{f.title}, false))
	pending, err := f.db.PendingRefreshFolder(ctx, f.title.Path)
	require.NoError(t, err)
	targets, err := f.db.RefreshTargets(ctx, f.server, f.title.Path, pending)
	require.NoError(t, err)
	require.Len(t, targets, 1)
	pass(&targets[0], f.at.Add(time.Minute).UTC())
	require.NoError(t, f.db.RecordRefreshSent(ctx, f.server, targets, f.at, false))
	require.NoError(t, f.db.CompleteRefresh(ctx, pending, []store.Connection{f.server}))
	return f
}

func (f *confirmedTitle) reportOnly(t *testing.T, enabled bool) {
	t.Helper()
	settings, err := f.db.GroupSettings(t.Context())
	require.NoError(t, err)
	settings.Settings.Groups[groups.Refreshes].Options[groups.ReportOnly] = enabled
	require.NoError(t, f.db.SaveGroupSettings(t.Context(), settings, settings.Settings))
}

func (f *confirmedTitle) editLibraries(t *testing.T) {
	t.Helper()
	previous := f.server.Revision
	f.server.Libraries = append(slices.Clone(f.server.Libraries), store.Library{ID: "extra" + previous, Name: "Extra", Paths: []string{"/Extra"}})
	var err error
	f.server, err = f.db.UpdateConnection(t.Context(), f.server, nil)
	require.NoError(t, err)
	require.NotEqual(t, previous, f.server.Revision)
}

// compare saves a complete catalog holding the named files.
func (f *confirmedTitle) compare(t *testing.T, after time.Duration, present ...string) {
	t.Helper()
	source := store.CompareSource{Titles: []store.ArrTitle{f.title}}
	var files []store.LibraryFile
	miss := store.RefreshConfirmation{Origin: "compare", LibraryID: "library", ServerID: f.server.ID, ServerRevision: f.server.Revision, ConnectionID: f.source.ID, SourceKind: "radarr",
		TitleID: f.title.ID, Title: f.title, Folder: f.title.Path, Difference: store.ProvenMissing, State: store.ConfirmationMismatch, TargetRevision: "compare", FinishedAt: f.at.Add(after).UTC()}
	for _, file := range f.title.Files {
		if slices.Contains(present, file.Path) {
			files = append(files, store.LibraryFile{LibraryID: "library", Path: file.Path, Size: file.Size})
		} else {
			miss.Expected = append(miss.Expected, file)
		}
	}
	var differences []store.RefreshConfirmation
	if len(miss.Expected) > 0 {
		differences = append(differences, miss)
	}
	f.save(t, after, source, files, differences...)
}

func (f *confirmedTitle) save(t *testing.T, after time.Duration, source store.CompareSource, files []store.LibraryFile, differences ...store.RefreshConfirmation) {
	t.Helper()
	var err error
	source.Connection = f.source
	// Another title keeps both answers from being empty.
	other := store.ArrFile{Path: "/Media/Other/other.mkv", Size: 5}
	source.Titles = append(slices.Clone(source.Titles), store.ArrTitle{ID: 2, Key: "/Media/Other", Path: "/Media/Other", Name: "Other", Files: []store.ArrFile{other}})
	files = append(slices.Clone(files), store.LibraryFile{LibraryID: "library", Path: other.Path, Size: other.Size})
	source.Before, err = f.db.ArrTitles(t.Context(), f.source.ID)
	require.NoError(t, err)
	source.Results, err = f.db.DispatchedResults(t.Context(), f.server.ID, f.source.ID)
	require.NoError(t, err)
	require.NoError(t, f.db.SaveLibraryCompare(t.Context(), f.server, []store.CompareSource{source}, files, differences, false, f.at.Add(after), "", nil, ""))
}

// shows checks the owner's Activity, Mismatches and title page.
func (f *confirmedTitle) shows(t *testing.T, state string) {
	t.Helper()
	var list activity
	f.get(t, "/ui/activity", &list)
	require.Len(t, list.Items, 1)
	require.Equal(t, state, list.Items[0].State)
	var detail struct{ Rows []struct{ State string } }
	f.get(t, "/titles/movie/42/refresh", &detail)
	require.Len(t, detail.Rows, 1)
	require.Equal(t, state, detail.Rows[0].State)
	var issues struct {
		Items []struct {
			Title    string
			Expected []store.ArrFile
		}
	}
	f.get(t, "/mismatches", &issues)
	if state != "Mismatch" {
		require.Empty(t, issues.Items)
		return
	}
	require.Len(t, issues.Items, 1)
	require.Equal(t, "Test", issues.Items[0].Title)
	require.NotEmpty(t, issues.Items[0].Expected)
}

// logs checks that the first confirmation stays in Activity's event log and,
// under the current library settings, in the title page's.
func (f *confirmedTitle) logs(t *testing.T, current bool) {
	t.Helper()
	type entry struct {
		ID, State  string
		OccurredAt time.Time
	}
	var list activity
	f.get(t, "/ui/activity", &list)
	require.Len(t, list.Items, 1)
	routes := []string{"/activity/" + list.Items[0].ID + "/events"}
	if current {
		routes = append(routes, "/titles/movie/42/refresh")
	}
	for _, route := range routes {
		var log struct{ Events []entry }
		f.get(t, route, &log)
		ids := map[string]bool{}
		var sent, first bool
		for _, event := range log.Events {
			require.False(t, ids[event.ID], "%s repeats %s", route, event.ID)
			ids[event.ID] = true
			sent = sent || event.State == "Refresh sent" && event.OccurredAt.Equal(f.at)
			first = first || event.State == "Confirmed" && event.OccurredAt.Equal(f.at.Add(time.Minute))
		}
		require.True(t, sent, "%s lost the refresh: %v", route, log.Events)
		require.True(t, first, "%s lost the confirmation: %v", route, log.Events)
	}
}

func (f *confirmedTitle) idle(t *testing.T) {
	t.Helper()
	pending, err := f.db.PendingRefreshes(t.Context())
	require.NoError(t, err)
	require.Empty(t, pending)
	held, err := f.db.HeldRefreshes(t.Context())
	require.NoError(t, err)
	require.Empty(t, held)
	passes, err := f.db.PendingConfirmations(t.Context())
	require.NoError(t, err)
	require.Empty(t, passes)
}

func TestReportOnlyShowsConfirmedFileThatDisappears(t *testing.T) {
	for _, kind := range []string{"plex", "silo"} {
		for _, edited := range []bool{false, true} {
			t.Run(kind+map[bool]string{true: "/after library edit"}[edited], func(t *testing.T) {
				f := confirmed(t, kind)
				original, err := f.db.RefreshConfirmations(t.Context())
				require.NoError(t, err)
				f.shows(t, "Confirmed")
				f.reportOnly(t, true)
				if edited {
					f.editLibraries(t)
				}
				for i := range 2 {
					f.compare(t, time.Duration(10+i)*time.Minute, confirmedOne)
					f.shows(t, "Mismatch")
					f.logs(t, true)
					f.idle(t)
				}
				f.compare(t, 20*time.Minute)
				f.shows(t, "Mismatch")
				f.compare(t, 30*time.Minute, confirmedOne, confirmedTwo)
				f.shows(t, "Confirmed")
				f.logs(t, true)
				f.idle(t)
				restored, err := f.db.RefreshConfirmations(t.Context())
				require.NoError(t, err)
				if edited {
					require.Equal(t, f.server.Revision, restored[0].ServerRevision)
					require.Equal(t, "compare", restored[0].Origin, "the comparison is the source of the new confirmation")
					require.Equal(t, original[0].FinishedAt, restored[0].ConfirmedAt(f.title.Files[0]))
				} else {
					require.Equal(t, original, restored)
				}
				if edited {
					f.compare(t, 35*time.Minute, confirmedOne, confirmedTwo)
					f.shows(t, "Confirmed")
					f.editLibraries(t)
				}
				f.compare(t, 40*time.Minute, confirmedTwo)
				f.shows(t, "Mismatch")
				f.logs(t, true)
				f.compare(t, 50*time.Minute, confirmedOne, confirmedTwo)
				f.shows(t, "Confirmed")
				f.logs(t, true)
				f.idle(t)
			})
		}
	}
}

// An unreadable title or size proves nothing in either direction.
func TestReportOnlyInconclusiveReadIsNeitherMissNorMatch(t *testing.T) {
	unreadable := func(f *confirmedTitle) store.CompareSource {
		title := f.title
		title.Files, title.FilesUnavailable = nil, true
		return store.CompareSource{Titles: []store.ArrTitle{title}}
	}
	unsized := func(f *confirmedTitle) store.CompareSource {
		unknown := map[store.ArrFile]string{}
		for _, file := range f.title.Files {
			unknown[file] = file.Path
		}
		return store.CompareSource{Titles: []store.ArrTitle{f.title}, Inconclusive: map[int64]map[store.ArrFile]string{f.title.ID: unknown}}
	}
	for _, tc := range []struct {
		name, afterMiss string
		read            func(*confirmedTitle) store.CompareSource
	}{
		{"unreadable title", "Mismatch", unreadable},
		{"file present without a size", "Unknown", unsized},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := confirmed(t, "plex")
			f.reportOnly(t, true)
			files := []store.LibraryFile{{LibraryID: "library", Path: confirmedOne}, {LibraryID: "library", Path: confirmedTwo}}
			f.save(t, 10*time.Minute, tc.read(f), files)
			f.shows(t, "Confirmed")
			f.compare(t, 20*time.Minute)
			f.shows(t, "Mismatch")
			f.save(t, 30*time.Minute, tc.read(f), files)
			f.shows(t, tc.afterMiss)
			f.compare(t, 40*time.Minute, confirmedOne, confirmedTwo)
			f.shows(t, "Confirmed")
			f.idle(t)
		})
	}
}

// One file is back, but its sibling cannot be measured, so neither is missing.
func TestReportOnlyMissWithUnmeasuredSiblingIsUnknown(t *testing.T) {
	for _, kind := range []string{"plex", "silo"} {
		t.Run(kind, func(t *testing.T) {
			f := confirmed(t, kind)
			f.reportOnly(t, true)
			f.compare(t, 10*time.Minute, confirmedOne)
			f.shows(t, "Mismatch")
			source := store.CompareSource{Titles: []store.ArrTitle{f.title}, Inconclusive: map[int64]map[store.ArrFile]string{f.title.ID: {f.title.Files[0]: confirmedOne}}}
			f.save(t, 20*time.Minute, source, []store.LibraryFile{{LibraryID: "library", Path: confirmedOne}, {LibraryID: "library", Path: confirmedTwo, Size: 20}})
			f.shows(t, "Unknown")
			f.logs(t, true)
			source.Inconclusive = map[int64]map[store.ArrFile]string{f.title.ID: {f.title.Files[1]: confirmedTwo}}
			f.save(t, 25*time.Minute, source, []store.LibraryFile{{LibraryID: "library", Path: confirmedOne, Size: 12}, {LibraryID: "library", Path: confirmedTwo}})
			f.shows(t, "Unknown")
			f.compare(t, 30*time.Minute, confirmedOne, confirmedTwo)
			f.shows(t, "Confirmed")
			f.idle(t)
		})
	}
}

func TestReplacedConfirmationFollowsItsOption(t *testing.T) {
	for _, tc := range []struct {
		off                  groups.Option
		state, shown, hidden string
	}{
		{groups.Confirmation, "Mismatch", "Mismatch", "Confirmed"},
		{groups.Comparison, "Unknown", "Confirmed", "Mismatch"},
	} {
		t.Run(string(tc.off)+" off", func(t *testing.T) {
			f := confirmed(t, "plex")
			f.reportOnly(t, true)
			f.compare(t, 10*time.Minute)
			settings, err := f.db.GroupSettings(t.Context())
			require.NoError(t, err)
			settings.Settings.Groups[groups.Refreshes].Options[tc.off] = false
			require.NoError(t, f.db.SaveGroupSettings(t.Context(), settings, settings.Settings))
			f.shows(t, tc.state)
			var list activity
			f.get(t, "/ui/activity", &list)
			require.Len(t, list.Items, 1)
			for _, route := range []string{"/activity/" + list.Items[0].ID + "/events", "/titles/movie/42/refresh"} {
				var log struct{ Events []struct{ State string } }
				f.get(t, route, &log)
				require.Contains(t, log.Events, struct{ State string }{tc.shown}, route)
				require.NotContains(t, log.Events, struct{ State string }{tc.hidden}, route)
			}
		})
	}
}

// An older Plex confirmation can lack sizes, so it never proved a match.
func TestReplacedUnmeasuredConfirmationIsUnknownInBothLogs(t *testing.T) {
	f := confirmed(t, "plex")
	rows, err := f.db.RefreshConfirmations(t.Context())
	require.NoError(t, err)
	unmeasured := rows[0]
	unmeasured.Seen = []store.ArrFile{{Path: confirmedOne}, {Path: confirmedTwo}}
	event := store.ArrEvent{Type: "downloadFolderImported", Date: f.at, TitleID: 1, TitleKey: f.title.Key, HistoryID: 2, Payload: []byte(`{"data":{"importedPath":"/Media/Test/one.mkv"}}`)}
	require.NoError(t, f.db.SaveArrPoll(t.Context(), f.source, f.at, []store.ArrEvent{event}, []store.ArrTitle{f.title}, false))
	pending, err := f.db.PendingRefreshFolder(t.Context(), f.title.Path)
	require.NoError(t, err)
	targets, err := f.db.RefreshTargets(t.Context(), f.server, f.title.Path, pending)
	require.NoError(t, err)
	require.Len(t, targets, 1)
	unmeasured.TargetRevision = targets[0].TargetRevision
	require.NoError(t, f.db.RecordRefreshSent(t.Context(), f.server, []store.RefreshConfirmation{unmeasured}, f.at, false))
	require.NoError(t, f.db.CompleteRefresh(t.Context(), pending, []store.Connection{f.server}))
	f.reportOnly(t, true)
	f.editLibraries(t)
	f.compare(t, 10*time.Minute)
	settings, err := f.db.GroupSettings(t.Context())
	require.NoError(t, err)
	settings.Settings.Groups[groups.Refreshes].Options[groups.Comparison] = false
	require.NoError(t, f.db.SaveGroupSettings(t.Context(), settings, settings.Settings))
	var list activity
	f.get(t, "/ui/activity", &list)
	require.NotEmpty(t, list.Items)
	for _, route := range []string{"/activity/" + list.Items[0].ID + "/events", "/titles/movie/42/refresh"} {
		var log struct{ Events []struct{ State string } }
		f.get(t, route, &log)
		require.Contains(t, log.Events, struct{ State string }{"Unknown"}, route)
		require.NotContains(t, log.Events, struct{ State string }{"Confirmed"}, route)
	}
}

func TestReportOnlyMissKeepsNormalRepair(t *testing.T) {
	for _, name := range []string{"normal mode", "report only turned off", "library edit", "renewed confirmation"} {
		t.Run(name, func(t *testing.T) {
			f := confirmed(t, "plex")
			switch name {
			case "report only turned off":
				f.reportOnly(t, true)
				f.compare(t, 10*time.Minute, confirmedOne)
				f.shows(t, "Mismatch")
				f.reportOnly(t, false)
			case "library edit":
				f.reportOnly(t, true)
				f.editLibraries(t)
				f.compare(t, 10*time.Minute, confirmedOne)
				f.shows(t, "Mismatch")
				f.reportOnly(t, false)
			case "renewed confirmation":
				f.reportOnly(t, true)
				f.editLibraries(t)
				f.compare(t, 10*time.Minute, confirmedOne)
				f.compare(t, 15*time.Minute, confirmedOne, confirmedTwo)
				f.shows(t, "Confirmed")
				f.reportOnly(t, false)
			}
			f.idle(t)
			f.compare(t, 20*time.Minute, confirmedOne)
			pending, err := f.db.PendingRefreshes(t.Context())
			require.NoError(t, err)
			require.Len(t, pending, 1, "normal comparison repairs the title itself")
			targets, err := f.db.RefreshTargets(t.Context(), f.server, f.title.Path, pending)
			require.NoError(t, err)
			require.Len(t, targets, 1)
			f.shows(t, "Waiting")
			f.logs(t, name != "library edit")
		})
	}
}

// Report only hides a waiting repair, so only a comparison can answer for the title.
func TestReportOnlyTurnedOnWhileRepairWaits(t *testing.T) {
	for _, kind := range []string{"plex", "silo"} {
		for _, renewed := range []bool{false, true} {
			t.Run(kind+map[bool]string{true: "/renewed confirmation"}[renewed], func(t *testing.T) {
				f := confirmed(t, kind)
				if renewed {
					f.reportOnly(t, true)
					f.editLibraries(t)
					f.compare(t, 10*time.Minute, confirmedOne)
					f.compare(t, 15*time.Minute, confirmedOne, confirmedTwo)
					f.reportOnly(t, false)
				}
				f.compare(t, 20*time.Minute, confirmedOne)
				f.shows(t, "Waiting")
				f.reportOnly(t, true)
				f.shows(t, "Unknown")
				f.logs(t, true)
				for i := range 2 {
					f.compare(t, time.Duration(25+i)*time.Minute, confirmedOne)
					f.shows(t, "Mismatch")
					f.logs(t, true)
				}
				f.compare(t, 30*time.Minute, confirmedOne, confirmedTwo)
				f.shows(t, "Confirmed")
				f.logs(t, true)
				f.compare(t, 35*time.Minute, confirmedOne)
				f.shows(t, "Mismatch")
				// The title page lists only its five latest events.
				f.logs(t, !renewed)

				f.reportOnly(t, false)
				pending, err := f.db.PendingRefreshes(t.Context())
				require.NoError(t, err)
				require.Len(t, pending, 1)
				require.NoError(t, f.db.CompleteRefresh(t.Context(), pending, []store.Connection{f.server}))
				f.shows(t, "Mismatch")
				f.compare(t, 40*time.Minute, confirmedOne)
				f.shows(t, "Waiting")
				f.logs(t, !renewed)
				pending, err = f.db.PendingRefreshes(t.Context())
				require.NoError(t, err)
				targets, err := f.db.RefreshTargets(t.Context(), f.server, f.title.Path, pending)
				require.NoError(t, err)
				require.Len(t, targets, 1)
				require.NoError(t, f.db.RecordRefreshSent(t.Context(), f.server, targets, f.at.Add(45*time.Minute), false))
				require.NoError(t, f.db.CompleteRefresh(t.Context(), pending, []store.Connection{f.server}))
				passes, err := f.db.PendingConfirmations(t.Context())
				require.NoError(t, err)
				require.Len(t, passes, 1)
			})
		}
	}
}

// Once the arr drops the title, no comparison can vouch for its old files.
func TestRenewedConfirmationIsHistoryAfterTitleRemoval(t *testing.T) {
	for _, tc := range []struct{ kind, gone string }{
		{"plex", "missed first"}, {"plex", "title"}, {"plex", "files"},
		{"silo", "missed first"}, {"silo", "title"}, {"silo", "files"},
	} {
		t.Run(tc.kind+"/"+tc.gone, func(t *testing.T) {
			f := confirmed(t, tc.kind)
			f.reportOnly(t, true)
			f.editLibraries(t)
			f.compare(t, 10*time.Minute, confirmedOne)
			f.compare(t, 15*time.Minute, confirmedOne, confirmedTwo)
			f.shows(t, "Confirmed")
			// Another match keeps it current.
			f.compare(t, 16*time.Minute, confirmedOne, confirmedTwo)
			f.shows(t, "Confirmed")
			unreadable := f.title
			unreadable.Files, unreadable.FilesUnavailable = nil, true
			f.save(t, 17*time.Minute, store.CompareSource{Titles: []store.ArrTitle{unreadable}}, nil)
			f.shows(t, "Confirmed")
			switch tc.gone {
			case "files":
				f.title.Files = nil
				f.compare(t, 25*time.Minute)
				f.shows(t, "Unknown")
			case "missed first":
				f.compare(t, 20*time.Minute, confirmedOne)
				f.shows(t, "Mismatch")
				f.save(t, 25*time.Minute, store.CompareSource{}, nil)
			default:
				f.save(t, 25*time.Minute, store.CompareSource{}, nil)
			}
			var list activity
			f.get(t, "/ui/activity", &list)
			require.Len(t, list.Items, 1)
			require.Equal(t, "Unknown", list.Items[0].State)
			f.logs(t, false)
			f.idle(t)
		})
	}
}

// A newer import asks about other files, so an older renewal cannot answer it.
func TestRenewedConfirmationIsHistoryAfterNewImport(t *testing.T) {
	for _, kind := range []string{"plex", "silo"} {
		for _, detached := range []bool{false, true} {
			t.Run(kind+map[bool]string{true: "/while a repair waited", false: "/after library edit"}[detached], func(t *testing.T) {
				f := confirmed(t, kind)
				if detached {
					f.compare(t, 5*time.Minute, confirmedOne)
				}
				f.reportOnly(t, true)
				if !detached {
					f.editLibraries(t)
				}
				f.compare(t, 10*time.Minute, confirmedOne)
				f.compare(t, 15*time.Minute, confirmedOne, confirmedTwo)
				f.shows(t, "Confirmed")
				current := func() bool {
					rows, err := f.db.RefreshConfirmationSnapshot(t.Context())
					require.NoError(t, err)
					require.Len(t, rows, 1)
					require.Equal(t, "compare", rows[0].Origin)
					return !rows[0].Superseded
				}
				require.True(t, current())
				f.title.Files = []store.ArrFile{{Path: confirmedOne, Size: 12}, {Path: "/Media/Test/three.mkv", Size: 30}}
				event := store.ArrEvent{Type: "downloadFolderImported", Date: f.at.Add(20 * time.Minute), TitleID: 1, TitleKey: f.title.Key, HistoryID: 2, Payload: []byte(`{"data":{"importedPath":"/Media/Test/three.mkv"}}`)}
				require.NoError(t, f.db.SaveArrPoll(t.Context(), f.source, event.Date, []store.ArrEvent{event}, []store.ArrTitle{f.title}, false))
				require.False(t, current())
				pending, err := f.db.PendingRefreshFolder(t.Context(), f.title.Path)
				require.NoError(t, err)
				targets, err := f.db.RefreshTargets(t.Context(), f.server, f.title.Path, pending)
				require.NoError(t, err)
				require.Len(t, targets, 1)
				require.NoError(t, f.db.RecordRefreshSent(t.Context(), f.server, targets, event.Date, false))
				require.NoError(t, f.db.CompleteRefresh(t.Context(), pending, []store.Connection{f.server}))
				passes, err := f.db.PendingConfirmations(t.Context())
				require.NoError(t, err)
				require.Len(t, passes, 1)
			})
		}
	}
}

// A library edit hides a pass's miss, so the next comparison has to show it.
func TestReportOnlyShowsPassMissAfterLibraryEdit(t *testing.T) {
	for _, kind := range []string{"plex", "silo"} {
		t.Run(kind, func(t *testing.T) {
			f := confirmed(t, kind)
			f.compare(t, 5*time.Minute, confirmedOne)
			pending, err := f.db.PendingRefreshes(t.Context())
			require.NoError(t, err)
			targets, err := f.db.RefreshTargets(t.Context(), f.server, f.title.Path, pending)
			require.NoError(t, err)
			require.NoError(t, f.db.RecordRefreshSent(t.Context(), f.server, targets, f.at.Add(6*time.Minute), false))
			require.NoError(t, f.db.CompleteRefresh(t.Context(), pending, []store.Connection{f.server}))
			passes, err := f.db.PendingConfirmations(t.Context())
			require.NoError(t, err)
			require.Len(t, passes, 1)
			missed := passes[0]
			missed.State, missed.Difference, missed.FinishedAt = store.ConfirmationMismatch, store.ProvenMissing, f.at.Add(7*time.Minute)
			saved, err := f.db.AdvanceConfirmation(t.Context(), passes[0], missed)
			require.NoError(t, err)
			require.True(t, saved)
			f.shows(t, "Mismatch")

			f.reportOnly(t, true)
			f.editLibraries(t)
			f.compare(t, 10*time.Minute, confirmedOne)
			f.shows(t, "Mismatch")
			f.idle(t)
			f.compare(t, 15*time.Minute, confirmedOne, confirmedTwo)
			f.shows(t, "Confirmed")
			f.compare(t, 20*time.Minute, confirmedOne)
			f.shows(t, "Mismatch")
			f.reportOnly(t, false)
			f.compare(t, 25*time.Minute, confirmedOne)
			f.shows(t, "Waiting")
		})
	}
}

// A rename is confirmed only once the server drops the old path too.
func TestRenamedFileIsNotConfirmedWhileOldPathRemains(t *testing.T) {
	const renamed = "/Media/Test/three.mkv"
	for _, kind := range []string{"plex", "silo"} {
		t.Run(kind, func(t *testing.T) {
			f := confirmed(t, kind)
			f.title.Files = []store.ArrFile{{Path: renamed, Size: 12}, {Path: confirmedTwo, Size: 20}}
			event := store.ArrEvent{Type: "movieFileRenamed", Date: f.at.Add(4 * time.Minute), TitleID: 1, TitleKey: f.title.Key, HistoryID: 2, Payload: []byte(`{"data":{"sourcePath":"/Media/Test/one.mkv","path":"/Media/Test/three.mkv"}}`)}
			require.NoError(t, f.db.SaveArrPoll(t.Context(), f.source, event.Date, []store.ArrEvent{event}, []store.ArrTitle{f.title}, false))
			pending, err := f.db.PendingRefreshes(t.Context())
			require.NoError(t, err)
			targets, err := f.db.RefreshTargets(t.Context(), f.server, f.title.Path, pending)
			require.NoError(t, err)
			require.Len(t, targets, 1)
			require.Equal(t, []string{confirmedOne}, targets[0].Absent)
			require.NoError(t, f.db.RecordRefreshSent(t.Context(), f.server, targets, event.Date, false))
			require.NoError(t, f.db.CompleteRefresh(t.Context(), pending, []store.Connection{f.server}))
			passes, err := f.db.PendingConfirmations(t.Context())
			require.NoError(t, err)
			require.Len(t, passes, 1)
			missed := passes[0]
			missed.State, missed.FinishedAt, missed.Seen = store.ConfirmationMismatch, f.at.Add(7*time.Minute), []store.ArrFile{{Path: confirmedOne, Size: 12}, {Path: confirmedTwo, Size: 20}}
			saved, err := f.db.AdvanceConfirmation(t.Context(), passes[0], missed)
			require.NoError(t, err)
			require.True(t, saved)

			f.reportOnly(t, true)
			f.editLibraries(t)
			state := func() (states []string) {
				var detail struct{ Rows []struct{ State string } }
				f.get(t, "/titles/movie/42/refresh", &detail)
				for _, row := range detail.Rows {
					states = append(states, row.State)
				}
				return states
			}
			f.compare(t, 10*time.Minute, confirmedTwo)
			require.Equal(t, []string{"Mismatch"}, state())
			both := []store.LibraryFile{{LibraryID: "library", Path: renamed, Size: 12}, {LibraryID: "library", Path: confirmedTwo, Size: 20}, {LibraryID: "library", Path: confirmedOne, Size: 12}}
			for _, after := range []time.Duration{15, 25} {
				f.save(t, after*time.Minute, store.CompareSource{Titles: []store.ArrTitle{f.title}}, both)
				require.Equal(t, []string{"Mismatch"}, state())
				f.idle(t)
				f.compare(t, (after+5)*time.Minute, renamed, confirmedTwo)
				require.Equal(t, []string{"Confirmed"}, state())
			}
			f.compare(t, 35*time.Minute, confirmedTwo)
			require.Equal(t, []string{"Mismatch"}, state())
		})
	}
}

// An added file needs its own evidence before the title counts as confirmed.
func TestRenewedConfirmationCoversAddedFile(t *testing.T) {
	added := store.ArrFile{Path: "/Media/Test/three.mkv", Size: 30}
	for _, kind := range []string{"plex", "silo"} {
		t.Run(kind, func(t *testing.T) {
			f := confirmed(t, kind)
			f.title.Files = append(slices.Clone(f.title.Files), added)
			event := store.ArrEvent{Type: "downloadFolderImported", Date: f.at.Add(5 * time.Minute), TitleID: 1, TitleKey: f.title.Key, HistoryID: 2, Payload: []byte(`{"data":{"importedPath":"/Media/Test/three.mkv"}}`)}
			require.NoError(t, f.db.SaveArrPoll(t.Context(), f.source, event.Date, []store.ArrEvent{event}, []store.ArrTitle{f.title}, false))
			pending, err := f.db.PendingRefreshes(t.Context())
			require.NoError(t, err)
			require.NoError(t, f.db.CompleteRefresh(t.Context(), pending, nil))
			state := func() store.ConfirmationState {
				var list activity
				f.get(t, "/ui/activity", &list)
				require.NotEmpty(t, list.Items)
				return store.ConfirmationState(list.Items[0].State)
			}
			f.reportOnly(t, true)
			f.editLibraries(t)
			f.compare(t, 10*time.Minute, confirmedOne, added.Path)
			require.EqualValues(t, "Mismatch", state())
			f.save(t, 15*time.Minute, store.CompareSource{Titles: []store.ArrTitle{f.title}, Inconclusive: map[int64]map[store.ArrFile]string{1: {added: added.Path}}},
				[]store.LibraryFile{{LibraryID: "library", Path: confirmedOne, Size: 12}, {LibraryID: "library", Path: confirmedTwo, Size: 20}, {LibraryID: "library", Path: added.Path}})
			require.EqualValues(t, "Unknown", state())
			f.compare(t, 20*time.Minute, confirmedOne, confirmedTwo, added.Path)
			require.EqualValues(t, "Confirmed", state())
			rows, err := f.db.RefreshConfirmations(t.Context())
			require.NoError(t, err)
			require.Len(t, rows, 1)
			covered := rows[0].Expected
			require.Equal(t, f.title.Files, covered)
			require.Equal(t, f.at.Add(time.Minute).UTC(), rows[0].ConfirmedAt(f.title.Files[0]))
			require.Equal(t, f.at.Add(20*time.Minute).UTC(), rows[0].ConfirmedAt(added))
		})
	}
}

// The owner's Retry owns the receipt until the media server answers it.
func TestOwnerRetryKeepsReplacedConfirmation(t *testing.T) {
	const renamed = "/Media/Test/three.mkv"
	for _, kind := range []string{"plex", "silo"} {
		for _, next := range []string{"old path listed", "files match", "files gone"} {
			t.Run(kind+"/"+next, func(t *testing.T) {
				f := confirmed(t, kind)
				f.title.Files = []store.ArrFile{{Path: renamed, Size: 12}, {Path: confirmedTwo, Size: 20}}
				event := store.ArrEvent{Type: "movieFileRenamed", Date: f.at.Add(4 * time.Minute), TitleID: 1, TitleKey: f.title.Key, HistoryID: 2, Payload: []byte(`{"data":{"sourcePath":"/Media/Test/one.mkv","path":"/Media/Test/three.mkv"}}`)}
				require.NoError(t, f.db.SaveArrPoll(t.Context(), f.source, event.Date, []store.ArrEvent{event}, []store.ArrTitle{f.title}, false))
				pending, err := f.db.PendingRefreshes(t.Context())
				require.NoError(t, err)
				targets, err := f.db.RefreshTargets(t.Context(), f.server, f.title.Path, pending)
				require.NoError(t, err)
				require.Len(t, targets, 1)
				require.NoError(t, f.db.RecordRefreshSent(t.Context(), f.server, targets, event.Date, false))
				require.NoError(t, f.db.CompleteRefresh(t.Context(), pending, []store.Connection{f.server}))
				passes, err := f.db.PendingConfirmations(t.Context())
				require.NoError(t, err)
				require.Len(t, passes, 1)
				confirmation := passes[0]
				confirmation.Seen = f.title.Files
				confirmation.MarkConfirmed(f.at.Add(5 * time.Minute))
				saved, err := f.db.AdvanceConfirmation(t.Context(), passes[0], confirmation)
				require.NoError(t, err)
				require.True(t, saved)

				both := []store.LibraryFile{{LibraryID: "library", Path: renamed, Size: 12}, {LibraryID: "library", Path: confirmedTwo, Size: 20}, {LibraryID: "library", Path: confirmedOne, Size: 12}}
				listed := func(after time.Duration) {
					f.save(t, after, store.CompareSource{Titles: []store.ArrTitle{f.title}}, both)
				}
				f.reportOnly(t, true)
				f.compare(t, 10*time.Minute, confirmedTwo)
				listed(15 * time.Minute)
				f.reportOnly(t, false)
				rows, err := f.db.RefreshConfirmations(t.Context())
				require.NoError(t, err)
				require.Len(t, rows, 1)
				require.Equal(t, store.OldPathPresent, rows[0].Difference)
				_, err = f.db.ResetMismatch(t.Context(), rows[0], time.Time{})
				require.NoError(t, err)

				switch next {
				case "old path listed":
					listed(20 * time.Minute)
				case "files match":
					f.compare(t, 20*time.Minute, renamed, confirmedTwo)
				default:
					f.title.Files = nil
					f.compare(t, 20*time.Minute)
				}
				rows, err = f.db.RefreshConfirmations(t.Context())
				require.NoError(t, err)
				require.Len(t, rows, 1)
				require.Equal(t, store.ConfirmationPending, rows[0].State)
				held, err := f.db.HeldRefreshes(t.Context())
				require.NoError(t, err)
				require.Len(t, held, 1)
				restored, err := f.db.RestoreManualMismatch(t.Context(), f.server, held[0])
				require.NoError(t, err)
				require.True(t, restored)
			})
		}
	}
}
