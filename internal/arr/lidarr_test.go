// SPDX-License-Identifier: GPL-2.0-or-later

package arr_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/arr"
	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
	"github.com/curatebrr/curatebrr/internal/store/storetest"
)

// Source-derived variants, not recordings. Payload fields follow Lidarr/Lidarr
// 0da14541927e22c7e5f6edc0dbe929ffdd8ad402, src/NzbDrone.Core/Notifications/
// Webhook/WebhookBase.cs and WebhookRenamedTrackFile.cs.
func TestLidarrFolderSelectionAndIgnoredNotifications(t *testing.T) {
	db := reviewStore(t)
	storetest.RefreshTarget(t, db)
	credentials := &store.WebhookCredentials{Username: "webhook", PasswordHash: webhookPasswordHash()}
	poller := arr.New(db, zerolog.Nop(), nil)
	router := chi.NewRouter()
	router.Post("/webhooks/arr/{id}", poller.Webhook)
	for _, test := range []struct {
		name, payload string
		status        int
		folders       []string
	}{
		{"moved rename", `{"eventType":"Rename","renamedTrackFiles":[{"previousPath":"/Music/Artist/Old/01.flac","path":"/Music/Artist/New/01.flac"}]}`, 204, []string{"/Music/Artist/Old", "/Music/Artist/New"}},
		{"multi-disc import", `{"eventType":"Download","trackFiles":[{"path":"/Music/Artist/Album/CD1/01.flac"},{"path":"/Music/Artist/Album/CD2/01.flac"}]}`, 204, []string{"/Music/Artist/Album/CD1", "/Music/Artist/Album/CD2"}},
		{"artist fallback", `{"eventType":"Download","artist":{"path":"/Music/Artist"}}`, 204, []string{"/Music/Artist"}},
		{"test", `{"eventType":"Test","artist":{"path":"C:\\testpath"}}`, 204, nil},
		{"grab", `{"eventType":"Grab","artist":{"path":"/Music/Artist"}}`, 204, nil},
		{"retag", `{"eventType":"Retag","trackFile":{"path":"/Music/Artist/Album/01.flac"}}`, 204, nil},
		{"import failure", `{"eventType":"ImportFailure","artist":{"path":"/Music/Artist"}}`, 204, nil},
		{"bad JSON", `{`, 400, nil},
		{"no path", `{"eventType":"Download"}`, 400, nil},
		{"relative track", `{"eventType":"Download","trackFiles":[{"path":"relative/01.flac"}],"artist":{"path":"/Music/Artist"}}`, 400, nil},
		{"root fallback", `{"eventType":"AlbumDelete","artist":{"path":"/"}}`, 400, nil},
		{"root parent", `{"eventType":"Download","trackFiles":[{"path":"/01.flac"}]}`, 400, nil},
		{"invalid second path is atomic", `{"eventType":"Rename","renamedTrackFiles":[{"previousPath":"/Music/Artist/Album/01.flac","path":"relative/01.flac"}]}`, 400, nil},
	} {
		t.Run(test.name, func(t *testing.T) {
			c, err := db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Requests: true, Refreshes: true}, Kind: "lidarr", URL: "http://lidarr.invalid", Webhook: credentials}, "key")
			require.NoError(t, err)
			req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/webhooks/arr/"+c.ID, strings.NewReader(test.payload))
			req.SetBasicAuth("webhook", "webhook-password")
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)
			require.Equal(t, test.status, w.Code, w.Body.String())
			events, err := db.ArrEvents(t.Context(), c.ID)
			require.NoError(t, err)
			folders := make([]string, 0, len(events))
			for _, event := range events {
				folders = append(folders, event.TitleKey)
			}
			require.ElementsMatch(t, test.folders, folders)
		})
	}
}

func TestLidarrInFlightWebhookCannotWriteAfterSourceChange(t *testing.T) {
	for _, change := range []string{"replace", "replace and restore", "delete"} {
		t.Run(change, func(t *testing.T) {
			db := reviewStore(t)
			storetest.RefreshTarget(t, db)
			c, err := db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Requests: true, Refreshes: true}, Kind: "lidarr", URL: "http://first.invalid",
				Webhook: &store.WebhookCredentials{Username: "webhook", PasswordHash: webhookPasswordHash()}}, "key")
			require.NoError(t, err)
			poller := arr.New(db, zerolog.Nop(), nil)
			router := chi.NewRouter()
			router.Post("/webhooks/arr/{id}", poller.Webhook)
			payload := `{"eventType":"ArtistDelete","artist":{"path":"/Music/Artist"}}`
			send := func() *httptest.ResponseRecorder {
				req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/webhooks/arr/"+c.ID, strings.NewReader(payload))
				req.SetBasicAuth("webhook", "webhook-password")
				w := httptest.NewRecorder()
				router.ServeHTTP(w, req)
				return w
			}
			require.Equal(t, http.StatusNoContent, send().Code)
			before, err := db.ArrEvents(t.Context(), c.ID)
			require.NoError(t, err)
			require.Len(t, before, 1)
			entered, release := make(chan struct{}), make(chan struct{})
			var once sync.Once
			unblock := func() { once.Do(func() { close(release) }) }
			defer unblock()
			body := &reviewBody{Reader: strings.NewReader(payload), entered: entered, release: release}
			req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/webhooks/arr/"+c.ID, body)
			req.SetBasicAuth("webhook", "webhook-password")
			done := make(chan *httptest.ResponseRecorder, 1)
			go func() { w := httptest.NewRecorder(); router.ServeHTTP(w, req); done <- w }()
			<-entered
			if change == "delete" {
				require.NoError(t, db.DeleteConnection(t.Context(), c.ID))
			} else {
				c.URL = "http://second.invalid"
				_, err = db.UpdateConnection(t.Context(), c, nil)
				require.NoError(t, err)
				if change == "replace and restore" {
					c.URL = "http://first.invalid"
					_, err = db.UpdateConnection(t.Context(), c, nil)
					require.NoError(t, err)
				}
			}
			unblock()
			w := <-done
			want := http.StatusConflict
			if change == "delete" {
				want = http.StatusNoContent
			}
			require.Equal(t, want, w.Code, w.Body.String())
			events, err := db.ArrEvents(t.Context(), c.ID)
			require.NoError(t, err)
			require.Equal(t, before, events, "stale webhook and source changes preserve prior event rows")
			if change == "delete" {
				require.Equal(t, http.StatusUnauthorized, send().Code)
			} else {
				require.Equal(t, http.StatusNoContent, send().Code)
				events, err = db.ArrEvents(t.Context(), c.ID)
				require.NoError(t, err)
				require.Len(t, events, 2, "replacement source receives a fresh identity for the same folder and kind")
				require.Equal(t, before[0], events[0])
				require.NotEqual(t, before[0].Key, events[1].Key)
			}
		})
	}
}
