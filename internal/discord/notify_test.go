// SPDX-License-Identifier: GPL-2.0-or-later

package discord_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"unicode/utf16"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/discord"
	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
	"github.com/curatebrr/curatebrr/internal/store/storetest"
)

type endpoint struct {
	mu       sync.Mutex
	contents []string
	server   *httptest.Server
}

func fakeDiscord(t *testing.T) *endpoint {
	t.Helper()
	e := &endpoint{}
	e.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodPost, r.Method)
		assert.Equal(t, "/api/webhooks/curatebrr/secret", r.URL.Path)
		assert.Equal(t, "application/json", r.Header.Get("Content-Type"))
		var body struct {
			Content         string `json:"content"`
			AllowedMentions struct {
				Parse []string `json:"parse"`
			} `json:"allowed_mentions"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); !assert.NoError(t, err) {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		assert.Equal(t, []string{}, body.AllowedMentions.Parse)
		e.mu.Lock()
		e.contents = append(e.contents, body.Content)
		e.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(e.server.Close)
	return e
}

func (e *endpoint) messages() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]string(nil), e.contents...)
}

func openStore(t *testing.T, path string) *store.Store {
	t.Helper()
	db, err := storetest.Open(t.Context(), path)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	return db
}

func saveDiscord(t *testing.T, db *store.Store, address, credential string) store.Connection {
	t.Helper()
	c, err := db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Refreshes: true}, Kind: "discord", Name: "#curatebrr", URL: address}, credential)
	require.NoError(t, err)
	return c
}

func TestOutageMessagesSuppressRepeatsAndKeepOutagesSeparate(t *testing.T) {
	e := fakeDiscord(t)
	db := openStore(t, filepath.Join(t.TempDir(), "curatebrr.db"))
	c := saveDiscord(t, db, e.server.URL+"/api/webhooks/curatebrr/secret", "")
	n := discord.New(db, c.ID, nil)
	mediaServer := discord.MediaServer{ID: "silo-1", Name: "Silo"}
	// The caller classifies flaps. Repeated reports retain its outage identity here.
	for range 4 {
		require.NoError(t, n.Down(t.Context(), mediaServer, "outage-1"))
		require.NoError(t, n.Recovered(t.Context(), mediaServer, "outage-1"))
	}
	messages := e.messages()
	require.Len(t, messages, 2)
	require.NotEqual(t, messages[0], messages[1], "down and recovered are separate messages")
	for range 2 {
		require.NoError(t, n.Down(t.Context(), mediaServer, "outage-2"))
		require.NoError(t, n.Recovered(t.Context(), mediaServer, "outage-2"))
	}
	require.Len(t, e.messages(), 4)
}

func TestMismatchAndFirstRunMessagesUseCallerDataAndSuppressRepeats(t *testing.T) {
	e := fakeDiscord(t)
	db := openStore(t, filepath.Join(t.TempDir(), "curatebrr.db"))
	c := saveDiscord(t, db, e.server.URL, e.server.URL+"/api/webhooks/curatebrr/secret")
	n := discord.New(db, c.ID, nil)
	mediaServer := discord.MediaServer{ID: "silo-1", Name: "Silo"}
	mismatch := discord.Mismatch{
		TitleKey: "/Movies/X2", Server: mediaServer, Title: "X2",
		Expected: "/Movies/X2/new.mkv (200 bytes)", Seen: "/Movies/X2/old.mkv (100 bytes)",
	}
	for range 3 {
		require.NoError(t, n.Mismatch(t.Context(), mismatch))
		require.NoError(t, n.FirstRun(t.Context(), discord.Summary{Server: mediaServer, Titles: 576, Mismatches: 2}))
	}
	messages := e.messages()
	require.Len(t, messages, 2)
	for _, want := range []string{mismatch.Title, mediaServer.Name, mismatch.Expected, mismatch.Seen} {
		require.Contains(t, messages[0], want)
	}
	for _, want := range []string{mediaServer.Name, "576"} {
		require.Contains(t, messages[1], want)
	}
	// Same title on another media server is a separate mismatch and summary.
	mismatch.Server = discord.MediaServer{ID: "silo-2", Name: "Second Silo"}
	require.NoError(t, n.Mismatch(t.Context(), mismatch))
	require.NoError(t, n.FirstRun(t.Context(), discord.Summary{Server: mismatch.Server, Titles: 576, Mismatches: 0}))
	// A different title key is independent even with the same display name.
	mismatch.Server = mediaServer
	mismatch.TitleKey = "/Movies/X2-other"
	require.NoError(t, n.Mismatch(t.Context(), mismatch))
	require.Len(t, e.messages(), 5)
}

func TestFirstRunIncludesFourCountsTopTwentyExamplesAndPointerOnce(t *testing.T) {
	e := fakeDiscord(t)
	db := openStore(t, filepath.Join(t.TempDir(), "curatebrr.db"))
	c := saveDiscord(t, db, e.server.URL+"/api/webhooks/curatebrr/secret", "")
	n := discord.New(db, c.ID, nil)
	summary := discord.Summary{
		Server: discord.MediaServer{ID: "silo-1", Name: "Silo"}, Titles: 576,
		Mismatches: 24, Agreeing: 552, Missing: 10, SizeDiffers: 8, Unknown: 6,
	}
	for i := range 24 {
		summary.Examples = append(summary.Examples, fmt.Sprintf("example-%02d %s", i+1, strings.Repeat("a", 250)))
	}
	for range 3 {
		require.NoError(t, n.FirstRun(t.Context(), summary))
	}
	messages := e.messages()
	require.Len(t, messages, 1)
	for _, want := range []string{"Agreeing: 552", "Missing on server: 10", "Size differs: 8", "Unknown to arr: 6", "example-01", "example-20", "See the Mismatches screen in curatebrr."} {
		require.Contains(t, messages[0], want)
	}
	require.NotContains(t, messages[0], "example-21")
	require.LessOrEqual(t, len(utf16.Encode([]rune(messages[0]))), 2000)
	// A new arr backfill is a separate caller-owned summary event.
	summary.EventID = "arr-backfill:radarr-1:generation-1"
	require.NoError(t, n.FirstRun(t.Context(), summary))
	require.NoError(t, n.FirstRun(t.Context(), summary))
	require.Len(t, e.messages(), 2)
}
