// SPDX-License-Identifier: GPL-2.0-or-later

package health_test

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/health"
	"github.com/curatebrr/curatebrr/internal/store"
	"github.com/curatebrr/curatebrr/internal/store/storetest"
)

func TestSQLiteReplacementDestinationDoesNotReceiveOldRecovery(t *testing.T) {
	for _, tc := range []struct {
		name           string
		url, sealedURL string
		replace        func(context.Context, *store.Store, store.Connection) error
	}{
		{name: "URL edit", url: "http://old.invalid/webhook", replace: func(ctx context.Context, db *store.Store, target store.Connection) error {
			target.URL = "http://replacement.invalid/webhook"
			_, err := db.UpdateConnection(ctx, target, nil)
			return err
		}},
		{name: "credential edit", sealedURL: "http://old.invalid/webhook", replace: func(ctx context.Context, db *store.Store, target store.Connection) error {
			_, err := db.UpdateConnection(ctx, target, new("http://replacement.invalid/webhook"))
			return err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, err := storetest.Open(t.Context(), filepath.Join(t.TempDir(), "health.db"))
			require.NoError(t, err)
			defer func() { require.NoError(t, db.Close()) }()
			_, err = db.CreateConnection(t.Context(), store.Connection{Kind: "radarr", Uses: &groups.Uses{Refreshes: true}}, "key")
			require.NoError(t, err)
			c, err := db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Refreshes: true}, Kind: "plex", Libraries: []store.Library{{ID: "movies", Paths: []string{"/movies"}}}, SelectedLibraries: []string{"movies"}, URL: "http://media.invalid"}, "")
			require.NoError(t, err)
			target, err := db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Refreshes: true}, Kind: "discord", URL: tc.url}, tc.sealedURL)
			require.NoError(t, err)
			clock := newClock()
			missing := true
			var destinations []string
			s := health.New(db, "/anchor", zerolog.Nop(), transport(func(r *http.Request) (*http.Response, error) {
				destinations = append(destinations, r.URL.Host)
				return &http.Response{StatusCode: 204, Body: http.NoBody}, nil
			}), health.WithClock(clock), health.WithStat(func(string) (os.FileInfo, error) {
				if missing {
					return nil, os.ErrNotExist
				}
				return nil, nil
			}))
			report := func() {
				_, reportErr := s.Available(t.Context(), c)
				require.NoError(t, reportErr)
			}
			report()
			require.NoError(t, tc.replace(t.Context(), db, target))
			missing = false
			report()
			clock.advance(2 * time.Minute)
			report()
			require.Equal(t, []string{"old.invalid"}, destinations, "a replacement has not received this outage's Down")
			h, err := db.ServerHealth(t.Context(), c.ID)
			require.NoError(t, err)
			require.Empty(t, h.PendingRecovered)
			missing = true
			report()
			missing = false
			report()
			clock.advance(2 * time.Minute)
			report()
			require.Equal(t, []string{"old.invalid", "replacement.invalid", "replacement.invalid"}, destinations)
		})
	}
}
