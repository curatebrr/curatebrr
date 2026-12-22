// SPDX-License-Identifier: GPL-2.0-or-later

package arr_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/arr"
	"github.com/curatebrr/curatebrr/internal/auth"
	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
	"github.com/curatebrr/curatebrr/internal/store/storetest"
)

func TestSourceReplacementRejectsInFlightPoll(t *testing.T) {
	for _, ready := range []bool{false, true} {
		name := "backfill"
		if ready {
			name = "poll"
		}
		for _, replacement := range []string{"url", "kind", "url-round-trip"} {
			t.Run(name+"/"+replacement, func(t *testing.T) {
				entered, release := make(chan struct{}), make(chan struct{})
				var once sync.Once
				unblock := func() { once.Do(func() { close(release) }) }
				stage := false
				initial := true
				activeKind := "radarr"
				source := func(block bool) *httptest.Server {
					return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						var value any
						if block && stage && ((!ready && r.URL.Path == "/api/v3/movie") || (ready && r.URL.Path == "/api/v3/history/since")) {
							close(entered)
							select {
							case <-release:
							case <-r.Context().Done():
								return
							}
						}
						switch r.URL.Path {
						case "/api/v3/history/since":
							historyID := int64(11)
							if block && initial {
								historyID = 10
							}
							rows := []any{history(activeKind, historyID, "2026-11-04T10:00:00Z", "downloadFolderImported")}
							value = rows
						case "/api/v3/movie", "/api/v3/series":
							value = []any{movie()}
							if activeKind == "sonarr" {
								value = []any{series()}
							}
						case "/api/v3/movie/7", "/api/v3/series/7":
							value = movie()
							if activeKind == "sonarr" {
								value = series()
							}
						case "/api/v3/episodefile":
							value = []any{}
						default:
							t.Errorf("unexpected request: %s", r.URL.Path)
							w.WriteHeader(http.StatusNotFound)
							return
						}
						assert.NoError(t, json.NewEncoder(w).Encode(value))
					}))
				}
				first, second := source(true), source(false)
				defer first.Close()
				defer second.Close()
				defer unblock()
				db := reviewStore(t)
				c, err := db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Requests: true, Refreshes: true}, Kind: "radarr", URL: first.URL}, "key")
				require.NoError(t, err)
				poller := arr.New(db, zerolog.Nop(), nil)
				if ready {
					require.NoError(t, poller.Poll(t.Context(), c.ID))
					require.NoError(t, poller.Poll(t.Context(), c.ID), "retain an event committed before replacement")
				}
				initial = false
				stage = true
				done := make(chan error, 1)
				go func() { done <- poller.Poll(t.Context(), c.ID) }()
				awaitReviewSignal(t, entered)
				c.URL = second.URL
				if replacement == "kind" {
					c.URL, c.Kind = first.URL, "sonarr"
					c.Uses = &groups.Uses{Requests: true, Refreshes: true}
				}
				_, err = db.UpdateConnection(t.Context(), c, nil)
				require.NoError(t, err)
				if replacement == "url-round-trip" {
					c.URL = first.URL
					_, err = db.UpdateConnection(t.Context(), c, nil)
					require.NoError(t, err)
				}
				unblock()
				require.ErrorIs(t, awaitReviewPoll(t, done), store.ErrArrPollStale, "stale work must be rejected")
				_, hasCursor, err := db.ArrCursor(t.Context(), c.ID)
				require.NoError(t, err)
				assert.False(t, hasCursor, "stale work must not restore progress")
				titles, err := db.ArrTitles(t.Context(), c.ID)
				require.NoError(t, err)
				assert.Empty(t, titles, "stale work must not restore current titles")
				exists, err := db.ArrHasHistoryID(t.Context(), c.ID, 11)
				require.NoError(t, err)
				assert.False(t, exists, "replacement history IDs must remain eligible")
				events, err := db.ArrEvents(t.Context(), c.ID)
				require.NoError(t, err)
				expected := 0
				if ready {
					expected = 1
				}
				assert.Len(t, events, expected, "retain only events committed before replacement")
				stage = false
				activeKind = c.Kind
				require.NoError(t, poller.Poll(t.Context(), c.ID))
				summary, err := db.ArrBackfill(t.Context(), c.ID)
				require.NoError(t, err)
				assert.Zero(t, summary.History, "replacement imports state without history")
				events, err = db.ArrEvents(t.Context(), c.ID)
				require.NoError(t, err)
				require.Len(t, events, expected, "the replacement baseline retains only the existing log")
				require.NoError(t, poller.Poll(t.Context(), c.ID), "new history IDs remain eligible after replacement")
				events, err = db.ArrEvents(t.Context(), c.ID)
				require.NoError(t, err)
				require.Len(t, events, expected+1)
				matches := 0
				for _, event := range events {
					if event.HistoryID == 11 {
						matches++
					}
				}
				assert.Equal(t, 1, matches)
				titles, err = db.ArrTitles(t.Context(), c.ID)
				require.NoError(t, err)
				require.Len(t, titles, 1)
				expectedKey := "/Movies/Movie"
				if c.Kind == "sonarr" {
					expectedKey = "/TV/Show"
				}
				assert.Equal(t, expectedKey, titles[0].Key)
			})
		}
	}
}

func TestFolderImportHistoryRefreshesCurrentFiles(t *testing.T) {
	for _, kind := range []string{"radarr", "sonarr"} {
		t.Run(kind, func(t *testing.T) {
			imported := false
			remote := reviewSource(t, kind, func(w http.ResponseWriter, r *http.Request) bool {
				if r.URL.Path == "/api/v3/history/since" {
					event := "movieFolderImported"
					if kind == "sonarr" {
						event = "seriesFolderImported"
					}
					assert.NoError(t, json.NewEncoder(w).Encode([]any{history(kind, 11, "2026-11-04T11:00:00Z", event)}))
					return true
				}
				if !imported && (r.URL.Path == "/api/v3/movie" || r.URL.Path == "/api/v3/episodefile") {
					value := []any{}
					if kind == "radarr" {
						m := movie()
						delete(m, "movieFile")
						m["hasFile"] = false
						value = []any{m}
					}
					assert.NoError(t, json.NewEncoder(w).Encode(value))
					return true
				}
				return false
			})
			defer remote.Close()
			db := reviewStore(t)
			c, err := db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Requests: true, Refreshes: true}, Kind: kind, URL: remote.URL}, "key")
			require.NoError(t, err)
			poller := arr.New(db, zerolog.Nop(), nil)
			require.NoError(t, poller.Poll(t.Context(), c.ID))
			before, err := db.ArrTitles(t.Context(), c.ID)
			require.NoError(t, err)
			require.Len(t, before, 1)
			require.Empty(t, before[0].Files)
			imported = true
			require.NoError(t, poller.Poll(t.Context(), c.ID))
			titles, err := db.ArrTitles(t.Context(), c.ID)
			require.NoError(t, err)
			require.Len(t, titles, 1)
			require.Len(t, titles[0].Files, 1, "folder import must refresh current files")
			require.False(t, titles[0].Removed)
		})
	}
}

func TestHistoryRefreshMarksDeletedTitlesRemoved(t *testing.T) {
	for _, kind := range []string{"radarr", "sonarr"} {
		t.Run(kind, func(t *testing.T) {
			remote := reviewSource(t, kind, func(w http.ResponseWriter, r *http.Request) bool {
				if r.URL.Path == "/api/v3/history/since" {
					event := "movieFileDeleted"
					if kind == "sonarr" {
						event = "episodeFileDeleted"
					}
					assert.NoError(t, json.NewEncoder(w).Encode([]any{history(kind, 11, "2026-11-04T11:00:00Z", event)}))
					return true
				}
				if r.URL.Path == "/api/v3/movie/7" || r.URL.Path == "/api/v3/series/7" {
					w.WriteHeader(http.StatusNotFound)
					return true
				}
				return false
			})
			defer remote.Close()
			db := reviewStore(t)
			c, err := db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Requests: true, Refreshes: true}, Kind: kind, URL: remote.URL}, "key")
			require.NoError(t, err)
			poller := arr.New(db, zerolog.Nop(), nil)
			require.NoError(t, poller.Poll(t.Context(), c.ID))
			before, err := db.ArrTitles(t.Context(), c.ID)
			require.NoError(t, err)
			require.Len(t, before, 1)
			require.Len(t, before[0].Files, 1)
			require.NoError(t, poller.Poll(t.Context(), c.ID))
			titles, err := db.ArrTitles(t.Context(), c.ID)
			require.NoError(t, err)
			require.Len(t, titles, 1)
			assert.True(t, titles[0].Removed)
			assert.Empty(t, titles[0].Files, "removed files are not current")
			assert.Equal(t, before[0].Key, titles[0].Key, "retain title identity for later confirmation")
			assert.Equal(t, before[0].Path, titles[0].Path)
		})
	}
}

func TestTitleDeleteWebhookMarksTitleRemoved(t *testing.T) {
	hash := webhookPasswordHash()
	for _, kind := range []string{"radarr", "sonarr"} {
		t.Run(kind, func(t *testing.T) {
			remote := reviewSource(t, kind, func(http.ResponseWriter, *http.Request) bool { return false })
			defer remote.Close()
			db := reviewStore(t)
			c, err := db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Requests: true, Refreshes: true}, Kind: kind, URL: remote.URL,
				Webhook: &store.WebhookCredentials{Username: "webhook", PasswordHash: hash}}, "key")
			require.NoError(t, err)
			poller := arr.New(db, zerolog.Nop(), nil)
			require.NoError(t, poller.Poll(t.Context(), c.ID))
			before, err := db.ArrTitles(t.Context(), c.ID)
			require.NoError(t, err)
			require.Len(t, before, 1)
			require.Len(t, before[0].Files, 1)
			payload := `{"eventType":"MovieDelete","movie":{"id":7,"folderPath":"/Movies/Movie","tmdbId":42}}`
			if kind == "sonarr" {
				payload = `{"eventType":"SeriesDelete","series":{"id":7,"path":"/TV/Show","tvdbId":84}}`
			}
			router := chi.NewRouter()
			router.Post("/webhooks/arr/{id}", poller.Webhook)
			req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/webhooks/arr/"+c.ID, strings.NewReader(payload))
			req.SetBasicAuth("webhook", "webhook-password")
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)
			require.Equal(t, http.StatusNoContent, w.Code)
			titles, err := db.ArrTitles(t.Context(), c.ID)
			require.NoError(t, err)
			require.Len(t, titles, 1)
			assert.True(t, titles[0].Removed)
			assert.Empty(t, titles[0].Files)
			assert.Equal(t, before[0].Key, titles[0].Key)
			assert.Equal(t, before[0].Name, titles[0].Name)
			events, err := db.ArrEvents(t.Context(), c.ID)
			require.NoError(t, err)
			require.Len(t, events, 1)
			assert.JSONEq(t, payload, string(events[0].Payload))
		})
	}
}

var webhookPasswordHash = sync.OnceValue(func() string { return auth.HashPassword("webhook-password") })

func reviewStore(t *testing.T) *store.Store {
	t.Helper()
	db, err := storetest.Open(t.Context(), filepath.Join(t.TempDir(), "arr.db"))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	return db
}

func reviewSource(t *testing.T, kind string, intercept func(http.ResponseWriter, *http.Request) bool) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodGet, r.Method, "no refreshes")
		if intercept(w, r) {
			return
		}
		var value any
		switch r.URL.Path {
		case "/api/v3/history/since":
			value = []any{history(kind, 10, "2026-11-04T10:00:00Z", "downloadFolderImported")}
		case "/api/v3/movie":
			value = []any{movie()}
		case "/api/v3/series":
			value = []any{series()}
		case "/api/v3/movie/7":
			value = movie()
		case "/api/v3/series/7":
			value = series()
		case "/api/v3/episode":
			value = []any{}
		case "/api/v3/episodefile":
			value = []any{map[string]any{"id": 4, "path": "/TV/Show/Season 01/current.mkv", "size": 456}}
		default:
			t.Errorf("unexpected request: %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		assert.NoError(t, json.NewEncoder(w).Encode(value))
	}))
}

func TestDeleteWebhookFencesInFlightPoll(t *testing.T) {
	for _, kind := range []string{"radarr", "sonarr"} {
		for _, ready := range []bool{false, true} {
			name := "backfill"
			if ready {
				name = "poll"
			}
			t.Run(kind+"/"+name, func(t *testing.T) {
				deleted := false
				remote := reviewSource(t, kind, func(w http.ResponseWriter, r *http.Request) bool {
					if deleted {
						switch r.URL.Path {
						case "/api/v3/history/since", "/api/v3/movie", "/api/v3/series":
							assert.NoError(t, json.NewEncoder(w).Encode([]any{}))
						default:
							w.WriteHeader(http.StatusNotFound)
						}
						return true
					}
					if r.URL.Path == "/api/v3/history/since" {
						assert.NoError(t, json.NewEncoder(w).Encode([]any{history(kind, 11, "2026-11-04T11:00:00Z", "downloadFolderImported")}))
						return true
					}
					return false
				})
				defer remote.Close()
				db := reviewStore(t)
				c, err := db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Requests: true, Refreshes: true}, Kind: kind, URL: remote.URL,
					Webhook: &store.WebhookCredentials{Username: "webhook", PasswordHash: webhookPasswordHash()}}, "key")
				require.NoError(t, err)
				entered, release := make(chan struct{}), make(chan struct{})
				var once sync.Once
				unblock := func() { once.Do(func() { close(release) }) }
				defer unblock()
				block := false
				poller := arr.New(db, zerolog.Nop(), reviewTransport(func(r *http.Request) (*http.Response, error) {
					response, err := http.DefaultTransport.RoundTrip(r)
					target := "/api/v3/movie"
					if kind == "sonarr" {
						target = "/api/v3/series"
					}
					if ready {
						target = "/api/v3/history/since"
					}
					if err == nil && block && r.URL.Path == target {
						close(entered)
						<-release
					}
					return response, err
				}))
				if ready {
					require.NoError(t, poller.Poll(t.Context(), c.ID))
				}
				block = true
				done := make(chan error, 1)
				go func() { done <- poller.Poll(t.Context(), c.ID) }()
				awaitReviewSignal(t, entered)
				router := chi.NewRouter()
				router.Post("/webhooks/arr/{id}", poller.Webhook)
				payload := `{"eventType":"MovieDelete","movie":{"id":7,"folderPath":"/Movies/Movie","tmdbId":42}}`
				if kind == "sonarr" {
					payload = `{"eventType":"SeriesDelete","series":{"id":7,"path":"/TV/Show","tvdbId":84}}`
				}
				req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/webhooks/arr/"+c.ID, strings.NewReader(payload))
				req.SetBasicAuth("webhook", "webhook-password")
				w := httptest.NewRecorder()
				router.ServeHTTP(w, req)
				require.Equal(t, http.StatusNoContent, w.Code)
				unblock()
				require.ErrorIs(t, awaitReviewPoll(t, done), store.ErrArrPollStale, "a delete webhook must invalidate older file snapshots")
				deleted, block = true, false
				assertRemoved := func() {
					titles, err := db.ArrTitles(t.Context(), c.ID)
					require.NoError(t, err)
					require.Len(t, titles, 1, "keep the deleted title record")
					assert.True(t, titles[0].Removed)
					assert.Empty(t, titles[0].Files)
				}
				assertRemoved()
				require.NoError(t, poller.Poll(t.Context(), c.ID))
				assertRemoved()
			})
		}
	}
}

func TestSourceReplacementRejectsInFlightDeleteWebhook(t *testing.T) {
	for _, kind := range []string{"radarr", "sonarr"} {
		t.Run(kind, func(t *testing.T) {
			first := reviewSource(t, kind, func(http.ResponseWriter, *http.Request) bool { return false })
			second := reviewSource(t, kind, func(http.ResponseWriter, *http.Request) bool { return false })
			defer first.Close()
			defer second.Close()
			db := reviewStore(t)
			c, err := db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Requests: true, Refreshes: true}, Kind: kind, URL: first.URL,
				Webhook: &store.WebhookCredentials{Username: "webhook", PasswordHash: webhookPasswordHash()}}, "key")
			require.NoError(t, err)
			poller := arr.New(db, zerolog.Nop(), nil)
			require.NoError(t, poller.Poll(t.Context(), c.ID))
			router := chi.NewRouter()
			router.Post("/webhooks/arr/{id}", poller.Webhook)
			entered, release := make(chan struct{}), make(chan struct{})
			var once sync.Once
			unblock := func() { once.Do(func() { close(release) }) }
			defer unblock()
			payload := `{"eventType":"MovieDelete","movie":{"id":7,"folderPath":"/Movies/Movie","tmdbId":42}}`
			if kind == "sonarr" {
				payload = `{"eventType":"SeriesDelete","series":{"id":7,"path":"/TV/Show","tvdbId":84}}`
			}
			req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/webhooks/arr/"+c.ID, &reviewBody{Reader: strings.NewReader(payload), entered: entered, release: release})
			req.SetBasicAuth("webhook", "webhook-password")
			done := make(chan *httptest.ResponseRecorder, 1)
			go func() { w := httptest.NewRecorder(); router.ServeHTTP(w, req); done <- w }()
			<-entered // Authentication has snapshotted A before reading the body.
			c.URL = second.URL
			_, err = db.UpdateConnection(t.Context(), c, nil)
			require.NoError(t, err)
			require.NoError(t, poller.Poll(t.Context(), c.ID))
			unblock()
			response := <-done
			assert.Equal(t, http.StatusConflict, response.Code)
			titles, err := db.ArrTitles(t.Context(), c.ID)
			require.NoError(t, err)
			require.Len(t, titles, 1)
			assert.False(t, titles[0].Removed, "A's webhook must not remove B's colliding title")
			assert.Len(t, titles[0].Files, 1)
			events, err := db.ArrEvents(t.Context(), c.ID)
			require.NoError(t, err)
			assert.Empty(t, events, "state-only imports add no history and A's webhook is rejected")
		})
	}
}

type reviewTransport func(*http.Request) (*http.Response, error)

func (f reviewTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type reviewBody struct {
	io.Reader
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func (b *reviewBody) Read(p []byte) (int, error) {
	b.once.Do(func() { close(b.entered); <-b.release })
	return b.Reader.Read(p)
}
func (*reviewBody) Close() error { return nil }

func TestConcurrentTitleDeleteWebhooksBothPersist(t *testing.T) {
	db := reviewStore(t)
	c, err := db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Requests: true, Refreshes: true}, Kind: "radarr", URL: "http://arr.invalid",
		Webhook: &store.WebhookCredentials{Username: "webhook", PasswordHash: webhookPasswordHash()}}, "key")
	require.NoError(t, err)
	poller := arr.New(db, zerolog.Nop(), nil)
	router := chi.NewRouter()
	router.Post("/webhooks/arr/{id}", poller.Webhook)
	release := make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	var workers sync.WaitGroup
	defer func() { unblock(); workers.Wait() }()
	responses := make(chan *httptest.ResponseRecorder, 2)
	// Both requests authenticate the same connection snapshot before either saves.
	for _, payload := range []string{
		`{"eventType":"MovieDelete","movie":{"id":7,"folderPath":"/Movies/First","tmdbId":42}}`,
		`{"eventType":"MovieDelete","movie":{"id":8,"folderPath":"/Movies/Second","tmdbId":43}}`,
	} {
		entered := make(chan struct{})
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/webhooks/arr/"+c.ID,
			&reviewBody{Reader: strings.NewReader(payload), entered: entered, release: release})
		req.SetBasicAuth("webhook", "webhook-password")
		workers.Add(1)
		go func() {
			defer workers.Done()
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)
			responses <- w
		}()
		<-entered
	}
	unblock()
	for range 2 {
		require.Equal(t, http.StatusNoContent, (<-responses).Code)
	}
	titles, err := db.ArrTitles(t.Context(), c.ID)
	require.NoError(t, err)
	require.Len(t, titles, 2)
	for _, title := range titles {
		assert.True(t, title.Removed)
		assert.Empty(t, title.Files)
	}
	events, err := db.ArrEvents(t.Context(), c.ID)
	require.NoError(t, err)
	require.Len(t, events, 2)
}

func awaitReviewSignal(t *testing.T, signal <-chan struct{}) {
	t.Helper()
	select {
	case <-signal:
	case <-time.After(5 * time.Second):
		t.Fatal("expected request did not reach its concurrency checkpoint")
	}
}

func awaitReviewPoll(t *testing.T, done <-chan error) error {
	t.Helper()
	select {
	case err := <-done:
		return err
	case <-time.After(5 * time.Second):
		t.Fatal("poll did not finish after its concurrency checkpoint was released")
		return nil
	}
}
