// SPDX-License-Identifier: GPL-2.0-or-later

package health_test

import (
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/health"
	"github.com/curatebrr/curatebrr/internal/store"
	"github.com/curatebrr/curatebrr/internal/store/storetest"
)

func TestSQLiteFailedRecoveredIsReportedUntilAcknowledgedAfterRestart(t *testing.T) {
	for _, kind := range []string{"silo", "plex"} {
		t.Run(kind, func(t *testing.T) {
			file := filepath.Join(t.TempDir(), "health.db")
			db, err := storetest.Open(t.Context(), file)
			require.NoError(t, err)
			defer func() { require.NoError(t, db.Close()) }()
			_, err = db.CreateConnection(t.Context(), store.Connection{Kind: "radarr", Uses: &groups.Uses{Refreshes: true}}, "key")
			require.NoError(t, err)
			c, err := db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Refreshes: true}, Kind: kind, Libraries: []store.Library{{ID: "movies", Paths: []string{"/movies"}}}, SelectedLibraries: []string{"movies"}, URL: "http://media.invalid"}, "")
			require.NoError(t, err)
			_, err = db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Refreshes: true}, Kind: "discord", URL: "http://discord.invalid/webhook"}, "")
			require.NoError(t, err)
			clock := newClock()
			present := false
			failRecovery := true
			attempts := 0
			var acknowledged []string
			post := transport(func(r *http.Request) (*http.Response, error) {
				if r.Method == http.MethodGet {
					return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"server_version":"1353"}`))}, nil
				}
				attempts++
				body, err := io.ReadAll(r.Body)
				require.NoError(t, err)
				if strings.Contains(string(body), "recovered") && failRecovery {
					return &http.Response{StatusCode: 503, Body: http.NoBody}, nil
				}
				acknowledged = append(acknowledged, string(body))
				return &http.Response{StatusCode: 204, Body: http.NoBody}, nil
			})
			makeService := func() *health.Service {
				return health.New(db, "/anchor", zerolog.Nop(), post, health.WithClock(clock), health.WithStat(func(string) (os.FileInfo, error) {
					if !present {
						return nil, os.ErrNotExist
					}
					return nil, nil
				}))
			}
			s := makeService()
			available, err := s.Available(t.Context(), c)
			require.NoError(t, err)
			require.False(t, available)
			h, err := db.ServerHealth(t.Context(), c.ID)
			require.NoError(t, err)
			require.NotEmpty(t, h.OutageID)
			require.True(t, h.DownEmitted)
			present = true
			available, err = s.Available(t.Context(), c)
			require.NoError(t, err)
			require.True(t, available)
			clock.advance(2 * time.Minute)
			available, err = s.Available(t.Context(), c)
			require.NoError(t, err)
			require.True(t, available, "Discord failure cannot hold recovered refreshes")
			require.Equal(t, 2, attempts, "one POST per health report")
			require.NoError(t, db.Close())
			db, err = storetest.Open(t.Context(), file)
			require.NoError(t, err)
			s = makeService()
			require.NoError(t, s.Check(t.Context()))
			require.Equal(t, 2, attempts, "restart must honor the retained Recovered deadline")
			clock.advance(30 * time.Second)
			require.NoError(t, s.Check(t.Context()))
			require.Equal(t, 3, attempts, "restart must retry Recovered once its deadline is due")
			require.Len(t, acknowledged, 1)
			failRecovery = false
			clock.advance(time.Minute)
			require.NoError(t, s.Check(t.Context()))
			require.Equal(t, 4, attempts, "later health report retries when the persisted deadline is due")
			require.NoError(t, s.Check(t.Context()))
			require.NoError(t, db.Close())
			db, err = storetest.Open(t.Context(), file)
			require.NoError(t, err)
			s = makeService()
			require.NoError(t, s.Check(t.Context()))
			require.Equal(t, 4, attempts, "acknowledged Recovered cannot repeat after restart")
			require.Len(t, acknowledged, 2)
			require.Contains(t, acknowledged[0], "down")
			require.Contains(t, acknowledged[1], "recovered")
		})
	}
}

func TestSQLitePendingRecoveredClearsAfterLastDiscordConnectionDeleted(t *testing.T) {
	for _, kind := range []string{"silo", "plex"} {
		t.Run(kind, func(t *testing.T) {
			db, err := storetest.Open(t.Context(), filepath.Join(t.TempDir(), "health.db"))
			require.NoError(t, err)
			defer func() { require.NoError(t, db.Close()) }()
			_, err = db.CreateConnection(t.Context(), store.Connection{Kind: "radarr", Uses: &groups.Uses{Refreshes: true}}, "key")
			require.NoError(t, err)
			c, err := db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Refreshes: true}, Kind: kind, Libraries: []store.Library{{ID: "movies", Paths: []string{"/movies"}}}, SelectedLibraries: []string{"movies"}, URL: "http://media.invalid"}, "")
			require.NoError(t, err)
			discord, err := db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Refreshes: true}, Kind: "discord", URL: "http://discord.invalid/webhook"}, "")
			require.NoError(t, err)
			clock := newClock()
			present := false
			posts, probes := 0, 0
			post := transport(func(r *http.Request) (*http.Response, error) {
				if r.Method == http.MethodGet {
					probes++
					return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"server_version":"1353"}`))}, nil
				}
				posts++
				body, err := io.ReadAll(r.Body)
				require.NoError(t, err)
				if strings.Contains(string(body), "recovered") {
					return &http.Response{StatusCode: 503, Body: http.NoBody}, nil
				}
				return &http.Response{StatusCode: 204, Body: http.NoBody}, nil
			})
			s := health.New(db, "/anchor", zerolog.Nop(), post, health.WithClock(clock), health.WithStat(func(string) (os.FileInfo, error) {
				if !present {
					return nil, os.ErrNotExist
				}
				return nil, nil
			}))
			available, err := s.Available(t.Context(), c)
			require.NoError(t, err)
			require.False(t, available)
			h, err := db.ServerHealth(t.Context(), c.ID)
			require.NoError(t, err)
			require.True(t, h.DownEmitted)
			outageID := h.OutageID
			require.NotEmpty(t, outageID)
			present = true
			available, err = s.Available(t.Context(), c)
			require.NoError(t, err)
			require.True(t, available)
			clock.advance(2 * time.Minute)
			available, err = s.Available(t.Context(), c)
			require.NoError(t, err)
			require.True(t, available, "pending Recovered must not hold refreshes")
			h, err = db.ServerHealth(t.Context(), c.ID)
			require.NoError(t, err)
			require.Empty(t, h.OutageID)
			require.Equal(t, outageID, h.PendingRecovered)
			require.Equal(t, 2, posts, "Down delivered and Recovered failed")

			require.NoError(t, db.DeleteConnection(t.Context(), discord.ID))
			require.NoError(t, s.Check(t.Context()))
			h, err = db.ServerHealth(t.Context(), c.ID)
			require.NoError(t, err)
			require.Equal(t, c.Revision, h.Revision, "health state remains readable")
			require.Empty(t, h.PendingRecovered, "no pending Recovered may remain without Discord connections")
			require.Equal(t, 2, posts)
			completedProbes := probes
			clock.advance(30 * time.Second)
			require.NoError(t, s.Check(t.Context()))
			require.Equal(t, completedProbes, probes, "cleared Recovered must stop the runner's probes")
		})
	}
}

func TestSQLiteOutageSurvivesRestartAndCredentialRotation(t *testing.T) {
	file := filepath.Join(t.TempDir(), "health.db")
	db, err := storetest.Open(t.Context(), file)
	require.NoError(t, err)
	_, err = db.CreateConnection(t.Context(), store.Connection{Kind: "radarr", Uses: &groups.Uses{Refreshes: true}}, "key")
	require.NoError(t, err)
	c, err := db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Refreshes: true}, Kind: "silo", Libraries: []store.Library{{ID: "movies", Paths: []string{"/movies"}}}, SelectedLibraries: []string{"movies"}, URL: "http://silo.invalid"}, "original")
	require.NoError(t, err)
	_, err = db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Refreshes: true}, Kind: "discord", URL: "http://discord.invalid/webhook"}, "")
	require.NoError(t, err)
	clock := newClock()
	present := false
	messages := 0
	post := transport(func(_ *http.Request) (*http.Response, error) {
		messages++
		return &http.Response{StatusCode: 204, Body: http.NoBody}, nil
	})
	makeService := func() *health.Service {
		return health.New(db, "/anchor", zerolog.Nop(), post, health.WithClock(clock), health.WithStat(func(string) (os.FileInfo, error) {
			if !present {
				return nil, os.ErrNotExist
			}
			return nil, nil
		}))
	}
	s := makeService()
	available, err := s.Available(t.Context(), c)
	require.NoError(t, err)
	require.False(t, available)
	h, err := db.ServerHealth(t.Context(), c.ID)
	require.NoError(t, err)
	first := h.OutageID
	require.NotEmpty(t, first)
	require.NoError(t, db.Close())
	db, err = storetest.Open(t.Context(), file)
	require.NoError(t, err)
	defer func() { require.NoError(t, db.Close()) }()
	s = makeService()
	_, err = s.Available(t.Context(), c)
	require.NoError(t, err)
	require.Equal(t, 1, messages, "restart cannot repeat Down")
	credential := "rotated"
	c, err = db.UpdateConnection(t.Context(), c, &credential)
	require.NoError(t, err)
	_, err = s.Available(t.Context(), c)
	require.NoError(t, err)
	h, err = db.ServerHealth(t.Context(), c.ID)
	require.NoError(t, err)
	require.Equal(t, first, h.OutageID, "credential edits do not end a storage outage")
	require.Equal(t, 1, messages)
	present = true
	_, err = s.Available(t.Context(), c)
	require.NoError(t, err)
	clock.advance(2 * time.Minute)
	_, err = s.Available(t.Context(), c)
	require.NoError(t, err)
	require.Equal(t, 2, messages)
	require.NoError(t, db.DeleteConnection(t.Context(), c.ID))
	h, err = db.ServerHealth(t.Context(), c.ID)
	require.NoError(t, err)
	require.Empty(t, h.OutageID, "media server deletion cascades health")
}
