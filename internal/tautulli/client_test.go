// SPDX-License-Identifier: GPL-2.0-or-later

package tautulli

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestProductionPacingWaitsOneSecondBeforeAndBetweenRequests(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var calls []time.Time
		transport := roundTripFunc(func(*http.Request) (*http.Response, error) {
			calls = append(calls, time.Now())
			body := `{"response":{"result":"success","data":{"pms_identifier":"server"}}}`
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
		})
		const address = "http://default-pacing.invalid"
		t.Cleanup(func() { pacers.Delete(address) })
		start := time.Now()
		c := New(address, "private-key", transport)
		for range 2 {
			_, err := c.Identity(t.Context())
			require.NoError(t, err)
		}
		require.Len(t, calls, 2)
		require.Equal(t, time.Second, calls[0].Sub(start))
		require.Equal(t, time.Second, calls[1].Sub(calls[0]))
	})
}

func TestPacingAndSecrets(t *testing.T) {
	var mu sync.Mutex
	var calls []time.Time
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls = append(calls, time.Now())
		mu.Unlock()
		assert.Equal(t, "private-key", r.URL.Query().Get("apikey"))
		_, _ = w.Write([]byte(`{"response":{"result":"success","data":{"pms_identifier":"server"}}}`))
	}))
	defer server.Close()
	const interval = 20 * time.Millisecond
	c := New(server.URL, "private-key", nil, WithRequestInterval(interval))
	for range 3 {
		_, err := c.Identity(t.Context())
		require.NoError(t, err)
	}
	mu.Lock()
	defer mu.Unlock()
	require.Len(t, calls, 3)
	for i := 1; i < len(calls); i++ {
		require.GreaterOrEqual(t, calls[i].Sub(calls[i-1]), interval)
	}
	const waiting = "http://cancel-while-paced.invalid"
	t.Cleanup(func() { pacers.Delete(waiting) })
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := New(waiting, "private-key", nil, WithRequestInterval(time.Hour)).Identity(ctx)
	require.ErrorIs(t, err, context.Canceled)
	bad := New("http://127.0.0.1:1?apikey=private-key", "private-key", nil, WithRequestInterval(interval))
	_, err = bad.Identity(t.Context())
	require.ErrorIs(t, err, ErrRequest)
	require.NotContains(t, err.Error(), "private-key")
}
