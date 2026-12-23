// SPDX-License-Identifier: GPL-2.0-or-later

package main

import (
	"bytes"
	"context"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/compare"
	"github.com/curatebrr/curatebrr/internal/config"
	"github.com/curatebrr/curatebrr/internal/store"
)

func TestRunStartup(t *testing.T) {
	clearConfigEnv(t)
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	_, port, err := net.SplitHostPort(listener.Addr().String())
	require.NoError(t, err)
	t.Setenv("CURATEBRR__HOST", "127.0.0.1")
	t.Setenv("CURATEBRR__PORT", port)
	dir := t.TempDir()
	file := filepath.Join(dir, "config.toml")
	require.NoError(t, os.WriteFile(file, []byte("compareTime = 'invalid'"), 0600))
	require.ErrorContains(t, run(t.Context(), dir), "compareTime")
	require.NoError(t, os.WriteFile(file, nil, 0600))
	require.ErrorContains(t, run(t.Context(), dir), "listen HTTP")
	require.NoError(t, listener.Close())

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- run(ctx, dir) }()
	require.Eventually(t, func() bool { return checkHealth(ctx, dir) == nil }, 5*time.Second, 10*time.Millisecond)
	cancel()
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("server did not stop")
	}
	require.Error(t, checkHealth(t.Context(), dir))
}

func TestServeDrainsBeforeReturning(t *testing.T) {
	clearConfigEnv(t)
	for _, cause := range []string{"shutdown", "listener failure"} {
		t.Run(cause, func(t *testing.T) {
			cfg, err := config.Load(t.TempDir())
			require.NoError(t, err)
			schedule, err := compare.ParseSchedule(cfg.CompareTime, cfg.TimeZone)
			require.NoError(t, err)
			db, err := store.Open(t.Context(), filepath.Join(cfg.Dir, "curatebrr.db"))
			require.NoError(t, err)
			t.Cleanup(func() { require.NoError(t, db.Close()) })
			a, err := newApp(db, cfg, schedule, zerolog.Nop())
			require.NoError(t, err)

			cleanupStopped := make(chan struct{})
			stopCleanup := a.cancelCleanup
			a.cancelCleanup = func() { stopCleanup(); close(cleanupStopped) }
			joined := make(chan struct{})
			wait := a.waitForBackground
			a.waitForBackground = func() { wait(); close(joined) }
			started := make(chan string, len(a.workers))
			var running atomic.Int32
			for i, w := range a.workers {
				a.workers[i].run = func(ctx context.Context) error {
					running.Add(1)
					defer running.Add(-1)
					started <- w.name
					return w.run(ctx)
				}
			}
			entered, cancelled, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
			allowReturn := sync.OnceFunc(func() { close(release) })
			defer allowReturn()
			a.router.Get("/live", func(_ http.ResponseWriter, r *http.Request) {
				close(entered)
				<-r.Context().Done()
				close(cancelled)
				<-release
				_, err := db.Runtime(context.WithoutCancel(r.Context()))
				assert.NoError(t, err)
			})
			listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
			require.NoError(t, err)
			deadline, stop := context.WithTimeout(t.Context(), 15*time.Second)
			defer stop()
			ctx, cancel := context.WithCancel(deadline)
			defer cancel()
			done := make(chan error, 1)
			go func() { done <- a.serve(ctx, listener, zerolog.Nop()) }()
			names := map[string]bool{}
			for range a.workers {
				select {
				case name := <-started:
					names[name] = true
				case <-ctx.Done():
					t.Fatal("worker failed to start")
				}
			}
			require.Len(t, names, 10)
			require.EqualValues(t, 10, running.Load())

			req, err := http.NewRequestWithContext(deadline, http.MethodGet, "http://"+listener.Addr().String()+"/live", nil)
			require.NoError(t, err)
			response := make(chan error, 1)
			go func() {
				res, err := http.DefaultClient.Do(req)
				if err == nil {
					err = res.Body.Close()
				}
				response <- err
			}()
			select {
			case <-entered:
			case <-ctx.Done():
				t.Fatal("handler never started")
			}
			if cause == "shutdown" {
				cancel()
			} else {
				require.NoError(t, listener.Close())
			}
			select {
			case <-cancelled:
			case <-time.After(3 * time.Second):
				t.Fatal("handler did not receive cancellation")
			}
			select {
			case err := <-done:
				t.Fatalf("returned before handler finished: %v", err)
			case <-time.After(20 * time.Millisecond):
			}
			select {
			case <-cleanupStopped:
			case <-deadline.Done():
				t.Fatal("cleanup was not cancelled before draining handlers")
			}
			allowReturn()
			require.NoError(t, <-response)
			select {
			case err := <-done:
				if cause == "shutdown" {
					require.NoError(t, err)
				} else {
					require.ErrorIs(t, err, net.ErrClosed)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("shutdown stalled")
			}
			require.Zero(t, running.Load())
			select {
			case <-joined:
			default:
				t.Fatal("returned without joining background work")
			}
		})
	}
}

func TestWorkerErrorDoesNotStopSiblings(t *testing.T) {
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	var log bytes.Buffer
	failed, release := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	a := app{router: chi.NewRouter(), workers: []worker{
		{"failed", func(context.Context) error { return errors.New("worker failed") }},
		{"sibling", func(ctx context.Context) error { <-ctx.Done(); <-release; return ctx.Err() }},
	}, cancelCleanup: func() {}, waitForBackground: func() {}}
	done := make(chan error, 1)
	logger := zerolog.New(zerolog.SyncWriter(&log)).Hook(zerolog.HookFunc(func(_ *zerolog.Event, level zerolog.Level, _ string) {
		if level == zerolog.ErrorLevel {
			close(failed)
		}
	}))
	go func() { done <- a.serve(ctx, listener, logger) }()
	select {
	case <-failed:
		require.NoError(t, ctx.Err())
	case <-ctx.Done():
		t.Fatal("worker failure went unreported")
	}
	cancel()
	select {
	case err := <-done:
		t.Fatalf("returned before sibling finished: %v", err)
	case <-time.After(20 * time.Millisecond):
	}
	unblock()
	require.NoError(t, <-done)
	require.Contains(t, log.String(), `"worker":"failed"`)
	require.NotContains(t, log.String(), `"worker":"sibling"`)
}
