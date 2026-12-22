// SPDX-License-Identifier: GPL-2.0-or-later

package watch

import (
	"encoding/json/v2"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
	"github.com/curatebrr/curatebrr/internal/store/storetest"
)

type repairPlex struct {
	sizeOverride                                     *int
	seriesTVDB                                       int
	history                                          string
	historyStatus                                    int
	ownerViewed                                      *int64
	db                                               *store.Store
	svc                                              *Service
	c                                                store.Connection
	at                                               time.Time
	machine, items                                   string
	status, seriesStatus, seriesReads, identityReads int
	episodeStatus                                    int
	paths                                            []string
	// metadata answers /library/metadata/{key} for rating keys beyond "1" and "series".
	metadata map[string]string
}

func newRepairPlex(t *testing.T) *repairPlex {
	t.Helper()
	f := &repairPlex{at: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), machine: "machine", items: `[]`, status: 200, seriesStatus: 200, history: `[]`, historyStatus: 200, seriesTVDB: 44, episodeStatus: 200}
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.paths = append(f.paths, r.URL.RequestURI())
		assert.Equal(t, "fake", r.Header.Get("X-Plex-Token"))
		switch r.URL.Path {
		case "/identity":
			f.identityReads++
			_, _ = w.Write([]byte(`{"MediaContainer":{"machineIdentifier":"` + f.machine + `"}}`))
		case "/status/sessions":
			w.WriteHeader(f.status)
			if f.sizeOverride != nil {
				_, _ = fmt.Fprintf(w, `{"MediaContainer":{"size":%d,"Metadata":%s}}`, *f.sizeOverride, f.items)
			} else {
				_, _ = w.Write([]byte(`{"MediaContainer":{"Metadata":` + f.items + `}}`))
			}
		case "/library/metadata/1":
			if f.episodeStatus != 200 {
				w.WriteHeader(f.episodeStatus)
				return
			}
			body := map[string]any{"MediaContainer": map[string]any{"Metadata": []map[string]any{{"ratingKey": "1", "type": "episode", "guid": "plex://episode/1", "grandparentRatingKey": "series", "parentIndex": 1, "index": 2, "lastViewedAt": f.ownerViewed}}}}
			assert.NoError(t, json.MarshalWrite(w, body))
		case "/library/metadata/series":
			f.seriesReads++
			w.WriteHeader(f.seriesStatus)
			_, _ = fmt.Fprintf(w, `{"MediaContainer":{"Metadata":[{"ratingKey":"series","Guid":[{"id":"tvdb://%d"}]}]}}`, f.seriesTVDB)
		case "/status/sessions/history/all":
			w.WriteHeader(f.historyStatus)
			_, _ = w.Write([]byte(`{"MediaContainer":{"Metadata":` + f.history + `}}`))
		default:
			key, found := strings.CutPrefix(r.URL.Path, "/library/metadata/")
			if body, ok := f.metadata[key]; found && ok {
				_, _ = w.Write([]byte(`{"MediaContainer":{"Metadata":[` + body + `]}}`))
				return
			}
			t.Errorf("unexpected %s", r.URL)
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(remote.Close)
	var err error
	f.db, err = storetest.Open(t.Context(), filepath.Join(t.TempDir(), "repair.db"))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, f.db.Close()) })
	f.c, err = f.db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Playback: true}, Kind: "plex", Name: "Plex", URL: remote.URL}, "fake")
	require.NoError(t, err)
	f.svc = New(f.db, zerolog.Nop(), nil)
	f.svc.now = func() time.Time { return f.at }
	return f
}

func (f *repairPlex) poll(t *testing.T) {
	t.Helper()
	require.NoError(t, f.svc.Poll(t.Context(), f.c.ID))
	f.at = f.at.Add(10 * time.Second)
}
func (f *repairPlex) stream(position float64, state string) {
	var entries []map[string]any
	_ = json.Unmarshal([]byte(`[{"ratingKey":"1","sessionKey":"one","type":"episode","User":{"id":42,"title":"Shared"},"Session":{"id":"session"},"Player":{"state":"`+state+`"}}]`), &entries)
	entries[0]["viewOffset"] = position * 1000
	data, _ := json.Marshal(entries)
	f.items = string(data)
}

func TestRepairMachineReplacementRetainsPlay(t *testing.T) {
	f := newRepairPlex(t)
	f.stream(0, "playing")
	f.poll(t)
	f.stream(10, "playing")
	f.poll(t)
	f.machine = "replacement"
	f.svc.Wake(f.c.ID)
	f.items = `[]`
	f.poll(t)
	plays, err := f.db.Plays(t.Context(), 10, nil)
	require.NoError(t, err)
	require.Len(t, plays, 1)
	require.Equal(t, "machine", plays[0].ServerID)
	require.InDelta(t, 10, *plays[0].WatchedSeconds, 0.001)
}

func TestRepairSeriesReadRecoveryBeforeFinish(t *testing.T) {
	f := newRepairPlex(t)
	f.seriesStatus = 503
	f.stream(0, "playing")
	f.poll(t)
	f.seriesStatus = 200
	f.items = `[]`
	f.poll(t)
	f.poll(t)
	plays, err := f.db.Plays(t.Context(), 10, nil)
	require.NoError(t, err)
	require.Len(t, plays, 1)
	require.Equal(t, new(int64(44)), plays[0].TVDBID)
}

func TestRepairFailedFinalRetryKeepsRecordedIdentity(t *testing.T) {
	f := newRepairPlex(t)
	f.seriesStatus = 503
	f.stream(0, "playing")
	f.poll(t)
	f.episodeStatus = 503
	f.items = `[]`
	f.poll(t)
	f.poll(t)
	plays, err := f.db.Plays(t.Context(), 10, nil)
	require.NoError(t, err)
	require.Len(t, plays, 1)
	require.Nil(t, plays[0].TVDBID)
	require.Equal(t, new("plex://episode/1"), plays[0].PlexGUID)
	require.Equal(t, new(int64(1)), plays[0].SeasonNumber)
	require.Equal(t, new(int64(2)), plays[0].EpisodeNumber)
}

func TestRepairMalformedRowPreservesOnlyItsStream(t *testing.T) {
	f := newRepairPlex(t)
	f.stream(0, "playing")
	f.poll(t)
	f.items = `[{"ratingKey":"1","sessionKey":"one","Session":{"id":"session"}}]`
	f.poll(t)
	f.poll(t)
	open, err := f.db.PlexStreams(t.Context(), f.c.ID)
	require.NoError(t, err)
	require.Len(t, open, 1)
	require.Equal(t, 0, open[0].MissedPolls)
	status, err := f.db.WatchSync(t.Context(), f.c.ID)
	require.NoError(t, err)
	require.Contains(t, status.LastStatus, "1 malformed")
	f.items = `[{"ratingKey":"bad","sessionKey":"bad","Session":{"id":"bad"}}]`
	f.poll(t)
	f.poll(t)
	plays, err := f.db.Plays(t.Context(), 10, nil)
	require.NoError(t, err)
	require.Len(t, plays, 1)
}

func TestRepairIdentityCadenceAndRecovery(t *testing.T) {
	f := newRepairPlex(t)
	for range 6 {
		f.poll(t)
	}
	require.Equal(t, 1, f.identityReads)
	f.svc.Wake(f.c.ID)
	f.poll(t)
	require.Equal(t, 2, f.identityReads)
	f.at = f.at.Add(time.Hour)
	f.poll(t)
	require.Equal(t, 3, f.identityReads)
	f.status = 503
	require.Error(t, f.svc.Poll(t.Context(), f.c.ID))
	f.status = 200
	f.poll(t)
	require.Equal(t, 4, f.identityReads)
}

func TestRepairLowestConnectionRecordsOnePlay(t *testing.T) {
	f := newRepairPlex(t)
	second, err := f.db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Playback: true}, Kind: "plex", Name: "Second", URL: f.c.URL}, "fake")
	require.NoError(t, err)
	low, high := f.c, second
	if low.ID > high.ID {
		low, high = high, low
	}
	f.stream(0, "playing")
	f.c = high
	f.poll(t)
	f.c = low
	f.poll(t)
	f.items = `[]`
	f.c = high
	f.poll(t)
	f.poll(t)
	f.c = low
	f.poll(t)
	f.poll(t)
	plays, err := f.db.Plays(t.Context(), 10, nil)
	require.NoError(t, err)
	require.Len(t, plays, 1)
	status, err := f.db.WatchSync(t.Context(), high.ID)
	require.NoError(t, err)
	require.Contains(t, status.LastStatus, low.ID)
}

func TestRepairFailedPauseInterval(t *testing.T) {
	f := newRepairPlex(t)
	f.stream(0, "paused")
	f.poll(t)
	f.status = 503
	require.Error(t, f.svc.Poll(t.Context(), f.c.ID))
	f.at = f.at.Add(30 * time.Second)
	f.status = 200
	f.stream(10, "playing")
	f.poll(t)
	rows, err := f.db.PlexStreams(t.Context(), f.c.ID)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.InDelta(t, 10, *rows[0].Play.WatchedSeconds, 0.001)
	require.InDelta(t, 0, *rows[0].Play.PausedSeconds, 0.001)
}

func TestRepairCompletionUsesViewerHistory(t *testing.T) {
	for _, tc := range []struct {
		name, history string
		owner         bool
		status        int
		want          *bool
	}{
		{name: "owner watched shared did not", history: `[]`, owner: true, status: 200, want: new(false)},
		{name: "shared watched owner did not", history: `[{"ratingKey":"1","accountID":42,"viewedAt":1767225615}]`, status: 200, want: new(true)},
		{name: "history unavailable", history: `[]`, status: 503, want: nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newRepairPlex(t)
			f.history = tc.history
			f.historyStatus = tc.status
			if tc.owner {
				f.ownerViewed = new(f.at.Unix() + 15)
			}
			f.stream(0, "playing")
			f.poll(t)
			f.stream(10, "playing")
			f.poll(t)
			f.items = `[]`
			f.poll(t)
			f.poll(t)
			plays, err := f.db.Plays(t.Context(), 10, nil)
			require.NoError(t, err)
			require.Len(t, plays, 1)
			require.Equal(t, tc.want, plays[0].Completed)
		})
	}
}

func TestRepairFixMatchAfterCacheExpiry(t *testing.T) {
	f := newRepairPlex(t)
	f.stream(0, "playing")
	f.poll(t)
	f.items = `[]`
	f.poll(t)
	f.poll(t)
	f.at = f.at.Add(4 * time.Hour)
	f.seriesTVDB = 55
	f.stream(0, "playing")
	f.poll(t)
	rows, err := f.db.PlexStreams(t.Context(), f.c.ID)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.Equal(t, new(int64(55)), rows[0].Play.TVDBID)
}

func TestRepairSizeMismatchKeepsOpenStream(t *testing.T) {
	f := newRepairPlex(t)
	f.stream(0, "playing")
	f.poll(t)
	before, err := f.db.PlexStreams(t.Context(), f.c.ID)
	require.NoError(t, err)
	f.items = `[]`
	f.sizeOverride = new(2)
	for range 2 {
		require.Error(t, f.svc.Poll(t.Context(), f.c.ID))
		f.at = f.at.Add(10 * time.Second)
	}
	after, err := f.db.PlexStreams(t.Context(), f.c.ID)
	require.NoError(t, err)
	require.Equal(t, before, after)
}

func TestRepairOutageThenAbsenceKeepsPauseUnknown(t *testing.T) {
	f := newRepairPlex(t)
	f.stream(0, "paused")
	f.poll(t)
	f.status = 503
	require.Error(t, f.svc.Poll(t.Context(), f.c.ID))
	f.at = f.at.Add(10 * time.Second)
	f.status = 200
	f.items = `[]`
	f.poll(t)
	f.stream(10, "playing")
	f.poll(t)
	rows, err := f.db.PlexStreams(t.Context(), f.c.ID)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.InDelta(t, 10, *rows[0].Play.WatchedSeconds, 0.001)
	require.InDelta(t, 0, *rows[0].Play.PausedSeconds, 0.001)
}
