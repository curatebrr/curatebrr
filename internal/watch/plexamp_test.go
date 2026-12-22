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

func TestPlexampRecorder(t *testing.T) {
	for _, session := range []string{"", `,"Session":{"id":""}`} {
		t.Run("session="+session, func(t *testing.T) {
			at := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
			items := `[]`
			history := `[]`
			remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case "/identity":
					_, _ = w.Write([]byte(`{"MediaContainer":{"machineIdentifier":"music-server"}}`))
				case "/status/sessions":
					_, _ = fmt.Fprintf(w, `{"MediaContainer":{"Metadata":%s}}`, items)
				case "/status/sessions/history/all":
					assert.NotEmpty(t, r.URL.Query().Get("accountID"))
					_, _ = fmt.Fprintf(w, `{"MediaContainer":{"Metadata":%s}}`, history)
				default:
					assert.True(t, strings.HasPrefix(r.URL.Path, "/library/metadata/"), r.URL.String())
					key := strings.TrimPrefix(r.URL.Path, "/library/metadata/")
					assert.NoError(t, json.MarshalWrite(w, map[string]any{"MediaContainer": map[string]any{"Metadata": []map[string]string{{"ratingKey": key, "type": "track", "title": key}}}}))
				}
			}))
			defer remote.Close()
			file := filepath.Join(t.TempDir(), "watch.db")
			db, err := storetest.Open(t.Context(), file)
			require.NoError(t, err)
			defer func() { require.NoError(t, db.Close()) }()
			c, err := db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Playback: true}, Kind: "plex", Name: "Music", URL: remote.URL}, "fake")
			require.NoError(t, err)
			svc := New(db, zerolog.Nop(), nil)
			svc.now = func() time.Time { return at }
			poll := func() {
				t.Helper()
				require.NoError(t, svc.Poll(t.Context(), c.ID))
				at = at.Add(10 * time.Second)
			}
			streams := func() []store.PlexStream {
				t.Helper()
				rows, err := db.PlexStreams(t.Context(), c.ID)
				require.NoError(t, err)
				return rows
			}
			plays := func() []store.Play {
				t.Helper()
				rows, err := db.Plays(t.Context(), 20, nil)
				require.NoError(t, err)
				return rows
			}
			stream := func(key, viewer, state string, offset int) {
				items = fmt.Sprintf(`[{"sessionKey":"39","ratingKey":%q,"type":"track","librarySectionID":"4","duration":60000,"viewOffset":%d,"User":{"id":%q,"title":%q},"Player":{"product":"Plexamp","machineIdentifier":"phone","state":%q,"local":true,"address":"192.168.1.2"}%s}]`, key, offset*1000, viewer, viewer, state, session)
			}
			stream("3120", "1", "playing", 0)
			poll()
			first := streams()
			require.Len(t, first, 1)
			require.NotEmpty(t, first[0].SessionID)
			require.Equal(t, "1", first[0].Viewer.NativeID)
			require.Equal(t, new("local"), first[0].Play.StreamLocation)
			stream("3120", "1", "playing", 10)
			poll()
			stream("3120", "1", "paused", 10)
			poll()
			require.NoError(t, db.Close())
			db, err = storetest.Open(t.Context(), file)
			require.NoError(t, err)
			svc = New(db, zerolog.Nop(), nil)
			svc.now = func() time.Time { return at }
			poll()
			resumed := streams()
			require.Len(t, resumed, 1)
			require.Equal(t, first[0].SessionID, resumed[0].SessionID)
			require.Equal(t, first[0].Play.StartedAt, resumed[0].Play.StartedAt)
			require.Equal(t, new(20.0), resumed[0].Play.PausedSeconds)
			stream("3120", "1", "playing", 20)
			poll()
			history = fmt.Sprintf(`[{"ratingKey":"3120","accountID":1,"viewedAt":%d}]`, at.Unix())
			stream("3121", "1", "playing", 0)
			poll()
			ended := plays()
			require.Len(t, ended, 1)
			require.Equal(t, new(true), ended[0].Completed)
			require.Equal(t, "1", ended[0].ViewerName)
			require.Equal(t, new(20.0), ended[0].WatchedSeconds)
			require.Equal(t, new(20.0), ended[0].PausedSeconds)
			second := streams()
			require.Len(t, second, 1)
			require.NotEqual(t, first[0].SessionID, second[0].SessionID)
			stream("3121", "1", "playing", 10)
			poll()
			items = `[]`
			poll()
			require.Len(t, streams(), 1)
			require.Len(t, plays(), 1)
			poll()
			require.Empty(t, streams())
			require.Len(t, plays(), 2)
			// Plex can reuse a session key after restarting, including for the same item.
			for _, next := range []struct{ key, viewer string }{{"3122", "42"}, {"3120", "1"}} {
				stream(next.key, next.viewer, "playing", 0)
				poll()
				current := streams()
				require.Len(t, current, 1)
				require.NotEqual(t, first[0].SessionID, current[0].SessionID)
				require.Equal(t, next.viewer, current[0].Viewer.NativeID)
				items = `[]`
				poll()
				poll()
			}
			final := plays()
			require.Len(t, final, 4)
			require.Equal(t, ended[0], final[3])
		})
	}
}

func TestPlexMixedSessionShapes(t *testing.T) {
	f := newRepairPlex(t)
	f.items = `[{"sessionKey":"39","ratingKey":"1","User":{"id":1},"Player":{"product":"Plexamp"}}, {"sessionKey":"40","ratingKey":"1","Session":{"id":"video-session"},"User":{"id":42},"Player":{"state":"playing"}}]`
	start := f.at.Unix()
	f.poll(t)
	rows, err := f.db.PlexStreams(t.Context(), f.c.ID)
	require.NoError(t, err)
	require.Len(t, rows, 2)
	f.items = `[]`
	f.poll(t)
	f.poll(t)
	plays, err := f.db.Plays(t.Context(), 10, nil)
	require.NoError(t, err)
	require.Len(t, plays, 2)
	require.Contains(t, []string{plays[0].NativeID, plays[1].NativeID}, fmt.Sprintf("video-session:1:%d", start))
}

func TestPlexSessionIdentityContinuity(t *testing.T) {
	for _, tc := range []struct{ name, first, later string }{
		{"gained", "", "appeared"},
		{"changed", "supplied", "changed"},
		{"lost", "supplied", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newRepairPlex(t)
			stream := func(id string, offset int) {
				session := ""
				if id != "" {
					session = fmt.Sprintf(`,"Session":{"id":%q}`, id)
				}
				f.items = fmt.Sprintf(`[{"sessionKey":"39","ratingKey":"1","User":{"id":1},"Player":{"state":"playing","machineIdentifier":"phone"},"viewOffset":%d%s}]`, offset*1000, session)
			}
			stream(tc.first, 0)
			f.poll(t)
			initial, err := f.db.PlexStreams(t.Context(), f.c.ID)
			require.NoError(t, err)
			require.Len(t, initial, 1)
			stream(tc.later, 10)
			f.poll(t)
			current, err := f.db.PlexStreams(t.Context(), f.c.ID)
			require.NoError(t, err)
			require.Len(t, current, 1)
			require.Equal(t, initial[0].SessionID, current[0].SessionID)
			require.Equal(t, initial[0].Play.StartedAt, current[0].Play.StartedAt)
			require.Equal(t, new(0.0), current[0].Play.StartPositionSeconds)
			require.Equal(t, new(10.0), current[0].Play.WatchedSeconds)
			stream(tc.later, 20)
			f.poll(t)
			f.items = `[]`
			f.poll(t)
			f.poll(t)
			plays, err := f.db.Plays(t.Context(), 10, nil)
			require.NoError(t, err)
			require.Len(t, plays, 1)
			require.Equal(t, new(20.0), plays[0].WatchedSeconds)
			require.Equal(t, new(0.0), plays[0].StartPositionSeconds)
		})
	}
}

func TestPlexPlayerContinuity(t *testing.T) {
	for _, tc := range []struct {
		name, first, later, last string
		changed                  bool
	}{
		{name: "different players", first: "phone-a", later: "phone-b", last: "phone-b", changed: true},
		{name: "same player", first: "phone-a", later: "phone-a", last: "phone-a"},
		{name: "legacy row learns player", first: "", later: "phone-a", last: "phone-a"},
		{name: "missing player retains identity", first: "phone-a", later: "", last: "phone-a"},
		{name: "known player survives missing poll", first: "phone-a", later: "", last: "phone-b", changed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newRepairPlex(t)
			stream := func(player string, offset int) {
				f.items = fmt.Sprintf(`[{"sessionKey":"39","ratingKey":"1","User":{"id":1},"Player":{"state":"playing","machineIdentifier":%q},"viewOffset":%d}]`, player, offset*1000)
			}
			stream(tc.first, 0)
			f.poll(t)
			initial, err := f.db.PlexStreams(t.Context(), f.c.ID)
			require.NoError(t, err)
			require.Len(t, initial, 1)
			stream(tc.later, 10)
			f.poll(t)
			stream(tc.last, 20)
			f.poll(t)
			current, err := f.db.PlexStreams(t.Context(), f.c.ID)
			require.NoError(t, err)
			require.Len(t, current, 1)
			if tc.changed {
				require.NotEqual(t, initial[0].SessionID, current[0].SessionID)
				require.NotEqual(t, initial[0].Play.StartedAt, current[0].Play.StartedAt)
			} else {
				require.Equal(t, initial[0].SessionID, current[0].SessionID)
				require.Equal(t, new(20.0), current[0].Play.WatchedSeconds)
			}
			f.items = `[]`
			f.poll(t)
			f.poll(t)
			plays, err := f.db.Plays(t.Context(), 10, nil)
			require.NoError(t, err)
			if tc.changed {
				require.Len(t, plays, 2)
				require.NotEqual(t, plays[0].NativeID, plays[1].NativeID)
			} else {
				require.Len(t, plays, 1)
			}
		})
	}
}
