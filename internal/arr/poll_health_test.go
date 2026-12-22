// SPDX-License-Identifier: GPL-2.0-or-later

package arr_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/arr"
	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
	"github.com/curatebrr/curatebrr/internal/store/storetest"
)

func TestPollHealthPersistsSanitizedFailureAndClearsOnSuccess(t *testing.T) {
	for _, kind := range []string{"radarr", "sonarr"} {
		for _, failure := range []string{"upstream", "transport"} {
			t.Run(kind+"/"+failure, func(t *testing.T) {
				failed := true
				remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					if failed {
						w.WriteHeader(http.StatusServiceUnavailable)
						_, _ = w.Write([]byte("private-key private-query private-user"))
						return
					}
					_, _ = w.Write([]byte(`[]`))
				}))
				defer remote.Close()
				filename := filepath.Join(t.TempDir(), "health.db")
				db, err := storetest.Open(t.Context(), filename)
				require.NoError(t, err)
				defer func() { require.NoError(t, db.Close()) }()
				c, err := db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Requests: true, Refreshes: true}, Kind: kind, URL: remote.URL + "?secret=private-query"}, "private-key")
				require.NoError(t, err)
				poller := arr.New(db, zerolog.Nop(), reviewTransport(func(r *http.Request) (*http.Response, error) {
					if failed && failure == "transport" {
						return nil, fmt.Errorf("private-key private-query: %w", context.DeadlineExceeded)
					}
					return http.DefaultTransport.RoundTrip(r)
				}))
				require.Error(t, poller.Poll(t.Context(), c.ID))
				// The public connection JSON is the same contract the UI consumes.
				check := func(unhealthy bool) {
					t.Helper()
					connections, err := db.Connections(t.Context())
					require.NoError(t, err)
					require.Len(t, connections, 1)
					data, err := json.Marshal(connections[0])
					require.NoError(t, err)
					var view struct {
						Health *struct {
							Unhealthy bool   `json:"unhealthy"`
							LastError string `json:"lastError"`
						} `json:"health"`
					}
					require.NoError(t, json.Unmarshal(data, &view))
					require.NotNil(t, view.Health, "poll outcome must reach connection consumers")
					require.Equal(t, unhealthy, view.Health.Unhealthy)
					if unhealthy {
						require.NotEmpty(t, view.Health.LastError)
						if failure == "transport" {
							require.Contains(t, view.Health.LastError, "arr unreachable")
						}
					} else {
						require.Empty(t, view.Health.LastError)
					}
					require.NotContains(t, string(data), "private-")
				}
				check(true)
				require.NoError(t, db.Close())
				db, err = storetest.Open(t.Context(), filename)
				require.NoError(t, err)
				check(true)
				failed = false
				require.NoError(t, arr.New(db, zerolog.Nop(), nil).Poll(t.Context(), c.ID))
				check(false)
			})
		}
	}
}
