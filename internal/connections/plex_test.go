// SPDX-License-Identifier: GPL-2.0-or-later

package connections_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/connections"
	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/plex"
	"github.com/curatebrr/curatebrr/internal/store"
	"github.com/curatebrr/curatebrr/internal/store/storetest"
)

type pinRemote struct {
	exchanges int
	libraries int
}

func TestPlexRejectsConflictingCredentialsBeforeAuthorization(t *testing.T) {
	for _, endpoint := range []string{"/", "/libraries", "/saved", "/saved/libraries"} {
		for _, credential := range []string{"explicit-secret", ""} {
			t.Run(endpoint+"/"+credential, func(t *testing.T) {
				db, err := storetest.Open(t.Context(), filepath.Join(t.TempDir(), "connections.db"))
				require.NoError(t, err)
				t.Cleanup(func() { require.NoError(t, db.Close()) })
				saved, err := db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Playback: true}, Kind: "plex", Name: "Original", URL: "https://plex.invalid"}, "original-secret")
				require.NoError(t, err)
				target := strings.Replace(endpoint, "saved", saved.ID, 1)
				method := http.MethodPost
				if endpoint == "/saved" {
					method = http.MethodPut
				}
				remote := &pinRemote{}
				var logs bytes.Buffer
				router := connections.New(db, remote, zerolog.New(&logs)).Routes()
				input := map[string]any{"kind": "plex", "name": "Replacement", "url": "https://plex.invalid", "selectedLibraries": []string{"music"}, "credential": credential, "plexPin": plex.PIN{ID: 1, Code: "code", ClientID: "client"}}
				request := func() *httptest.ResponseRecorder {
					t.Helper()
					body, err := json.Marshal(input)
					require.NoError(t, err)
					r := httptest.NewRequestWithContext(t.Context(), method, target, bytes.NewReader(body))
					r.Header.Set("Content-Type", "application/json")
					response := httptest.NewRecorder()
					router.ServeHTTP(response, r)
					return response
				}
				response := request()
				require.Equal(t, http.StatusBadRequest, response.Code, response.Body.String())
				require.JSONEq(t, `{"error":"Use either plexPin or credential, not both"}`, response.Body.String())
				require.Zero(t, remote.exchanges)
				require.Zero(t, remote.libraries)
				retained, err := db.Connection(t.Context(), saved.ID)
				require.NoError(t, err)
				require.Equal(t, "Original", retained.Name)
				secret, err := db.ConnectionCredential(t.Context(), saved.ID)
				require.NoError(t, err)
				require.Equal(t, "original-secret", secret)
				all, err := db.Connections(t.Context())
				require.NoError(t, err)
				require.Len(t, all, 1)
				for _, secret := range []string{"explicit-secret", "owner-secret", "original-secret"} {
					require.NotContains(t, response.Body.String()+logs.String(), secret)
				}
				delete(input, "credential")
				response = request()
				want := http.StatusOK
				if endpoint == "/" {
					want = http.StatusCreated
				}
				require.Equal(t, want, response.Code, response.Body.String())
				require.Equal(t, 1, remote.exchanges, "the rejected request must leave PIN authorization usable")
			})
		}
	}
}

func TestSavedPlexLibraryDiscoveryUsesStoredCredential(t *testing.T) {
	db, err := storetest.Open(t.Context(), filepath.Join(t.TempDir(), "libraries.db"))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	saved, err := db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Playback: true}, Kind: "plex", Name: "Plex", URL: "https://plex.invalid", Libraries: []store.Library{{ID: "old", Name: "Old Music", Paths: []string{"/old"}}}, SelectedLibraries: []string{"old"}}, "owner-secret")
	require.NoError(t, err)
	remote := &pinRemote{}
	router := connections.New(db, remote, zerolog.Nop()).Routes()
	body := []byte(`{"kind":"plex","name":"Plex","url":"https://plex.invalid","selectedLibraries":[]}`)
	r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/"+saved.ID+"/libraries", bytes.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, r)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.Contains(t, w.Body.String(), `"id":"music"`)
	require.NotContains(t, w.Body.String(), "owner-secret")
	require.Zero(t, remote.exchanges, "editing saved libraries does not require another Plex authorization")
	retained, err := db.Connection(t.Context(), saved.ID)
	require.NoError(t, err)
	require.Equal(t, saved.SelectedLibraries, retained.SelectedLibraries, "discovery alone never saves choices")
}

func (r *pinRemote) StartPIN(context.Context) (plex.PIN, error) {
	return plex.PIN{ID: 1, Code: "code", ClientID: "client"}, nil
}

func (r *pinRemote) PINToken(context.Context, plex.PIN) (string, error) {
	r.exchanges++
	if r.exchanges > 1 {
		return "", plex.ErrPINExpired
	}
	return "owner-secret", nil
}

func (r *pinRemote) Libraries(_ context.Context, _ store.Connection, credential string) ([]store.Library, error) {
	r.libraries++
	if credential != "owner-secret" {
		return nil, plex.ErrUnauthorized
	}
	return []store.Library{{ID: "music", Name: "Music", Paths: []string{"/media/Music"}}}, nil
}

func (*pinRemote) Test(context.Context, store.Connection, string, connections.Probe) (bool, error) {
	return true, nil
}

func TestPlexSaveReusesLibraryAuthorizationAfterPINExpires(t *testing.T) {
	db, err := storetest.Open(t.Context(), filepath.Join(t.TempDir(), "connections.db"))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	remote := &pinRemote{}
	var logs bytes.Buffer
	router := connections.New(db, remote, zerolog.New(&logs)).Routes()
	input := map[string]any{
		"kind": "plex", "url": "https://plex.invalid", "selectedLibraries": []string{"music"},
		"plexPin": plex.PIN{ID: 1, Code: "code", ClientID: "client"},
	}
	request := func(target string) *httptest.ResponseRecorder {
		t.Helper()
		body, marshalErr := json.Marshal(input)
		require.NoError(t, marshalErr)
		r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, target, bytes.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		router.ServeHTTP(response, r)
		require.NotContains(t, response.Body.String(), "owner-secret")
		return response
	}
	response := request("/libraries")
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	// Plex no longer serves the PIN after this first successful exchange.
	response = request("/libraries")
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	input["url"] = "https://changed.invalid"
	before := remote.libraries
	response = request("/libraries")
	require.Equal(t, http.StatusBadRequest, response.Code, response.Body.String())
	require.Equal(t, before, remote.libraries, "cached owner token must not reach a changed server")
	input["url"] = "https://plex.invalid"
	input["selectedLibraries"] = []string{"missing"}
	response = request("/")
	require.Equal(t, http.StatusBadRequest, response.Code, response.Body.String())
	input["selectedLibraries"] = []string{"music"}
	response = request("/")
	require.Equal(t, http.StatusCreated, response.Code, response.Body.String())
	require.Equal(t, 1, remote.exchanges, "library selection and save share the first claimed token")
	var saved store.Connection
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &saved))
	credential, err := db.ConnectionCredential(t.Context(), saved.ID)
	require.NoError(t, err)
	require.Equal(t, "owner-secret", credential)
	require.Equal(t, []string{"music"}, saved.SelectedLibraries)
	// A successful save consumes temporary authorization rather than keeping it
	// available to create another connection after Plex expires the PIN.
	response = request("/")
	require.Equal(t, http.StatusGone, response.Code, response.Body.String())
	require.NotContains(t, logs.String(), "owner-secret")
}

type replacingPINRemote struct {
	pinRemote
	starts  int64
	claimed map[plex.PIN]bool
}

func (r *replacingPINRemote) StartPIN(context.Context) (plex.PIN, error) {
	r.starts++
	return plex.PIN{ID: r.starts, Code: "code", ClientID: "client"}, nil
}

func (r *replacingPINRemote) PINToken(_ context.Context, pin plex.PIN) (string, error) {
	if r.claimed[pin] {
		return "", plex.ErrPINExpired
	}
	r.claimed[pin] = true
	return "owner-secret", nil
}

func TestPlexNewSignInReplacesPendingAuthorizationAndSaveClearsIt(t *testing.T) {
	db, err := storetest.Open(t.Context(), filepath.Join(t.TempDir(), "connections.db"))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	remote := &replacingPINRemote{claimed: make(map[plex.PIN]bool)}
	router := connections.New(db, remote, zerolog.Nop()).Routes()
	var pin plex.PIN
	start := func() {
		t.Helper()
		response := httptest.NewRecorder()
		router.ServeHTTP(response, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/plex/pins", nil))
		require.Equal(t, http.StatusCreated, response.Code, response.Body.String())
		require.NoError(t, json.Unmarshal(response.Body.Bytes(), &pin))
	}
	request := func(target string) *httptest.ResponseRecorder {
		t.Helper()
		body, err := json.Marshal(map[string]any{"kind": "plex", "url": "https://plex.invalid", "selectedLibraries": []string{"music"}, "plexPin": pin})
		require.NoError(t, err)
		r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, target, bytes.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		router.ServeHTTP(response, r)
		require.NotContains(t, response.Body.String(), "owner-secret")
		return response
	}
	start()
	require.Equal(t, http.StatusOK, request("/libraries").Code)
	oldPIN := pin
	start()
	newPIN := pin
	pin = oldPIN
	require.Equal(t, http.StatusGone, request("/libraries").Code, "new sign-in discards the previously claimed token")
	pin = newPIN
	require.Equal(t, http.StatusOK, request("/libraries").Code)
	// A caller can submit another claimed PIN directly, without starting it here.
	pin.ID++
	latestPIN := pin
	require.Equal(t, http.StatusOK, request("/libraries").Code)
	pin = newPIN
	require.Equal(t, http.StatusGone, request("/libraries").Code, "only one claimed token may remain pending")
	pin = latestPIN
	require.Equal(t, http.StatusOK, request("/libraries").Code, "a stale PIN failure must not discard the current token")
	require.Equal(t, http.StatusCreated, request("/").Code)
	response := request("/")
	require.Equal(t, http.StatusGone, response.Code, "saving must clear the claimed token: %s", response.Body.String())
	saved, err := db.Connections(t.Context())
	require.NoError(t, err)
	require.Len(t, saved, 1)
}

type blockingPINRemote struct {
	pinRemote
	started chan struct{}
	release chan struct{}
	once    sync.Once
	calls   atomic.Int32
}

func (r *blockingPINRemote) PINToken(ctx context.Context, _ plex.PIN) (string, error) {
	r.calls.Add(1)
	r.once.Do(func() { close(r.started) })
	select {
	case <-r.release:
		return "owner-secret", nil
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

func TestCancelledPlexLibraryRequestDoesNotRepeatOrCancelSharedExchange(t *testing.T) {
	db, err := storetest.Open(t.Context(), filepath.Join(t.TempDir(), "connections.db"))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	remote := &blockingPINRemote{started: make(chan struct{}), release: make(chan struct{})}
	router := connections.New(db, remote, zerolog.Nop()).Routes()
	body := []byte(`{"kind":"plex","url":"https://plex.invalid","plexPin":{"id":1,"code":"code","clientId":"client"}}`)
	request := func(ctx context.Context) *httptest.ResponseRecorder {
		r := httptest.NewRequestWithContext(ctx, http.MethodPost, "/libraries", bytes.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		router.ServeHTTP(response, r)
		return response
	}
	first := make(chan *httptest.ResponseRecorder, 1)
	go func() { first <- request(t.Context()) }()
	select {
	case <-remote.started:
	case <-time.After(5 * time.Second):
		t.Fatal("first Plex exchange did not start")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	response := request(ctx)
	require.Equal(t, http.StatusBadGateway, response.Code, response.Body.String())
	require.EqualValues(t, 1, remote.calls.Load(), "cancelled follower must not exchange the PIN again")
	close(remote.release)
	select {
	case response = <-first:
		require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	case <-time.After(5 * time.Second):
		t.Fatal("first Plex exchange did not finish")
	}
	response = request(t.Context())
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.EqualValues(t, 1, remote.calls.Load())
}

func TestPlexNewSignInDoesNotRepeatInFlightExchange(t *testing.T) {
	db, err := storetest.Open(t.Context(), filepath.Join(t.TempDir(), "connections.db"))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	remote := &blockingPINRemote{started: make(chan struct{}), release: make(chan struct{})}
	router := connections.New(db, remote, zerolog.Nop()).Routes()
	request := func(ctx context.Context) *httptest.ResponseRecorder {
		body := []byte(`{"kind":"plex","url":"https://plex.invalid","plexPin":{"id":1,"code":"code","clientId":"client"}}`)
		r := httptest.NewRequestWithContext(ctx, http.MethodPost, "/libraries", bytes.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		router.ServeHTTP(response, r)
		return response
	}
	first := make(chan *httptest.ResponseRecorder, 1)
	go func() { first <- request(t.Context()) }()
	select {
	case <-remote.started:
	case <-time.After(5 * time.Second):
		t.Fatal("first Plex exchange did not start")
	}
	response := httptest.NewRecorder()
	router.ServeHTTP(response, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/plex/pins", nil))
	require.Equal(t, http.StatusCreated, response.Code)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	response = request(ctx)
	require.Equal(t, http.StatusBadGateway, response.Code)
	require.EqualValues(t, 1, remote.calls.Load(), "new sign-in must preserve the unfinished PIN exchange for followers")
	close(remote.release)
	select {
	case response = <-first:
		require.Equal(t, http.StatusOK, response.Code)
	case <-time.After(5 * time.Second):
		t.Fatal("first Plex exchange did not finish")
	}
	response = request(t.Context())
	require.Equal(t, http.StatusOK, response.Code)
	require.EqualValues(t, 2, remote.calls.Load(), "a token from the discarded sign-in must not remain cached")
}

type overlappingSaveRemote struct {
	pinRemote
	exchanges   atomic.Int32
	reads       atomic.Int32
	saveStarted [2]chan struct{}
	releaseSave [2]chan struct{}
}

func (r *overlappingSaveRemote) PINToken(context.Context, plex.PIN) (string, error) {
	if r.exchanges.Add(1) > 2 {
		return "", plex.ErrPINExpired
	}
	return "owner-secret", nil
}

func (r *overlappingSaveRemote) Libraries(ctx context.Context, _ store.Connection, _ string) ([]store.Library, error) {
	if read := r.reads.Add(1); read == 2 || read == 3 {
		i := read - 2
		close(r.saveStarted[i])
		select {
		case <-r.releaseSave[i]:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return []store.Library{{ID: "music", Name: "Music", Paths: []string{"/media/Music"}}}, nil
}

func TestOlderPlexSaveCannotConsumeNewLibraryAuthorization(t *testing.T) {
	db, err := storetest.Open(t.Context(), filepath.Join(t.TempDir(), "connections.db"))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	remote := &overlappingSaveRemote{
		saveStarted: [2]chan struct{}{make(chan struct{}), make(chan struct{})},
		releaseSave: [2]chan struct{}{make(chan struct{}), make(chan struct{})},
	}
	router := connections.New(db, remote, zerolog.Nop()).Routes()
	request := func(target string) *httptest.ResponseRecorder {
		body := []byte(`{"kind":"plex","url":"https://plex.invalid","selectedLibraries":["music"],"plexPin":{"id":1,"code":"code","clientId":"client"}}`)
		r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, target, bytes.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		router.ServeHTTP(response, r)
		return response
	}
	response := request("/libraries")
	require.Equal(t, http.StatusOK, response.Code)
	saved := [2]chan *httptest.ResponseRecorder{make(chan *httptest.ResponseRecorder, 1), make(chan *httptest.ResponseRecorder, 1)}
	for i := range saved {
		go func() { saved[i] <- request("/") }()
		select {
		case <-remote.saveStarted[i]:
		case <-time.After(5 * time.Second):
			t.Fatal("overlapping Plex save did not start")
		}
	}
	close(remote.releaseSave[0])
	select {
	case response = <-saved[0]:
		require.Equal(t, http.StatusCreated, response.Code)
	case <-time.After(5 * time.Second):
		t.Fatal("first Plex save did not finish")
	}
	// The first save consumed the original grant. This library request claims a
	// new grant before Plex expires the PIN, while the older second save waits.
	response = request("/libraries")
	require.Equal(t, http.StatusOK, response.Code)
	close(remote.releaseSave[1])
	select {
	case response = <-saved[1]:
		require.Equal(t, http.StatusCreated, response.Code)
	case <-time.After(5 * time.Second):
		t.Fatal("second Plex save did not finish")
	}
	response = request("/")
	require.Equal(t, http.StatusCreated, response.Code, "new library grant must survive the older save: %s", response.Body.String())
	require.EqualValues(t, 2, remote.exchanges.Load())
}
