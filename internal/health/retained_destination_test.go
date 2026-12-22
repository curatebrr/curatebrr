// SPDX-License-Identifier: GPL-2.0-or-later

package health_test

import (
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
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

func TestSQLiteRetainedRecoveryDoesNotStarveNewDownOrRepeatPeers(t *testing.T) {
	file := filepath.Join(t.TempDir(), "health.db")
	db, err := storetest.Open(t.Context(), file)
	require.NoError(t, err)
	defer func() { require.NoError(t, db.Close()) }()
	_, err = db.CreateConnection(t.Context(), store.Connection{Kind: "radarr", Uses: &groups.Uses{Refreshes: true}}, "key")
	require.NoError(t, err)
	c, err := db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Refreshes: true}, Kind: "plex", Libraries: []store.Library{{ID: "movies", Paths: []string{"/movies"}}}, SelectedLibraries: []string{"movies"}, URL: "http://media.invalid"}, "")
	require.NoError(t, err)
	for _, host := range []string{"a.invalid", "b.invalid"} {
		_, err = db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Refreshes: true}, Kind: "discord", URL: "http://" + host + "/webhook"}, "")
		require.NoError(t, err)
	}
	clock := newClock()
	missing, rejectRecovery := true, true
	var mu sync.Mutex
	messages := make(map[string][]string)
	post := transport(func(r *http.Request) (*http.Response, error) {
		body, readErr := io.ReadAll(r.Body)
		if readErr != nil {
			return nil, readErr
		}
		mu.Lock()
		defer mu.Unlock()
		if r.URL.Host == "b.invalid" && rejectRecovery && strings.Contains(string(body), "recovered") {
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
	report := func() {
		available, reportErr := s.Available(t.Context(), c)
		require.NoError(t, reportErr)
		require.Equal(t, !missing, available, "notification state cannot hold refreshes")
	}
	report()
	missing = false
	report()
	clock.advance(2 * time.Minute)
	report()
	require.NoError(t, db.Close())
	db, err = storetest.Open(t.Context(), file)
	require.NoError(t, err)
	s = makeService()
	missing = true
	report()
	require.Len(t, messages["a.invalid"], 3, "A gets its second Down without a duplicate Recovered")
	require.Len(t, messages["b.invalid"], 2, "B's rejected old Recovered must not block its second Down")
	require.Contains(t, messages["a.invalid"][2], "down")
	require.Contains(t, messages["b.invalid"][1], "down")
	rejectRecovery = false
	report()
	missing = false
	report()
	clock.advance(2 * time.Minute)
	report()
	report()
	require.Len(t, messages["a.invalid"], 4)
	require.Len(t, messages["b.invalid"], 4, "both delivered Downs retain their own Recovered")
}
