// SPDX-License-Identifier: GPL-2.0-or-later

// Command curatebrr coordinates media libraries and serves the authenticated API and web UI.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/rs/zerolog"
	"github.com/spf13/cobra"
	"gopkg.in/natefinch/lumberjack.v2"

	"github.com/curatebrr/curatebrr/internal/api"
	"github.com/curatebrr/curatebrr/internal/arr"
	"github.com/curatebrr/curatebrr/internal/auth"
	"github.com/curatebrr/curatebrr/internal/buildinfo"
	"github.com/curatebrr/curatebrr/internal/compare"
	"github.com/curatebrr/curatebrr/internal/config"
	"github.com/curatebrr/curatebrr/internal/connections"
	"github.com/curatebrr/curatebrr/internal/dispatch"
	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/health"
	"github.com/curatebrr/curatebrr/internal/musicart"
	"github.com/curatebrr/curatebrr/internal/requests"
	"github.com/curatebrr/curatebrr/internal/store"
	"github.com/curatebrr/curatebrr/internal/watch"
	"github.com/curatebrr/curatebrr/internal/webui"
)

const (
	readHeaderTimeout = 10 * time.Second
	idleTimeout       = 120 * time.Second
	healthTimeout     = 5 * time.Second
)

func main() {
	zerolog.TimeFieldFormat = time.RFC3339
	zerolog.TimestampFunc = func() time.Time { return time.Now().UTC() }
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	root := &cobra.Command{
		Use: "curatebrr", Short: "Coordinate Plex, Silo and the arrs",
		Version: buildinfo.Version, SilenceUsage: true, SilenceErrors: true,
	}
	var configDir string
	root.PersistentFlags().StringVar(&configDir, "config-dir", "", "config directory (default: $XDG_CONFIG_HOME/curatebrr or ~/.config/curatebrr)")
	serve := &cobra.Command{
		Use: "serve", Short: "Start the HTTP server", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error { return run(cmd.Context(), configDir) },
	}
	root.AddCommand(serve)
	healthcheck := &cobra.Command{
		Use: "healthcheck", Short: "Check the configured HTTP health endpoint", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error { return checkHealth(cmd.Context(), configDir) },
	}
	root.AddCommand(healthcheck)
	err := root.ExecuteContext(ctx)
	stop()
	if err != nil {
		logger := zerolog.New(os.Stderr).With().Timestamp().Logger()
		logger.Error().Err(err).Msg("Application stopped")
		os.Exit(1)
	}
}

func checkHealth(ctx context.Context, configDir string) (err error) {
	cfg, err := config.LoadExisting(configDir)
	if err != nil {
		return err
	}
	host := cfg.Host
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	url := "http://" + net.JoinHostPort(host, strconv.Itoa(cfg.Port)) + cfg.BaseURL + "health"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	client := &http.Client{Timeout: healthTimeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	response, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("request health: %w", err)
	}
	defer func() { err = errors.Join(err, response.Body.Close()) }()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("health returned HTTP %d", response.StatusCode)
	}
	data, err := io.ReadAll(response.Body)
	if err != nil {
		return fmt.Errorf("read health: %w", err)
	}
	var health struct {
		Status string `json:"status"`
	}
	if err := json.Unmarshal(data, &health); err != nil || health.Status != "ok" {
		return errors.New("health did not return JSON with status ok")
	}
	return nil
}

func run(ctx context.Context, configDir string) (err error) {
	cfg, err := config.Load(configDir)
	if err != nil {
		return err
	}
	var output io.Writer = os.Stdout
	if cfg.LogPath != "" {
		rotating := &lumberjack.Logger{
			Filename: cfg.LogPath, MaxSize: 10, MaxBackups: 5, MaxAge: 30, Compress: true,
		}
		defer func() { err = errors.Join(err, rotating.Close()) }()
		output = rotating
	}
	level, err := config.ParseLogLevel(cfg.LogLevel)
	if err != nil {
		return err
	}
	logger := zerolog.New(output).Level(level).With().Timestamp().Logger()
	schedule, err := compare.ParseSchedule(cfg.CompareTime, cfg.TimeZone)
	if err != nil {
		return err
	}
	db, err := store.Open(ctx, filepath.Join(cfg.Dir, "curatebrr.db"), store.WithLocation(schedule.Location), store.WithGroupActivation(groups.Providers{TMDB: cfg.TMDBAPIKey != "", Fanart: cfg.FanartAPIKey != "", Anchor: cfg.AnchorPath != ""}))
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	if cfg.TMDBAPIKey != "" {
		if err := db.SaveTMDBKey(ctx, cfg.TMDBAPIKey); err != nil {
			return fmt.Errorf("provision TMDB application credential: %w", err)
		}
	} else if err := db.DeleteTMDBKey(ctx); err != nil {
		return fmt.Errorf("revoke TMDB application credential: %w", err)
	}
	app, err := newApp(db, cfg, schedule, logger)
	if err != nil {
		return err
	}
	arrs, compares, availability, refreshes := app.arrs, app.compares, app.availability, app.refreshes
	addr := net.JoinHostPort(cfg.Host, strconv.Itoa(cfg.Port))
	listener, err := (&net.ListenConfig{}).Listen(ctx, "tcp", addr)
	if err != nil {
		return fmt.Errorf("listen HTTP: %w", err)
	}
	pollCtx, stopPoller := context.WithCancel(ctx)
	profilesDone := make(chan struct{})
	go func() { defer close(profilesDone); app.auth.RunProfileCleanup(pollCtx, time.Tick(2*time.Second)) }()
	defer func() { stopPoller(); <-profilesDone }()
	ticker := time.NewTicker(cfg.ArrPollInterval)
	pollDone := make(chan struct{})
	go func() { defer close(pollDone); arrs.Run(pollCtx, ticker.C) }()
	defer func() { stopPoller(); ticker.Stop(); <-pollDone }()
	watchDone := make(chan struct{})
	go func() {
		defer close(watchDone)
		app.watch.Run(pollCtx, time.Tick(cfg.WatchPollInterval), time.Tick(cfg.WatchPlexPollInterval))
	}()
	defer func() { stopPoller(); <-watchDone }()
	streamsDone := make(chan struct{})
	go func() { defer close(streamsDone); app.watch.RunStreams(pollCtx, time.Tick(watch.StreamCheckInterval)) }()
	defer func() { stopPoller(); <-streamsDone }()
	musicTicker := time.NewTicker(5 * time.Second)
	musicDone := make(chan struct{})
	go func() { defer close(musicDone); app.requests.Run(pollCtx, musicTicker.C) }()
	defer func() { stopPoller(); musicTicker.Stop(); <-musicDone }()
	compareDone := make(chan struct{})
	go func() {
		defer close(compareDone)
		if err := compares.Run(pollCtx); err != nil && pollCtx.Err() == nil {
			logger.Error().Err(err).Msg("Library compare stopped")
		}
	}()
	defer func() { stopPoller(); <-compareDone }()
	healthDone := make(chan struct{})
	go func() {
		defer close(healthDone)
		if err := availability.Run(pollCtx); err != nil && pollCtx.Err() == nil {
			logger.Error().Err(err).Msg("Server health monitor stopped")
		}
	}()
	defer func() { stopPoller(); <-healthDone }()
	refreshDone := make(chan struct{})
	go func() {
		defer close(refreshDone)
		if err := refreshes.Run(pollCtx); err != nil && pollCtx.Err() == nil {
			logger.Error().Err(err).Msg("Refresh dispatcher stopped")
		}
	}()
	defer func() { stopPoller(); <-refreshDone }()
	passesDone := make(chan struct{})
	go func() {
		defer close(passesDone)
		if err := refreshes.RunPasses(pollCtx); err != nil && pollCtx.Err() == nil {
			logger.Error().Err(err).Msg("Confirmation passes stopped")
		}
	}()
	defer func() { stopPoller(); <-passesDone }()
	albumsDone := make(chan struct{})
	go func() {
		defer close(albumsDone)
		if err := refreshes.RunAlbumChecks(pollCtx); err != nil && pollCtx.Err() == nil {
			logger.Error().Err(err).Msg("Album confirmations stopped")
		}
	}()
	defer func() { stopPoller(); <-albumsDone }()
	server := &http.Server{
		Handler: app.router, ReadHeaderTimeout: readHeaderTimeout, IdleTimeout: idleTimeout,
		BaseContext: func(net.Listener) context.Context { return ctx },
	}
	done := make(chan error, 1)
	go func() { done <- server.Serve(listener) }()
	logger.Info().Str("address", listener.Addr().String()).Str("version", buildinfo.Version).
		Str("commit", buildinfo.Commit).Str("buildDate", buildinfo.Date).Msg("HTTP server started")
	select {
	case err := <-done:
		if !errors.Is(err, http.ErrServerClosed) {
			return fmt.Errorf("serve HTTP: %w", err)
		}
		return nil
	case <-ctx.Done():
	}
	logger.Info().Msg("HTTP server stopping")
	if err := server.Shutdown(context.WithoutCancel(ctx)); err != nil {
		return fmt.Errorf("stop HTTP: %w", err)
	}
	if err := <-done; !errors.Is(err, http.ErrServerClosed) {
		return fmt.Errorf("serve HTTP: %w", err)
	}
	return nil
}

// app holds the services run starts and the router that serves them.
type app struct {
	auth         auth.Service
	watch        *watch.Service
	arrs         *arr.Service
	compares     *compare.Service
	availability *health.Service
	refreshes    *dispatch.Service
	requests     *requests.Service
	router       chi.Router
}

// newApp wires every service and mounts its routes. The route table test
// builds its router here too, so it walks exactly what production serves.
func newApp(db *store.Store, cfg config.Config, schedule compare.Schedule, logger zerolog.Logger) (*app, error) {
	requestService := requests.New(db, logger, nil, requests.WithBaseURL(cfg.BaseURL))
	appURL := cfg.AppURL()
	arrs := arr.New(db, logger, nil, arr.WithRequests(requestService))
	compares := compare.New(db, schedule, logger, nil, compare.WithPublicURL(appURL))
	availability := health.New(db, cfg.AnchorPath, logger, nil)
	refreshes := dispatch.New(db, cfg.RefreshQuietPeriod, logger, nil, dispatch.WithAvailability(availability), dispatch.WithPassInterval(cfg.PassInterval), dispatch.WithPublicURL(appURL), dispatch.WithAlbumReader(requestService))
	watchService := watch.New(db, logger, nil, watch.WithPlexPollInterval(cfg.WatchPlexPollInterval))
	registry := connections.New(db, nil, logger, connections.WithArrAdded(arrs.Wake), connections.WithHealth(availability), connections.WithServerSaved(func() { compares.Wake(); watchService.Wake("") }), connections.WithPublicURL(appURL))
	ui := webui.New(db, refreshes, availability, cfg.AnchorPath, cfg.RefreshQuietPeriod, cfg.PassInterval).WithWatch(watchService)
	signIn := auth.New(db, cfg.SecureCookie, auth.WithPublicURL(cfg.PublicURL), auth.WithCookiePath(cfg.BaseURL), auth.WithLogger(logger))
	router, err := api.NewRouter(signIn, registry,
		api.WithBaseURL(cfg.BaseURL),
		api.WithGroups(db, groups.Providers{TMDB: cfg.TMDBAPIKey != "", Fanart: cfg.FanartAPIKey != "", Anchor: cfg.AnchorPath != ""}),
		api.WithMusicArt(db, requestService, musicart.New(filepath.Join(cfg.Dir, "music-art"), cfg.FanartAPIKey, logger)),
		api.WithPlays(db, requestService),
		api.WithWatchStats(db, requestService, logger),
		api.WithTitleWatch(db, requestService.ArtistTracks, logger),
		api.WithViewers(db),
		api.WithPeople(db, logger),
		api.WithStreams(watchService, requestService, db),
		api.WithRecentlyAdded(watchService, requestService, db, logger),
		api.WithTautulli(db, watchService.Wake),
		api.WithArrWebhooks(http.HandlerFunc(arrs.Webhook)),
		api.WithCompare(http.HandlerFunc(compares.CheckNow)),
		api.WithRequests(requestService.Routes()),
		api.WithHousehold(requestService.HouseholdRoutes()),
		api.WithDiscover(requestService.Discovery()),
		api.WithActivity(http.HandlerFunc(requestService.Activity)),
		api.WithActivityOpen(http.HandlerFunc(requestService.OpenActivity)),
		api.WithWebUI(ui.Routes()),
	)
	if err != nil {
		return nil, fmt.Errorf("create HTTP router: %w", err)
	}
	return &app{auth: signIn, watch: watchService, arrs: arrs, compares: compares, availability: availability, refreshes: refreshes, requests: requestService, router: router}, nil
}
