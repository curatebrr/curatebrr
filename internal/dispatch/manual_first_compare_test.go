// SPDX-License-Identifier: GPL-2.0-or-later

package dispatch_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/dispatch"
	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
)

func TestRefreshNowStartsFirstCompareMismatchConfirmation(t *testing.T) {
	for _, unknown := range []bool{false, true} {
		name := "arr known"
		if unknown {
			name = "unknown to arr"
		}
		t.Run(name, func(t *testing.T) {
			f, row, peer := firstCompareMismatch(t, unknown)
			calls := 0
			transport := dispatchTransport(func(r *http.Request) (*http.Response, error) {
				calls++
				require.Equal(t, http.MethodPost, r.Method)
				require.Equal(t, "silo.invalid", r.URL.Host)
				require.Equal(t, "/api/v2/scan", r.URL.Path)
				var body struct {
					Path string `json:"path"`
				}
				require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
				require.Equal(t, row.Folder, body.Path)
				return &http.Response{StatusCode: 202, Body: io.NopCloser(strings.NewReader(""))}, nil
			})
			f.service = dispatch.New(f.db, 2*time.Minute, zerolog.Nop(), transport,
				dispatch.WithAvailability(manualAvailable{}), dispatch.WithClock(func() time.Time { return f.now }))
			f.now = f.now.Add(5 * time.Minute)
			require.NoError(t, f.service.RefreshNow(t.Context(), row.ServerID, store.UIRefreshTitleID(row)))
			require.Equal(t, 1, calls)
			pending, err := f.db.PendingConfirmations(t.Context())
			require.NoError(t, err)
			require.Len(t, pending, 1)
			require.Equal(t, row.ServerID, pending[0].ServerID)
			require.Equal(t, row.Expected, pending[0].Expected)
			require.Equal(t, row.Absent, pending[0].Absent)
			require.Equal(t, row.ServerTitleID, pending[0].ServerTitleID)
			require.Equal(t, f.now, pending[0].FirstSentAt)
			require.Zero(t, pending[0].RetryAt)
			require.Zero(t, pending[0].FinishedAt)
			require.NoError(t, f.service.Pass(t.Context(), f.now.Add(time.Hour-time.Nanosecond)))
			require.Equal(t, 1, calls, "a full new grace interval precedes confirmation")
			assertPeerMismatch(t, f.db, peer)
		})
	}
}

func TestRefreshNowFirstCompareFatalRejectionRestoresOriginalMismatch(t *testing.T) {
	for _, unknown := range []bool{false, true} {
		name := "arr known"
		if unknown {
			name = "unknown to arr"
		}
		t.Run(name, func(t *testing.T) {
			f, row, peer := firstCompareMismatch(t, unknown)
			calls := 0
			transport := dispatchTransport(func(*http.Request) (*http.Response, error) {
				calls++
				return &http.Response{StatusCode: http.StatusForbidden, Body: io.NopCloser(strings.NewReader(""))}, nil
			})
			f.service = dispatch.New(f.db, 2*time.Minute, zerolog.Nop(), transport,
				dispatch.WithAvailability(manualAvailable{}), dispatch.WithClock(func() time.Time { return f.now }))
			require.Error(t, f.service.RefreshNow(t.Context(), row.ServerID, store.UIRefreshTitleID(row)))
			require.Equal(t, 1, calls, "the request reaches the media server before restoration")
			assertPeerMismatch(t, f.db, row)
			assertPeerMismatch(t, f.db, peer)
			pending, err := f.db.PendingConfirmations(t.Context())
			require.NoError(t, err)
			require.Empty(t, pending)
			held, err := f.db.HeldRefreshes(t.Context())
			require.NoError(t, err)
			require.Empty(t, held)
		})
	}
}

func TestReportOnlyCancelsReservedCompareRefresh(t *testing.T) {
	for _, unknown := range []bool{false, true} {
		for _, ordinary := range []bool{false, true} {
			t.Run(fmt.Sprintf("unknown to arr %t, ordinary refresh owed %t", unknown, ordinary), func(t *testing.T) {
				f, row, _ := firstCompareMismatch(t, unknown)
				server, err := f.db.Connection(t.Context(), row.ServerID)
				require.NoError(t, err)
				if ordinary {
					require.NoError(t, f.db.HoldRefresh(t.Context(), server, row.Folder, f.now))
				}
				_, err = f.db.ResetMismatch(t.Context(), row, time.Time{})
				require.NoError(t, err)
				calls := 0
				transport := dispatchTransport(func(*http.Request) (*http.Response, error) {
					calls++
					return &http.Response{StatusCode: http.StatusAccepted, Body: http.NoBody}, nil
				})
				f.now = f.now.Add(5 * time.Minute)
				f.service = dispatch.New(f.db, 2*time.Minute, zerolog.Nop(), transport,
					dispatch.WithAvailability(manualAvailable{}), dispatch.WithClock(func() time.Time { return f.now }))
				settings, err := f.db.GroupSettings(t.Context())
				require.NoError(t, err)
				settings.Settings.Groups[groups.Refreshes].Options[groups.ReportOnly] = true
				require.NoError(t, f.db.SaveGroupSettings(t.Context(), settings, settings.Settings))
				require.NoError(t, f.service.Dispatch(t.Context(), f.now))
				require.NoError(t, f.service.SendHeldNow(t.Context(), row.ServerID))
				want := 0
				if ordinary {
					want = 1
				}
				require.Equal(t, want, calls, "Report only stops the reserved repair, not a refresh the folder already owed")
				held, err := f.db.HeldRefreshes(t.Context())
				require.NoError(t, err)
				require.Empty(t, held)
				assertPeerMismatch(t, f.db, row)
			})
		}
	}
}

func TestReservedCompareRefreshStartsItsPass(t *testing.T) {
	for _, unknown := range []bool{false, true} {
		for _, during := range []string{"library edit before sending", "report only turned on while sending"} {
			t.Run(fmt.Sprintf("%s, unknown to arr %t", during, unknown), func(t *testing.T) {
				f, row, peer := firstCompareMismatch(t, unknown)
				_, err := f.db.ResetMismatch(t.Context(), row, time.Time{})
				require.NoError(t, err)
				edit := during == "library edit before sending"
				if edit {
					server, err := f.db.Connection(t.Context(), row.ServerID)
					require.NoError(t, err)
					server.Libraries = append(server.Libraries, store.Library{ID: "extra", Paths: []string{"/extra"}})
					_, err = f.db.UpdateConnection(t.Context(), server, nil)
					require.NoError(t, err)
				}
				calls := 0
				transport := dispatchTransport(func(*http.Request) (*http.Response, error) {
					calls++
					if !edit {
						settings, err := f.db.GroupSettings(t.Context())
						require.NoError(t, err)
						settings.Settings.Groups[groups.Refreshes].Options[groups.ReportOnly] = true
						require.NoError(t, f.db.SaveGroupSettings(t.Context(), settings, settings.Settings))
					}
					return &http.Response{StatusCode: http.StatusAccepted, Body: http.NoBody}, nil
				})
				f.now = f.now.Add(5 * time.Minute)
				f.service = dispatch.New(f.db, 2*time.Minute, zerolog.Nop(), transport,
					dispatch.WithAvailability(manualAvailable{}), dispatch.WithClock(func() time.Time { return f.now }))
				require.NoError(t, f.service.SendHeldNow(t.Context(), row.ServerID))
				require.Equal(t, 1, calls)
				passes, err := f.db.PendingConfirmations(t.Context())
				require.NoError(t, err)
				require.Len(t, passes, 1)
				require.Equal(t, row.ServerID, passes[0].ServerID)
				require.Equal(t, f.now, passes[0].FirstSentAt)
				held, err := f.db.HeldRefreshes(t.Context())
				require.NoError(t, err)
				require.Empty(t, held)
				assertPeerMismatch(t, f.db, peer)
			})
		}
	}
}

func TestReservedCompareRefreshSkipsDeselectedLibrary(t *testing.T) {
	f, row, peer := firstCompareMismatch(t, true)
	_, err := f.db.ResetMismatch(t.Context(), row, time.Time{})
	require.NoError(t, err)
	server, err := f.db.Connection(t.Context(), row.ServerID)
	require.NoError(t, err)
	server.Libraries = append(server.Libraries, store.Library{ID: "everything", Paths: []string{"/"}})
	server.SelectedLibraries = []string{"everything"}
	_, err = f.db.UpdateConnection(t.Context(), server, nil)
	require.NoError(t, err)
	transport := dispatchTransport(func(*http.Request) (*http.Response, error) {
		t.Error("refreshed a library the owner deselected")
		return &http.Response{StatusCode: http.StatusAccepted, Body: http.NoBody}, nil
	})
	f.now = f.now.Add(5 * time.Minute)
	f.service = dispatch.New(f.db, 2*time.Minute, zerolog.Nop(), transport,
		dispatch.WithAvailability(manualAvailable{}), dispatch.WithClock(func() time.Time { return f.now }))
	require.NoError(t, f.service.SendHeldNow(t.Context(), row.ServerID))
	passes, err := f.db.PendingConfirmations(t.Context())
	require.NoError(t, err)
	require.Empty(t, passes)
	assertPeerMismatch(t, f.db, peer)
}

func firstCompareMismatch(t *testing.T, unknown bool) (*passFixture, store.RefreshConfirmation, store.RefreshConfirmation) {
	t.Helper()
	f := newPassFixture(t)
	title := f.title()
	require.NoError(t, f.db.SaveArrPoll(t.Context(), f.source, f.now, nil, []store.ArrTitle{title}, true))
	servers, err := f.db.Connections(t.Context())
	require.NoError(t, err)
	var selected store.Connection
	for _, server := range servers {
		if server.Kind == "silo" {
			selected = server
		}
	}
	require.NotEmpty(t, selected.ID)
	peer, err := f.db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Refreshes: true}, Kind: "silo", URL: "http://peer.invalid", ProfileID: "admin",
		Libraries: []store.Library{{ID: "movies", Paths: []string{"/Movies"}}}, SelectedLibraries: []string{"movies"}}, "peer-token")
	require.NoError(t, err)
	makeObservation := func(server store.Connection) store.RefreshConfirmation {
		row := store.RefreshConfirmation{Origin: "compare", LibraryID: "movies", Difference: "missing", ServerID: server.ID,
			ServerRevision: server.Revision, ConnectionID: f.source.ID, SourceKind: "radarr", TitleID: title.ID, Title: title,
			Folder: title.Path, Expected: title.Files, State: store.ConfirmationMismatch, FinishedAt: f.now, TargetRevision: "compare"}
		if unknown {
			name := "/Movies/Unknown/unknown.mkv"
			row.Difference, row.ConnectionID, row.TitleID = "unknown to arr", server.ID, 99
			row.ServerTitleID = "unknown-native-title"
			row.Title = store.ArrTitle{ID: 99, Key: name, Name: "Unknown", Path: "/Movies/Unknown"}
			row.Folder, row.Expected, row.Absent, row.Removal = row.Title.Path, nil, []string{name}, true
			row.Seen = []store.ArrFile{{Path: name, Size: 77}}
		}
		return row
	}
	selectedRow, peerRow := makeObservation(selected), makeObservation(peer)
	for _, row := range []store.RefreshConfirmation{selectedRow, peerRow} {
		server := selected
		if row.ServerID == peer.ID {
			server = peer
		}
		before, err := f.db.ArrTitles(t.Context(), f.source.ID)
		require.NoError(t, err)
		sources := []store.CompareSource{{Connection: f.source, Titles: before, Before: before}}
		require.NoError(t, f.db.SaveLibraryCompare(t.Context(), server, sources, nil, []store.RefreshConfirmation{row}, true, f.now, f.now.Format(time.DateOnly), nil, ""))
		// Unchanged later compares preserve the first-run terminal observation.
		require.NoError(t, f.db.SaveLibraryCompare(t.Context(), server, sources, nil, []store.RefreshConfirmation{row}, false, f.now, f.now.Format(time.DateOnly), nil, ""))
		targets, err := f.db.RefreshTargets(t.Context(), server, row.Folder, nil)
		require.NoError(t, err)
		require.Empty(t, targets, "the real first-compare path has not created a refresh target")
	}
	return f, selectedRow, peerRow
}

func assertPeerMismatch(t *testing.T, db *store.Store, expected store.RefreshConfirmation) {
	t.Helper()
	rows, err := db.RefreshConfirmations(t.Context())
	require.NoError(t, err)
	for _, row := range rows {
		if row.ServerID == expected.ServerID {
			require.Equal(t, expected, row)
			return
		}
	}
	t.Fatal("media server mismatch disappeared")
}
