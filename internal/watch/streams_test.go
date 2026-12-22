// SPDX-License-Identifier: GPL-2.0-or-later

package watch

import (
	"context"
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
)

type fakeSiloSessions struct {
	mu       sync.Mutex
	status   int
	sessions []map[string]any
	reads    int
	serverID string
	// onIdentity and onSessions run inside those requests, for example to let a fake clock pass.
	onIdentity func()
	onSessions func()
}

func (f *fakeSiloSessions) set(status int, sessions ...map[string]any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.status, f.sessions = status, sessions
}

func (f *fakeSiloSessions) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.reads
}

func streamRig(t *testing.T) (*repairPlex, *fakeSiloSessions, store.Connection) {
	t.Helper()
	plex := newRepairPlex(t)
	silo := &fakeSiloSessions{status: 200, serverID: "silo-server"}
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v2/system/identity" {
			silo.mu.Lock()
			defer silo.mu.Unlock()
			if silo.onIdentity != nil {
				silo.onIdentity()
			}
			assert.NoError(t, json.MarshalWrite(w, map[string]any{"server_id": silo.serverID}))
			return
		}
		if r.URL.Path != "/api/v2/admin/sessions" {
			t.Errorf("unexpected %s", r.URL)
			w.WriteHeader(404)
			return
		}
		assert.Empty(t, r.Header.Get("X-Profile-Id"))
		silo.mu.Lock()
		defer silo.mu.Unlock()
		silo.reads++
		if silo.onSessions != nil {
			silo.onSessions()
		}
		w.WriteHeader(silo.status)
		if silo.status == 200 {
			assert.NoError(t, json.MarshalWrite(w, map[string]any{"items": silo.sessions, "page": map[string]any{"has_more": false}}))
		}
	}))
	t.Cleanup(remote.Close)
	c, err := plex.db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Playback: true}, Kind: "silo", Name: "Silo", URL: remote.URL}, "fake")
	require.NoError(t, err)
	return plex, silo, c
}

func siloSession(id, title string, started time.Time, paused bool, position float64) map[string]any {
	return map[string]any{
		"session_id": id, "user_id": "7", "profile_id": "p", "profile_name": "Mara", "media_item_id": "movie-tmdb-603",
		"media_title": title, "media_type": "movie", "play_method": "direct", "file_duration": 7200,
		"started_at": started.Format(time.RFC3339), "updated_at": started.Format(time.RFC3339),
		"position_seconds": position, "is_paused": paused, "stream_location": "remote", "client_name": "Infuse",
	}
}

func TestStreamsMergeAcrossMediaServersOldestFirst(t *testing.T) {
	plex, silo, siloConnection := streamRig(t)
	plex.stream(30, "playing")
	plex.poll(t) // Plex stream starts at 00:00:00; its stored sample is the recorder's state
	silo.set(200,
		siloSession("late", "The Matrix", plex.at.Add(time.Minute), false, 10),
		siloSession("early", "Heat", plex.at.Add(-time.Hour), true, 3600),
	)

	list, err := plex.svc.Streams(t.Context())
	require.NoError(t, err)

	ids := make([]string, 0, len(list.Items))
	for _, s := range list.Items {
		ids = append(ids, s.ID)
	}
	assert.Equal(t, []string{"silo:" + siloConnection.ID + ":early", "plex:" + plex.c.ID + ":one", "silo:" + siloConnection.ID + ":late"}, ids)
	require.NotNil(t, list.Count)
	assert.Equal(t, 3, *list.Count)
	early := list.Items[0]
	assert.Equal(t, "Mara", early.ViewerName)
	assert.Equal(t, "paused", *early.State)
	assert.Equal(t, int64(603), *early.TMDBID)
	assert.Equal(t, "direct_play", *early.PlayMethod)
	assert.Equal(t, "remote", *early.StreamLocation)
	assert.Nil(t, early.PausedSeconds, "Silo does not report paused time for a live stream")
	assert.Equal(t, "silo", early.RecordedBy)
	recorded := list.Items[1]
	assert.Equal(t, "playing", *recorded.State)
	assert.Equal(t, "Shared", recorded.ViewerName)
	assert.InDelta(t, 30.0, *recorded.PositionSeconds, 0)
	assert.Equal(t, "recorder", recorded.RecordedBy)
	assert.Nil(t, recorded.ViewerID, "a viewer without a play has nothing to link to yet")
}

func TestFirstStreamUsesTheLinkedUsernameUntilUnlinked(t *testing.T) {
	ctx := t.Context()
	plex := newRepairPlex(t)
	owner, err := plex.db.CreateOwner(ctx, "u1", "alex", "hash")
	require.NoError(t, err)
	require.NoError(t, plex.db.LinkAccount(ctx, owner, store.LinkedAccount{
		Kind: "plex", AccountID: "42", Name: "Shared",
		Viewers: []store.LinkedViewer{{ServerID: plex.machine, NativeID: "42", Name: "Shared"}},
	}))
	plex.stream(30, "playing")
	plex.poll(t)

	check := func(name string) {
		t.Helper()
		list, err := plex.svc.Streams(ctx)
		require.NoError(t, err)
		require.Len(t, list.Items, 1)
		assert.Equal(t, name, list.Items[0].ViewerName)
		assert.Nil(t, list.Items[0].ViewerID)
	}
	check("alex")
	require.NoError(t, plex.db.UnlinkAccount(ctx, owner.ID, "plex"))
	check("Shared")
}

func TestStreamsSiloOutageIsUnknownNotZero(t *testing.T) {
	plex, silo, siloConnection := streamRig(t)
	plex.stream(30, "playing")
	plex.poll(t)
	silo.set(503)

	list, err := plex.svc.Streams(t.Context())
	require.NoError(t, err)

	assert.Nil(t, list.Count, "the total is Unknown while a media server does not answer")
	require.Len(t, list.Servers, 2)
	assert.Equal(t, []string{"plex", "silo"}, []string{list.Servers[0].Kind, list.Servers[1].Kind}, "servers read Plex then Silo whatever their IDs")
	for _, server := range list.Servers {
		if server.ConnectionID == siloConnection.ID {
			assert.False(t, server.Available)
			assert.Nil(t, server.Count)
			assert.NotNil(t, server.FailedAt)
		} else {
			assert.True(t, server.Available)
			assert.Equal(t, 1, *server.Count)
		}
	}
	require.Len(t, list.Items, 1, "Plex streams still show")
	assert.Equal(t, "plex", list.Items[0].ServerKind)
}

func TestStreamsPlexRecorderFailureIsUnknown(t *testing.T) {
	plex, _, _ := streamRig(t)
	plex.stream(30, "playing")
	plex.poll(t)
	plex.status = 500
	require.Error(t, plex.svc.Poll(t.Context(), plex.c.ID))

	list, err := plex.svc.Streams(t.Context())
	require.NoError(t, err)

	assert.Nil(t, list.Count)
	assert.Empty(t, list.Items, "a stream the recorder cannot see is not shown as still playing")
	for _, server := range list.Servers {
		assert.Equal(t, server.Kind == "silo", server.Available, server.Kind)
	}
}

func TestStreamsShareOneSiloReadPerInterval(t *testing.T) {
	plex, silo, _ := streamRig(t)
	silo.set(503)
	for range 3 {
		_, err := plex.svc.Streams(t.Context())
		require.NoError(t, err)
	}
	assert.Equal(t, 1, silo.count(), "a failed read is cached too, so Silo is asked again only after the interval")
	plex.at = plex.at.Add(SiloSessionTTL)
	_, err := plex.svc.Streams(t.Context())
	require.NoError(t, err)
	assert.Equal(t, 2, silo.count())
}

func TestStreamWatchReadsOnlyWhileListenedAndAnnouncesChanges(t *testing.T) {
	plex, silo, _ := streamRig(t)
	start := plex.at
	silo.set(200, siloSession("a", "Heat", start, false, 100))
	tick := func() { plex.at = plex.at.Add(SiloSessionTTL); plex.svc.checkStreams(t.Context()) }

	tick()
	tick()
	assert.Equal(t, 0, silo.count(), "nobody listens, so Silo is never asked")

	release := plex.svc.ListenStreams()
	tick()
	changes := plex.svc.StreamChanges()
	silo.set(200, siloSession("a", "Heat", start, false, 100+2*SiloSessionTTL.Seconds()))
	silo.sessions[0]["updated_at"] = plex.at.Add(SiloSessionTTL).Format(time.RFC3339)
	tick()
	select {
	case <-changes:
		t.Fatal("steady playback is not a change")
	default:
	}
	silo.set(200, siloSession("a", "Heat", start, true, 110))
	tick()
	select {
	case <-changes:
	default:
		t.Fatal("pausing is a change")
	}
	changes = plex.svc.StreamChanges()
	silo.set(200)
	tick()
	select {
	case <-changes:
	default:
		t.Fatal("a stream that ends is a change")
	}
	release()
	reads := silo.count()
	tick()
	assert.Equal(t, reads, silo.count())
}

func TestStreamsMixCachedAndDueSiloReads(t *testing.T) {
	plex, silo, first := streamRig(t)
	silo.set(200, siloSession("a", "Heat", plex.at, false, 10))
	_, err := plex.svc.Streams(t.Context())
	require.NoError(t, err)
	plex.at = plex.at.Add(4 * time.Second)
	second, err := plex.db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Playback: true}, Kind: "silo", Name: "Silo 2", URL: first.URL}, "fake")
	require.NoError(t, err)
	_, err = plex.svc.Streams(t.Context())
	require.NoError(t, err)
	plex.at = plex.at.Add(time.Second) // the first connection is due again; the second is still cached

	list, err := plex.svc.Streams(t.Context())
	require.NoError(t, err)

	for _, server := range list.Servers[1:] {
		require.True(t, server.Available, server.Name)
		assert.Equal(t, 1, *server.Count, server.Name)
	}
	assert.ElementsMatch(t, []string{"silo:" + first.ID + ":a", "silo:" + second.ID + ":a"}, []string{list.Items[0].ID, list.Items[1].ID})
	assert.Equal(t, 3, silo.count())
}

func TestStreamChangeAfterAClientReadIsAnnounced(t *testing.T) {
	for _, listenFirst := range []bool{true, false} {
		plex, silo, _ := streamRig(t)
		silo.set(200)
		release := func() {}
		if listenFirst {
			release = plex.svc.ListenStreams()
		}
		page, err := plex.svc.Streams(t.Context()) // the page's GET /api/streams
		require.NoError(t, err)
		require.Empty(t, page.Items)
		if !listenFirst {
			release = plex.svc.ListenStreams()
		}
		changes := plex.svc.StreamChanges()
		silo.set(200, siloSession("a", "Heat", plex.at, true, 100)) // starts before the watcher's first tick
		plex.at = plex.at.Add(SiloSessionTTL)
		plex.svc.checkStreams(t.Context())
		select {
		case <-changes:
		default:
			t.Fatalf("listen first %v: the stream that started after the page read was never announced", listenFirst)
		}
		release()
	}
}

func TestStreamsAnswerWithoutWaitingOnASlowSilo(t *testing.T) {
	plex := newRepairPlex(t)
	plex.svc.siloWait = 200 * time.Millisecond
	plex.stream(30, "playing")
	plex.poll(t)
	var reads atomic.Int32
	answer := make(chan struct{})
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v2/system/identity" {
			_, _ = w.Write([]byte(`{"server_id":"silo-server"}`))
			return
		}
		reads.Add(1)
		<-answer
		_, _ = w.Write([]byte(`{"items":[],"page":{"has_more":false}}`))
	}))
	t.Cleanup(slow.Close)
	t.Cleanup(func() {
		select {
		case <-answer:
		default:
			close(answer)
		}
	})
	_, err := plex.db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Playback: true}, Kind: "silo", Name: "Silo", URL: slow.URL}, "fake")
	require.NoError(t, err)

	plex.poll(t)
	for range 2 {
		began := time.Now()
		list, err := plex.svc.Streams(t.Context())
		require.NoError(t, err)
		assert.Less(t, time.Since(began), plex.svc.siloWait*3/2, "a slow Silo holds the list no longer than siloWait")
		assert.Nil(t, list.Count, "the total is Unknown while Silo has not answered")
		require.Len(t, list.Items, 1, "Plex streams show at once")
		assert.True(t, list.Servers[0].Available)
		assert.False(t, list.Servers[1].Available)
		assert.NotNil(t, list.Servers[1].FailedAt)
	}
	assert.Equal(t, int32(1), reads.Load(), "a read in flight is not started again")

	gone, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	began := time.Now()
	_, _ = plex.svc.Streams(gone)
	assert.Less(t, time.Since(began), plex.svc.siloWait, "a caller that leaves is not held for Silo")

	joined := make(chan struct{})
	go func() { plex.svc.live.reads.Wait(); close(joined) }()
	select {
	case <-joined:
		t.Error("shared Silo read still running")
	case <-time.After(20 * time.Millisecond):
	}
	close(answer)
	<-joined
	list, err := plex.svc.Streams(t.Context())
	require.NoError(t, err)
	require.NotNil(t, list.Count, "the finished read serves the next list")
	assert.Equal(t, 1, *list.Count)
	assert.Equal(t, int32(1), reads.Load())
}

func TestShutdownCancelsSiloRead(t *testing.T) {
	plex := newRepairPlex(t)
	plex.svc.siloWait = 100 * time.Millisecond
	started, stopped := make(chan struct{}), make(chan struct{})
	slow := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v2/system/identity" {
			close(started)
			<-r.Context().Done()
			close(stopped)
		}
	}))
	defer slow.Close()
	defer slow.CloseClientConnections()
	_, err := plex.db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Playback: true}, Kind: "silo", Name: "Silo", URL: slow.URL}, "fake")
	require.NoError(t, err)
	caller, cancel := context.WithCancel(t.Context())
	defer cancel()
	_, err = plex.svc.Streams(caller)
	require.NoError(t, err)
	cancel()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("Silo read did not start")
	}
	select {
	case <-stopped:
		t.Fatal("caller cancelled a shared read")
	default:
	}
	joined := make(chan struct{})
	go func() { plex.svc.StopStreams(); close(joined) }()
	for _, done := range []chan struct{}{stopped, joined} {
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatal("Silo read survived shutdown")
		}
	}
}

func TestSiloStreamsReadTheEndpointStoredWithTheCredential(t *testing.T) {
	plex, silo, moved := streamRig(t)
	silo.set(200)
	var former atomic.Int32
	old := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		former.Add(1)
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	t.Cleanup(old.Close)
	newURL := moved.URL
	moved.URL = old.URL
	moved, err := plex.db.UpdateConnection(t.Context(), moved, nil)
	require.NoError(t, err)
	listed, err := plex.db.Connections(t.Context()) // the list a stream read starts from
	require.NoError(t, err)
	moved.URL = newURL
	_, err = plex.db.UpdateConnection(t.Context(), moved, new("rotated"))
	require.NoError(t, err)

	rt, err := plex.db.Runtime(t.Context())
	require.NoError(t, err)
	reads := plex.svc.siloReads(listed, plex.at, rt)
	<-reads[moved.ID].done

	assert.Zero(t, former.Load(), "the rotated credential never goes to the former endpoint")
	assert.Equal(t, 1, silo.count())
}

func TestSiloReadsStayAnIntervalApartAfterASlowIdentity(t *testing.T) {
	plex, silo, _ := streamRig(t)
	silo.set(200)
	var mu sync.Mutex
	clock := plex.at
	advance := func(d time.Duration) {
		mu.Lock()
		defer mu.Unlock()
		clock = clock.Add(d)
	}
	plex.svc.now = func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return clock
	}
	silo.onIdentity = func() { advance(4 * time.Second) }

	_, err := plex.svc.Streams(t.Context())
	require.NoError(t, err)
	require.Equal(t, 1, silo.count())

	advance(time.Second) // five seconds after the read began, one after it finished
	_, err = plex.svc.Streams(t.Context())
	require.NoError(t, err)
	assert.Equal(t, 1, silo.count(), "the interval counts from the finished read, not its start")

	advance(SiloSessionTTL - time.Second)
	_, err = plex.svc.Streams(t.Context())
	require.NoError(t, err)
	assert.Eventually(t, func() bool { return silo.count() == 2 }, 5*time.Second, 10*time.Millisecond)
}

func TestSlowSiloSessionsStayShownAfterTheyArrive(t *testing.T) {
	plex, silo, _ := streamRig(t)
	silo.set(200, siloSession("a", "Heat", plex.at, false, 10))
	var mu sync.Mutex
	clock := plex.at
	plex.svc.now = func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return clock
	}
	silo.onSessions = func() {
		mu.Lock()
		defer mu.Unlock()
		clock = clock.Add(SiloSessionTTL + time.Second) // the sessions request outlasts the interval
	}

	_, err := plex.svc.Streams(t.Context())
	require.NoError(t, err)
	list, err := plex.svc.Streams(t.Context())
	require.NoError(t, err)

	assert.Equal(t, 1, silo.count(), "a result that just arrived is not read again")
	require.Len(t, list.Items, 1)
	assert.Equal(t, "Heat", *list.Items[0].Title)
}

func TestAStoppedSiloStreamLeavesWithinOneIntervalOfTheLastRead(t *testing.T) {
	plex, silo, _ := streamRig(t)
	silo.set(200, siloSession("a", "Heat", plex.at, false, 10))
	var mu sync.Mutex
	clock := plex.at
	advance := func(d time.Duration) {
		mu.Lock()
		defer mu.Unlock()
		clock = clock.Add(d)
	}
	plex.svc.now = func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return clock
	}
	silo.onSessions = func() { advance(200 * time.Millisecond) } // each sessions request takes a moment
	release := plex.svc.ListenStreams()
	t.Cleanup(release)
	list, err := plex.svc.Streams(t.Context())
	require.NoError(t, err)
	require.Len(t, list.Items, 1)
	silo.set(200)

	// RunStreams checks once per StreamCheckInterval while a page listens. The stream must
	// leave within one interval of the last read finishing, plus a second.
	// Ticks come at fixed times, whatever the requests took.
	began := plex.at
	for elapsed := StreamCheckInterval; elapsed <= 200*time.Millisecond+SiloSessionTTL+time.Second; elapsed += StreamCheckInterval {
		mu.Lock()
		clock = began.Add(elapsed)
		mu.Unlock()
		plex.svc.checkStreams(t.Context())
	}
	list, err = plex.svc.Streams(t.Context())
	require.NoError(t, err)
	assert.Empty(t, list.Items, "the next read starts at the first check after the interval, not a whole interval later")
	assert.Equal(t, 2, silo.count())
}

func TestSiloStreamsLinkViewersOnlyOnTheInstallationThatReportedThem(t *testing.T) {
	plex, silo, c := streamRig(t)
	require.NoError(t, plex.db.BeginWatchSync(t.Context(), c, "former-server"))
	ended := plex.at.Add(-time.Hour).Format(store.WatchTimeFormat)
	require.NoError(t, plex.db.SaveWatchPage(t.Context(), c, "former-server", []store.ViewerPlay{{
		Viewer: store.Viewer{NativeID: "7/p", Name: "Mara"},
		Play:   store.Play{ServerKind: "silo", ServerID: "former-server", NativeID: "old", Source: "silo", StartedAt: ended, EndedAt: ended},
	}}, nil, true))
	silo.set(200, siloSession("a", "Heat", plex.at, false, 10))
	silo.serverID = "repointed-server"

	list, err := plex.svc.Streams(t.Context())
	require.NoError(t, err)
	require.Len(t, list.Items, 1)
	assert.Nil(t, list.Items[0].ViewerID, "the same user and profile on another installation is another viewer")

	silo.serverID = "former-server"
	_, err = plex.db.UpdateConnection(t.Context(), c, new("rotated")) // a new revision reads the identity again
	require.NoError(t, err)
	list, err = plex.svc.Streams(t.Context())
	require.NoError(t, err)
	require.NotNil(t, list.Items[0].ViewerID)
}

func TestStreamsChangeWhenTheLinkedViewerChanges(t *testing.T) {
	plex, silo, c := streamRig(t)
	silo.set(200, siloSession("a", "Heat", plex.at, true, 10))
	_, err := plex.svc.Streams(t.Context())
	require.NoError(t, err)
	changes := plex.svc.StreamChanges()
	_, err = plex.svc.Streams(t.Context())
	require.NoError(t, err)
	select {
	case <-changes:
		t.Fatal("the same list is not a change")
	default:
	}

	require.NoError(t, plex.db.BeginWatchSync(t.Context(), c, "silo-server"))
	ended := plex.at.Add(-time.Hour).Format(store.WatchTimeFormat)
	require.NoError(t, plex.db.SaveWatchPage(t.Context(), c, "silo-server", []store.ViewerPlay{{
		Viewer: store.Viewer{NativeID: "7/p", Name: "Mara"},
		Play:   store.Play{ServerKind: "silo", ServerID: "silo-server", NativeID: "old", Source: "silo", StartedAt: ended, EndedAt: ended},
	}}, nil, true))
	list, err := plex.svc.Streams(t.Context())
	require.NoError(t, err)
	require.NotNil(t, list.Items[0].ViewerID)
	select {
	case <-changes:
	default:
		t.Fatal("linking the stream to a viewer is a change")
	}
}
