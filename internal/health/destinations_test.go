// SPDX-License-Identifier: GPL-2.0-or-later

package health_test

import (
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/health"
	"github.com/curatebrr/curatebrr/internal/store"
	"github.com/curatebrr/curatebrr/internal/store/storetest"
)

func TestSQLiteOutageDeliveryIsIndependentPerDestination(t *testing.T) {
	for _, bRecovers := range []bool{false, true} {
		name := "rejecting"
		if bRecovers {
			name = "later-success"
		}
		t.Run(name, func(t *testing.T) {
			file := filepath.Join(t.TempDir(), "health.db")
			db, err := storetest.Open(t.Context(), file)
			require.NoError(t, err)
			defer func() { require.NoError(t, db.Close()) }()
			_, err = db.CreateConnection(t.Context(), store.Connection{Kind: "radarr", Uses: &groups.Uses{Refreshes: true}}, "key")
			require.NoError(t, err)
			c, err := db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Refreshes: true}, Kind: "silo", Libraries: []store.Library{{ID: "movies", Paths: []string{"/movies"}}}, SelectedLibraries: []string{"movies"}, URL: "http://media.invalid"}, "")
			require.NoError(t, err)
			for _, host := range []string{"a.invalid", "b.invalid"} {
				_, err = db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Refreshes: true}, Kind: "discord", URL: "http://" + host + "/webhook"}, "")
				require.NoError(t, err)
			}
			clock := newClock()
			missing, rejectB := true, true
			var mu sync.Mutex
			messages := make(map[string][]string)
			post := transport(func(r *http.Request) (*http.Response, error) {
				body, readErr := io.ReadAll(r.Body)
				if readErr != nil {
					return nil, readErr
				}
				mu.Lock()
				defer mu.Unlock()
				if r.URL.Host == "b.invalid" && rejectB {
					return &http.Response{StatusCode: 503, Body: http.NoBody}, nil
				}
				messages[r.URL.Host] = append(messages[r.URL.Host], string(body))
				return &http.Response{StatusCode: 204, Body: http.NoBody}, nil
			})
			makeService := func() *health.Service {
				return health.New(db, "/anchor", zerolog.Nop(), post, health.WithClock(clock), health.WithStat(func(string) (os.FileInfo, error) {
					if missing {
						return nil, os.ErrNotExist
					}
					return nil, nil
				}))
			}
			s := makeService()
			_, err = s.Available(t.Context(), c)
			require.NoError(t, err)
			require.Len(t, messages["a.invalid"], 1)
			require.NoError(t, db.Close())
			db, err = storetest.Open(t.Context(), file)
			require.NoError(t, err)
			s = makeService()
			clock.advance(30 * time.Second)
			_, err = s.Available(t.Context(), c)
			require.NoError(t, err)
			require.Len(t, messages["a.invalid"], 1, "restart must not repeat A's acknowledged Down while B rejects")
			if bRecovers {
				rejectB = false
				clock.advance(2 * time.Minute)
				_, err = s.Available(t.Context(), c)
				require.NoError(t, err)
			}
			missing = false
			available, err := s.Available(t.Context(), c)
			require.NoError(t, err)
			require.True(t, available)
			clock.advance(2 * time.Minute)
			available, err = s.Available(t.Context(), c)
			require.NoError(t, err)
			require.True(t, available, "notification state cannot hold refreshes")
			require.NoError(t, db.Close())
			db, err = storetest.Open(t.Context(), file)
			require.NoError(t, err)
			s = makeService()
			_, err = s.Available(t.Context(), c)
			require.NoError(t, err)
			require.Len(t, messages["a.invalid"], 2)
			require.Contains(t, messages["a.invalid"][0], "down")
			require.Contains(t, messages["a.invalid"][1], "recovered")
			if bRecovers {
				require.Len(t, messages["b.invalid"], 2)
				require.Contains(t, messages["b.invalid"][0], "down")
				require.Contains(t, messages["b.invalid"][1], "recovered")
			} else {
				require.Empty(t, messages["b.invalid"], "a destination without Down must end silently")
			}
		})
	}
}
