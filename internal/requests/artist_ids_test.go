// SPDX-License-Identifier: GPL-2.0-or-later

package requests_test

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/requests"
	"github.com/curatebrr/curatebrr/internal/store"
	"github.com/curatebrr/curatebrr/internal/store/storetest"
)

type stepClock struct{ now time.Time }

func (c *stepClock) Now() time.Time                       { return c.now }
func (c *stepClock) After(time.Duration) <-chan time.Time { return time.After(0) }

func TestArtistIDsMatchNamesOnceAndShareTheRead(t *testing.T) {
	var reads atomic.Int32
	failing := atomic.Bool{}
	libraries := map[string]string{
		"/one/api/v1/artist": `[{"artistName":"Radiohead","foreignArtistId":"A74B1B7F-71A5-4011-9441-D0B5E4122711"},{"artistName":"Genesis","foreignArtistId":"genesis-band"},{"artistName":"","foreignArtistId":"nameless"}]`,
		"/two/api/v1/artist": `[{"artistName":"radiohead","foreignArtistId":"a74b1b7f-71a5-4011-9441-d0b5e4122711"},{"artistName":"Genesis","foreignArtistId":"genesis-rapper"}]`,
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reads.Add(1)
		if failing.Load() {
			http.Error(w, "down", http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte(libraries[r.URL.Path]))
	}))
	defer server.Close()
	db, err := storetest.Open(t.Context(), filepath.Join(t.TempDir(), "artists.db"))
	require.NoError(t, err)
	defer func() { require.NoError(t, db.Close()) }()
	for _, name := range []string{"one", "two"} {
		_, err := db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Requests: true}, Kind: "lidarr", Name: name, URL: server.URL + "/" + name}, "key")
		require.NoError(t, err)
	}
	clock := &stepClock{now: time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)}
	service := requests.New(db, zerolog.Nop(), nil, requests.WithClock(clock))

	ids, err := service.ArtistIDs(t.Context())
	require.NoError(t, err)
	require.Equal(t, map[string]string{"radiohead": "a74b1b7f-71a5-4011-9441-d0b5e4122711"}, ids, "a shared name links to neither artist")
	require.EqualValues(t, 2, reads.Load())

	clock.now = clock.now.Add(9 * time.Minute)
	_, err = service.ArtistIDs(t.Context())
	require.NoError(t, err)
	require.EqualValues(t, 2, reads.Load(), "one read serves every caller for ten minutes")

	failing.Store(true)
	clock.now = clock.now.Add(2 * time.Minute)
	_, err = service.ArtistIDs(t.Context())
	require.Error(t, err)
	require.EqualValues(t, 4, reads.Load())
	clock.now = clock.now.Add(30 * time.Second)
	_, err = service.ArtistIDs(t.Context())
	require.Error(t, err)
	require.EqualValues(t, 4, reads.Load(), "a failed read waits a minute before trying again")

	failing.Store(false)
	clock.now = clock.now.Add(time.Minute)
	ids, err = service.ArtistIDs(t.Context())
	require.NoError(t, err)
	require.Contains(t, ids, "radiohead")
}

func TestArtistIDsLinkNoNameWhileALibraryIsDown(t *testing.T) {
	var down atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/two/api/v1/artist" {
			if down.Load() {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			_, _ = w.Write([]byte(`[{"artistName":"Genesis","foreignArtistId":"genesis-rapper"}]`))
			return
		}
		_, _ = w.Write([]byte(`[{"artistName":"Genesis","foreignArtistId":"genesis-band"},{"artistName":"Radiohead","foreignArtistId":"radiohead"}]`))
	}))
	defer server.Close()
	db, err := storetest.Open(t.Context(), filepath.Join(t.TempDir(), "artists.db"))
	require.NoError(t, err)
	defer func() { require.NoError(t, db.Close()) }()
	for _, name := range []string{"one", "two"} {
		_, err := db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Requests: true}, Kind: "lidarr", Name: name, URL: server.URL + "/" + name}, "key")
		require.NoError(t, err)
	}
	clock := &stepClock{now: time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)}
	service := requests.New(db, zerolog.Nop(), nil, requests.WithClock(clock))
	down.Store(true)

	ids, err := service.ArtistIDs(t.Context())

	require.Error(t, err)
	require.Empty(t, ids, "the library that did not answer may also have a Genesis, or a Radiohead")
}

func TestArtistIDsSendEachKeyToTheAddressStoredWithIt(t *testing.T) {
	var mu sync.Mutex
	keys := map[string]string{}
	var server *httptest.Server
	var moved sync.Once
	connections := make([]store.Connection, 0, 2)
	var db *store.Store
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		library := strings.TrimSuffix(r.URL.Path, "/api/v1/artist")
		mu.Lock()
		keys[library] = r.Header.Get("X-Api-Key")
		mu.Unlock()
		// While the first library answers, the owner moves the other one to a new address and key.
		moved.Do(func() {
			other := connections[0]
			if "/"+other.Name == library {
				other = connections[1]
			}
			other.URL = server.URL + "/moved"
			_, err := db.UpdateConnection(r.Context(), other, new("rotated"))
			assert.NoError(t, err)
		})
		_, _ = w.Write([]byte(`[]`))
	}))
	defer server.Close()
	var err error
	db, err = storetest.Open(t.Context(), filepath.Join(t.TempDir(), "artists.db"))
	require.NoError(t, err)
	defer func() { require.NoError(t, db.Close()) }()
	for _, name := range []string{"one", "two"} {
		c, err := db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Requests: true}, Kind: "lidarr", Name: name, URL: server.URL + "/" + name}, "key")
		require.NoError(t, err)
		connections = append(connections, c)
	}
	service := requests.New(db, zerolog.Nop(), nil, requests.WithClock(&stepClock{now: time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)}))

	_, err = service.ArtistIDs(t.Context())
	require.NoError(t, err)

	mu.Lock()
	defer mu.Unlock()
	require.Equal(t, "rotated", keys["/moved"], "the moved library is read at its new address: %v", keys)
	for library, key := range keys {
		if library != "/moved" {
			require.Equal(t, "key", key, "the new key never reaches the former address %s", library)
		}
	}
}
