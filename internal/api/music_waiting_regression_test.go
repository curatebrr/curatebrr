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
)

func TestRequestMusicWaitingDoesNotBlockMovieSubmission(t *testing.T) {
	remote := &musicRemote{t: t, releaseType: "Album", albumMissing: true}
	f, c := newMusicAPI(t, remote)
	submitWaitingMusic(t, f, c, "releaseGroupId", musicReleaseID)
	hang := make(chan struct{})
	entered := make(chan struct{}, 1)
	f.transport = requestTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host == "radarr.invalid" {
			if r.Method == "GET" && r.URL.Path == "/base/api/v3/movie" {
				return radarrResponse(200, `[{"id":31,"tmdbId":329865,"title":"Arrival","hasFile":true,"monitored":true}]`), nil
			}
			return radarrResponse(404, `{}`), nil
		}
		if r.Method == "GET" && strings.HasSuffix(r.URL.Path, "/api/v1/artist") {
			select {
			case entered <- struct{}{}:
			default:
			}
			select {
			case <-hang:
			case <-r.Context().Done():
				return nil, r.Context().Err()
			}
		}
		return remote.RoundTrip(r)
	})
	f.restart()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); f.requests.Run(ctx, make(chan time.Time)) }()
	<-entered
	result := make(chan int, 1)
	go func() {
		w := f.call("POST", "/api/requests", map[string]any{"connectionId": f.connection.ID, "tmdbId": 329865, "qualityProfileId": 7, "rootFolderPath": "/selected-movies"}, true)
		result <- w.Code
	}()
	select {
	case code := <-result:
		require.Equal(t, 200, code)
		t.Logf("movie submission finished while Lidarr hung: %d", code)
	case <-time.After(3 * time.Second):
		t.Errorf("movie submission still blocked after 3s while the background Lidarr check hangs (per-call timeout is 2 minutes per waiting request)")
		close(hang)
		<-result
	}
	select {
	case <-hang:
	default:
		close(hang)
	}
	cancel()
	<-done
}

func TestRequestMusicDeletedWaitingArtistFails(t *testing.T) {
	remote := &musicRemote{t: t, releaseType: "Album", albumMissing: true}
	f, c := newMusicAPI(t, remote)
	id := submitWaitingMusic(t, f, c, "releaseGroupId", musicReleaseID)
	remote.artist = nil
	reads := 0
	f.transport = requestTransport(func(r *http.Request) (*http.Response, error) {
		if r.Method == "GET" && strings.HasSuffix(r.URL.Path, "/api/v1/artist") {
			reads++
		}
		return remote.RoundTrip(r)
	})
	f.restart()
	ticks := make(chan time.Time, 10)
	for range 10 {
		ticks <- time.Unix(1, 0)
	}
	close(ticks)
	changes := f.db.UIChanges()
	f.logs.Reset()
	f.requests.Run(t.Context(), ticks)
	t.Logf("artist reads over startup + 10 ticks: %d", reads)
	t.Logf("error log lines: %d", strings.Count(f.logs.String(), "Waiting music request failed"))
	require.Equal(t, 1, reads, "a terminal failure must stop background checks")
	assertMusicState(t, f, id, "failed", "lidarr artist changed")
	select {
	case <-changes:
	default:
		t.Fatal("terminal background failure must notify the UI")
	}
}

func TestRequestMusicResubmitAfterBackgroundFailureAppliesOnce(t *testing.T) {
	for _, field := range []string{"releaseGroupId", "artistMbid"} {
		t.Run(field, func(t *testing.T) {
			remote := &musicRemote{t: t, releaseType: "Album", albumMissing: true}
			f, c := newMusicAPI(t, remote)
			value := musicReleaseID
			if field == "artistMbid" {
				value = musicArtistID
			}
			id := submitWaitingMusic(t, f, c, field, value)
			remote.albumMissing = false
			remote.completeArtistScan()
			remote.failSearchOnce = true
			runMusicTick(t, f)
			assertMusicState(t, f, id, "waiting", "503")
			w := f.call("POST", "/api/requests", map[string]any{"connectionId": c.ID, field: value}, true)
			var receipt struct{ State, Problem string }
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &receipt))
			t.Logf("resubmit: HTTP %d state=%q problem=%q searches album=%v artist=%d", w.Code, receipt.State, receipt.Problem, remote.searched, remote.artistSearches)
			before := len(remote.searched) + remote.artistSearches
			runMusicTick(t, f)
			after := len(remote.searched) + remote.artistSearches
			t.Logf("after next tick: searches album=%v artist=%d", remote.searched, remote.artistSearches)
			require.Equal(t, "accepted", receipt.State, "a resubmission that applied the request must not stay waiting")
			require.Empty(t, receipt.Problem)
			require.Equal(t, before, after, "the background loop must not apply the request again")
		})
	}
}
