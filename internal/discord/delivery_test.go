// SPDX-License-Identifier: GPL-2.0-or-later

package discord_test

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/discord"
)

func TestFailedSendCanBeReportedAgainWithoutAutomaticRetries(t *testing.T) {
	for _, status := range []int{http.StatusUnauthorized, http.StatusTooManyRequests, http.StatusInternalServerError} {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if calls.Add(1) == 1 {
					w.WriteHeader(status)
					_, _ = w.Write([]byte("private-webhook-secret"))
					return
				}
				w.WriteHeader(http.StatusNoContent)
			}))
			defer server.Close()
			db := openStore(t, filepath.Join(t.TempDir(), "curatebrr.db"))
			c := saveDiscord(t, db, server.URL+"/private-webhook-secret", "")
			n := discord.New(db, c.ID, nil)
			mediaServer := discord.MediaServer{ID: "silo-1", Name: "Silo"}
			err := n.Down(t.Context(), mediaServer, "outage-1")
			require.ErrorIs(t, err, discord.ErrDelivery)
			require.ErrorContains(t, err, fmt.Sprintf("HTTP %d", status))
			require.NotContains(t, err.Error(), "private-webhook-secret")
			require.EqualValues(t, 1, calls.Load(), "failure must not schedule a retry")
			require.NoError(t, n.Down(t.Context(), mediaServer, "outage-1"))
			require.NoError(t, n.Down(t.Context(), mediaServer, "outage-1"))
			require.EqualValues(t, 2, calls.Load(), "only the caller's repeated report attempts again")
		})
	}
}

func TestRedirectCannotForwardSavedWebhookToAnotherHost(t *testing.T) {
	var leaked atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		leaked.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer other.Close()
	for _, status := range []int{http.StatusFound, http.StatusTemporaryRedirect, http.StatusPermanentRedirect} {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				http.Redirect(w, r, other.URL+"/private-webhook-secret", status)
			}))
			defer server.Close()
			db := openStore(t, filepath.Join(t.TempDir(), "curatebrr.db"))
			c := saveDiscord(t, db, server.URL+"/private-webhook-secret", "")
			n := discord.New(db, c.ID, nil)
			err := n.Down(t.Context(), discord.MediaServer{ID: "silo-1", Name: "Silo"}, "outage-1")
			require.ErrorIs(t, err, discord.ErrDelivery)
			require.NotContains(t, err.Error(), "private-webhook-secret")
			require.EqualValues(t, 1, calls.Load())
			require.Zero(t, leaked.Load())
		})
	}
}

func TestConnectionEditsReadCurrentCompleteWebhookWithoutLeakingItToChangedHost(t *testing.T) {
	original := fakeDiscord(t)
	var replacementCalls atomic.Int32
	replacement := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		replacementCalls.Add(1)
		assert.Equal(t, "/api/webhooks/replacement/replacement-secret", r.URL.Path)
		assert.Empty(t, r.Header.Get("Authorization"))
		w.WriteHeader(http.StatusNoContent)
	}))
	defer replacement.Close()
	db := openStore(t, filepath.Join(t.TempDir(), "curatebrr.db"))
	c := saveDiscord(t, db, original.server.URL, original.server.URL+"/api/webhooks/curatebrr/secret")
	n := discord.New(db, c.ID, nil)
	mediaServer := discord.MediaServer{ID: "silo-1", Name: "Silo"}
	require.NoError(t, n.Down(t.Context(), mediaServer, "outage-1"))
	c.URL = replacement.URL
	_, err := db.UpdateConnection(t.Context(), c, nil)
	require.NoError(t, err)
	require.NoError(t, n.Down(t.Context(), mediaServer, "outage-2"))
	require.Zero(t, replacementCalls.Load(), "saved credential must never be attached to a changed host")
	require.Len(t, original.messages(), 2)
	credential := replacement.URL + "/api/webhooks/replacement/replacement-secret"
	_, err = db.UpdateConnection(t.Context(), c, &credential)
	require.NoError(t, err)
	require.NoError(t, n.Down(t.Context(), mediaServer, "outage-3"))
	require.EqualValues(t, 1, replacementCalls.Load(), "the next event must use the newly saved credential")
	require.NoError(t, db.DeleteConnection(t.Context(), c.ID))
	require.ErrorIs(t, n.Down(t.Context(), mediaServer, "outage-4"), discord.ErrConnection)
	require.EqualValues(t, 1, replacementCalls.Load())
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestTransportErrorsHideSecrets(t *testing.T) {
	db := openStore(t, filepath.Join(t.TempDir(), "curatebrr.db"))
	c := saveDiscord(t, db, "http://discord.invalid/api/webhooks/curatebrr/private-webhook-secret", "")
	calls := 0
	n := discord.New(db, c.ID, roundTripFunc(func(r *http.Request) (*http.Response, error) {
		calls++
		deadline, ok := r.Context().Deadline()
		assert.True(t, ok)
		assert.WithinDuration(t, time.Now().Add(15*time.Second), deadline, time.Second, "production POSTs give up after 15s")
		assert.Equal(t, "true", r.URL.Query().Get("wait"))
		return nil, errors.New("request failed: /api/webhooks/curatebrr/private-webhook-secret")
	}))
	err := n.Down(t.Context(), discord.MediaServer{ID: "silo-1", Name: "Silo"}, "outage-1")
	require.ErrorIs(t, err, discord.ErrDelivery)
	require.NotContains(t, err.Error(), "private-webhook-secret")
	require.Equal(t, 1, calls)
}

func TestConcurrentSuccessfulReportsPostOnce(t *testing.T) {
	e := fakeDiscord(t)
	db := openStore(t, filepath.Join(t.TempDir(), "curatebrr.db"))
	c := saveDiscord(t, db, e.server.URL+"/api/webhooks/curatebrr/secret", "")
	n := discord.New(db, c.ID, nil)
	var wg sync.WaitGroup
	for range 16 {
		wg.Go(func() {
			assert.NoError(t, n.Down(t.Context(), discord.MediaServer{ID: "silo-1", Name: "Silo"}, "outage-1"))
		})
	}
	wg.Wait()
	require.Len(t, e.messages(), 1)
}
