// SPDX-License-Identifier: GPL-2.0-or-later

package api_test

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
	"github.com/curatebrr/curatebrr/internal/store/storetest"
)

// perfStore holds total plays, one every seven minutes back from now, across Silo and Plex,
// 25 viewers per media server and every media type. Each Silo viewer is joined with the Plex
// viewer of its name into a person, so the gates measure people too. The API key "perf-key" signs in.
// CURATEBRR_PLAYS_PERF_DB names the database file.
func perfStore(t *testing.T, total int) *store.Store {
	t.Helper()
	db, err := storetest.Open(t.Context(), cmp.Or(os.Getenv("CURATEBRR_PLAYS_PERF_DB"), filepath.Join(t.TempDir(), "plays.db")))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	_, err = db.CreateOwner(t.Context(), "owner", "owner", "unused")
	require.NoError(t, err)
	hash := sha256.Sum256([]byte("perf-key"))
	require.NoError(t, db.RotateAPIKey(t.Context(), "owner", hex.EncodeToString(hash[:])))
	type server struct {
		connection store.Connection
		id         string
		plays      []store.ViewerPlay
	}
	servers := map[string]server{}
	for _, kind := range []string{"silo", "plex"} {
		c, err := db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Playback: true}, Kind: kind, Name: kind, URL: "http://" + kind + ".test"}, "fake")
		require.NoError(t, err)
		require.NoError(t, db.BeginWatchSync(t.Context(), c, kind+"-server"))
		servers[kind] = server{c, kind + "-server", nil}
	}
	now := time.Now().UTC()
	types := []string{"movie", "episode", "episode", "track", "other"}
	platforms := []string{"tvOS", "iOS", "macOS", "Web", "iPadOS", "Android"}
	methods := []string{"direct_play", "direct_play", "direct_stream", "transcode"}
	for i := range total {
		kind := []string{"silo", "plex"}[i%2]
		mediaType := types[i%len(types)]
		ended := now.Add(-time.Duration(i) * 7 * time.Minute)
		watched := float64(60 + i*37%7200)
		p := store.Play{
			ServerKind: kind, ServerID: kind + "-server", NativeID: strconv.Itoa(i), Source: map[string]string{"silo": "silo", "plex": "recorder"}[kind], MediaType: new(mediaType),
			Title: new(fmt.Sprintf("Title %d", i%3000)), StartedAt: ended.Add(-time.Duration(watched) * time.Second).Format(store.WatchTimeFormat),
			EndedAt: ended.Format(store.WatchTimeFormat), WatchedSeconds: new(watched), DurationSeconds: new(7200.0),
			Platform: new(platforms[i%len(platforms)]), PlayMethod: new(methods[i%len(methods)]),
		}
		switch mediaType {
		case "movie":
			p.TMDBID = new(int64(1 + i%1500))
		case "episode":
			p.TVDBID, p.SeriesTitle = new(int64(1+i%400)), new(fmt.Sprintf("Series %d", i%400))
		case "track":
			p.SeriesTitle = new(fmt.Sprintf("Artist %d", i%300))
		}
		s := servers[kind]
		s.plays = append(s.plays, store.ViewerPlay{Viewer: store.Viewer{NativeID: strconv.Itoa(i % 25), Name: fmt.Sprintf("Viewer %d", i%25)}, Play: p})
		servers[kind] = s
	}
	for _, s := range servers {
		for chunk := range slices.Chunk(s.plays, 5000) {
			require.NoError(t, db.SaveWatchPage(t.Context(), s.connection, s.id, chunk, nil, false))
		}
	}
	viewers, err := db.WatchViewers(t.Context())
	require.NoError(t, err)
	byName := map[string][]int64{}
	for _, v := range viewers {
		byName[v.Name] = append(byName[v.Name], v.ID)
	}
	for name, ids := range byName {
		_, err := db.JoinViewers(t.Context(), name, ids)
		require.NoError(t, err)
	}
	return db
}
