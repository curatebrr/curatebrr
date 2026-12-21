// SPDX-License-Identifier: GPL-2.0-or-later

package api_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/store"
)

func submitWaitingMusic(t *testing.T, f *movieAPI, c store.Connection, field, id string) string {
	t.Helper()
	w := f.call("POST", "/api/requests", map[string]any{"connectionId": c.ID, field: id}, true)
	require.Contains(t, []int{200, 201, 202}, w.Code, w.Body.String())
	var receipt struct{ ID, State, Problem string }
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &receipt))
	require.Equal(t, "waiting", receipt.State)
	require.Contains(t, receipt.Problem, "Waiting for Lidarr")
	return receipt.ID
}

func assertMusicState(t *testing.T, f *movieAPI, id, state, problem string) {
	t.Helper()
	w := f.call("GET", "/api/requests/"+id, nil, true)
	require.Equal(t, 200, w.Code, w.Body.String())
	var receipt struct{ State, Problem string }
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &receipt))
	require.Equal(t, state, receipt.State)
	if problem == "" {
		require.Empty(t, receipt.Problem)
	} else {
		require.Contains(t, receipt.Problem, problem)
	}
}

func runMusicTick(t *testing.T, f *movieAPI) {
	t.Helper()
	ticks := make(chan time.Time)
	close(ticks)
	f.requests.Run(t.Context(), ticks)
}

func TestRequestMusicWaitsForAddSweep(t *testing.T) {
	remote := &musicRemote{t: t, releaseType: "Album", albumMissing: true}
	f, c := newMusicAPI(t, remote)
	id := submitWaitingMusic(t, f, c, "releaseGroupId", musicReleaseID)
	options := remote.albumAdds[0]["artist"].(map[string]any)["addOptions"].(map[string]any)
	require.Equal(t, "existing", options["monitor"])
	require.NotContains(t, options, "albumsToMonitor")
	require.Equal(t, false, options["searchForMissingAlbums"])
	require.Empty(t, remote.monitored)
	require.Empty(t, remote.searched)
	runMusicTick(t, f)
	require.Empty(t, remote.searched)
	f.restart()
	remote.completeArtistScan()
	runMusicTick(t, f)
	require.Equal(t, []int{42}, remote.monitored)
	require.Equal(t, []int{42}, remote.searched)
	require.False(t, remote.otherAlbumMonitored)
	assertMusicState(t, f, id, "accepted", "")
	remote.albumMonitored = false
	runMusicTick(t, f)
	require.False(t, remote.albumMonitored, "accepted intent must not fight the owner's later changes")
	require.Equal(t, []int{42}, remote.searched)
}

func TestRequestMusicArtistExpandsAlbumOnlyArtist(t *testing.T) {
	remote := &musicRemote{t: t, releaseType: "Album", albumMissing: true}
	f, c := newMusicAPI(t, remote)
	submitWaitingMusic(t, f, c, "releaseGroupId", musicReleaseID)
	remote.completeArtistScan()
	runMusicTick(t, f)
	w := f.call("POST", "/api/requests", map[string]any{"connectionId": c.ID, "artistMbid": musicArtistID}, true)
	require.Equal(t, 200, w.Code, w.Body.String())
	require.True(t, remote.albumMonitored)
	require.True(t, remote.otherAlbumMonitored)
	require.Equal(t, "all", remote.artist["monitorNewItems"])
	require.Equal(t, 1, remote.artistSearches)
	runMusicTick(t, f)
	require.Equal(t, 1, remote.artistSearches)
}

func TestRequestMusicWaitingRetriesFailure(t *testing.T) {
	for _, failure := range []string{"monitor", "search"} {
		t.Run(failure, func(t *testing.T) {
			remote := &musicRemote{t: t, releaseType: "Album", albumMissing: true}
			f, c := newMusicAPI(t, remote)
			id := submitWaitingMusic(t, f, c, "releaseGroupId", musicReleaseID)
			remote.completeArtistScan()
			remote.failMonitorOnce = failure == "monitor"
			remote.failSearchOnce = failure == "search"
			runMusicTick(t, f)
			assertMusicState(t, f, id, "waiting", "503")
			f.restart()
			runMusicTick(t, f)
			assertMusicState(t, f, id, "accepted", "")
			require.Equal(t, []int{42}, remote.searched)
		})
	}
}

func TestRequestMusicWaitingIgnoresReplacedConnection(t *testing.T) {
	remote := &musicRemote{t: t, releaseType: "Album", albumMissing: true}
	f, c := newMusicAPI(t, remote)
	id := submitWaitingMusic(t, f, c, "releaseGroupId", musicReleaseID)
	remote.completeArtistScan()
	c.URL = "http://replacement.invalid/base"
	replacementKey := "replacement-secret"
	_, err := f.db.UpdateConnection(t.Context(), c, &replacementKey)
	require.NoError(t, err)
	runMusicTick(t, f)
	require.Empty(t, remote.monitored)
	require.Empty(t, remote.searched)
	assertMusicState(t, f, id, "failed", "connection changed")
}

func TestRequestMusicWaitingRunsOnInjectedTick(t *testing.T) {
	remote := &musicRemote{t: t, releaseType: "Album", albumMissing: true}
	f, c := newMusicAPI(t, remote)
	id := submitWaitingMusic(t, f, c, "releaseGroupId", musicReleaseID)
	reads := 0
	f.transport = requestTransport(func(r *http.Request) (*http.Response, error) {
		if r.Method == "GET" && strings.HasSuffix(r.URL.Path, "/api/v1/artist") {
			reads++
			if reads == 2 {
				remote.completeArtistScan()
			}
		}
		return remote.RoundTrip(r)
	})
	f.restart()
	ticks := make(chan time.Time, 1)
	ticks <- time.Unix(1, 0)
	close(ticks)
	f.requests.Run(t.Context(), ticks)
	require.GreaterOrEqual(t, reads, 2)
	require.Equal(t, []int{42}, remote.searched)
	assertMusicState(t, f, id, "accepted", "")
}

func TestRequestMusicWaitingCancellationPersistsRetry(t *testing.T) {
	remote := &musicRemote{t: t, releaseType: "Album", albumMissing: true}
	f, c := newMusicAPI(t, remote)
	id := submitWaitingMusic(t, f, c, "releaseGroupId", musicReleaseID)
	remote.completeArtistScan()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	f.transport = requestTransport(func(r *http.Request) (*http.Response, error) {
		if r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/api/v1/command") {
			cancel()
			return nil, context.Canceled
		}
		return remote.RoundTrip(r)
	})
	f.restart()
	ticks := make(chan time.Time)
	close(ticks)
	f.requests.Run(ctx, ticks)
	assertMusicState(t, f, id, "waiting", "Lidarr request failed")
	f.transport = remote
	f.restart()
	runMusicTick(t, f)
	assertMusicState(t, f, id, "accepted", "")
	require.Equal(t, []int{42}, remote.searched)
}
