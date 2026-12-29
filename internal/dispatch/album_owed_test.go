// SPDX-License-Identifier: GPL-2.0-or-later

package dispatch_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
	"github.com/curatebrr/curatebrr/internal/store/storetest"
)

// owedFixture drives imports, pauses and source edits for one shared folder.
// albums holds what each Lidarr address currently reports.
type owedFixture struct {
	*passFixture
	music  store.Connection
	pause  func(bool)
	albums map[string][]string
	down   bool
	sends  int
	reads  []string
}

func newOwedFixture(t *testing.T) *owedFixture {
	t.Helper()
	f := &owedFixture{passFixture: newPassFixture(t), albums: map[string][]string{}}
	f.pause = f.pauseFirstServer(t, true)
	f.pause(false)
	f.music = f.lidarr(t, "music")
	return f
}

func (f *owedFixture) lidarr(t *testing.T, name string) store.Connection {
	t.Helper()
	c, err := f.db.CreateConnection(t.Context(), store.Connection{Kind: "lidarr", URL: "http://" + name + ".invalid", Uses: &groups.Uses{Refreshes: true}, Webhook: &store.WebhookCredentials{Username: name, PasswordHash: "fixture"}}, "key")
	require.NoError(t, err)
	return c
}

func (f *owedFixture) album(t *testing.T, c store.Connection, id string) {
	t.Helper()
	f.now = f.now.Add(time.Minute)
	f.albums[c.URL] = append(f.albums[c.URL], id)
	require.NoError(t, f.db.SaveLidarrWebhook(t.Context(), c, store.ArrEvent{Type: "Download", Date: f.now, Payload: json.RawMessage(`{"album":{"mbId":"` + id + `"}}`)}, []string{f.title().Path}))
}

func (f *owedFixture) remove(c store.Connection, id string) {
	f.albums[c.URL] = slices.DeleteFunc(f.albums[c.URL], func(a string) bool { return a == id })
}

func (f *owedFixture) replace(t *testing.T, name string) {
	t.Helper()
	f.music.URL = "http://" + name + ".invalid"
	key := "changed"
	c, err := f.db.UpdateConnection(t.Context(), f.music, &key)
	require.NoError(t, err)
	f.music = c
}

func (f *owedFixture) setPaused(paused bool) {
	f.now = f.now.Add(time.Minute)
	f.pause(paused)
}

func (f *owedFixture) restart(t *testing.T) {
	t.Helper()
	require.NoError(t, f.db.Close())
	var err error
	f.db, err = storetest.Open(t.Context(), f.dbPath, store.WithClock(func() time.Time { return f.now }))
	require.NoError(t, err)
}

func (f *owedFixture) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Method == http.MethodPost {
		if r.URL.Host == "silo.invalid" {
			f.sends++
		}
		return recoveryResponse(http.StatusAccepted, ""), nil
	}
	if r.URL.Host == "radarr.invalid" {
		return recoveryResponse(http.StatusOK, `{"id":7,"title":"Test","tmdbId":7,"path":"/Movies/Test {tmdb-7}","hasFile":true,"movieFile":{"path":"/Movies/Test {tmdb-7}/movie.mkv","size":123}}`), nil
	}
	id := r.URL.Query().Get("foreignAlbumId")
	f.reads = append(f.reads, strings.TrimSuffix(r.URL.Host, ".invalid")+"/"+id)
	if f.down {
		return recoveryResponse(http.StatusServiceUnavailable, ""), nil
	}
	if slices.Contains(f.albums["http://"+r.URL.Host], id) {
		return recoveryResponse(http.StatusOK, `[{"foreignAlbumId":"`+id+`"}]`), nil
	}
	return recoveryResponse(http.StatusOK, `[]`), nil
}

func (f *owedFixture) dispatch(t *testing.T) error {
	t.Helper()
	f.now = f.now.Add(time.Hour)
	return newDispatcher(t, f.db, 0, zerolog.Nop(), f).Dispatch(t.Context(), f.now)
}

func (f *owedFixture) settled(t *testing.T) {
	t.Helper()
	pending, err := f.db.PendingRefreshes(t.Context())
	require.NoError(t, err)
	require.Empty(t, pending)
	held, err := f.db.HeldRefreshes(t.Context())
	require.NoError(t, err)
	require.Empty(t, held)
}

func TestHeldAlbumSurvivesReplacedLidarr(t *testing.T) {
	for _, restart := range []bool{false, true} {
		for _, tc := range []struct{ name, second string }{
			{"second album removed", "removed"},
			{"second album present", "present"},
			{"no second album", "none"},
		} {
			name := tc.name
			if restart {
				name += " after restart"
			}
			t.Run(name, func(t *testing.T) {
				f := newOwedFixture(t)
				f.album(t, f.music, "b1")
				f.setPaused(true)
				require.NoError(t, f.dispatch(t))
				require.Zero(t, f.sends)
				f.replace(t, "replacement")
				if tc.second != "none" {
					f.album(t, f.music, "b2")
				}
				if tc.second == "removed" {
					f.remove(f.music, "b2")
				}
				if restart {
					f.restart(t)
				}
				f.setPaused(false)
				for range 3 {
					require.NoError(t, f.dispatch(t))
				}
				require.Equal(t, 1, f.sends)
				require.Empty(t, f.reads, "the replacement cannot answer for the old installation")
				f.settled(t)
			})
		}
	}
}

func TestPausedAlbumChecksOnlyWhatIsOwed(t *testing.T) {
	for _, held := range []bool{false, true} {
		for _, restart := range []bool{false, true} {
			for _, tc := range []struct {
				name string
				want int
			}{
				{"removed", 0},
				{"present", 1},
				{"unavailable then removed", 0},
				{"two owed and one remains", 1},
			} {
				name := "pending/" + tc.name
				if held {
					name = "held/" + tc.name
				}
				if restart {
					name += " after restart"
				}
				t.Run(name, func(t *testing.T) {
					f := newOwedFixture(t)
					f.album(t, f.music, "a")
					require.NoError(t, f.dispatch(t))
					require.Equal(t, 1, f.sends)
					f.album(t, f.music, "b")
					if tc.name == "two owed and one remains" {
						f.album(t, f.music, "c")
					}
					f.setPaused(true)
					if held {
						require.NoError(t, f.dispatch(t))
					}
					if tc.name != "present" {
						f.remove(f.music, "b")
					}
					if restart {
						f.restart(t)
					}
					f.setPaused(false)
					if tc.name == "unavailable then removed" {
						f.down = true
						require.Error(t, f.dispatch(t))
						require.Equal(t, 1, f.sends)
						rows, err := f.db.HeldRefreshes(t.Context())
						require.NoError(t, err)
						require.Len(t, rows, 1)
						f.down = false
					}
					for range 3 {
						require.NoError(t, f.dispatch(t))
					}
					require.Equal(t, 1+tc.want, f.sends)
					require.NotContains(t, f.reads, "music/a")
					f.settled(t)
				})
			}
		}
	}
}
