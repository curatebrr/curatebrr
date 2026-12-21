// SPDX-License-Identifier: GPL-2.0-or-later

// Package api provides authenticated API routing and the embedded web UI.
package api

import (
	"bytes"
	"context"
	"encoding/json"
	"io/fs"
	"net/http"
	"net/url"
	"path"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"

	"github.com/curatebrr/curatebrr/internal/auth"
	"github.com/curatebrr/curatebrr/internal/buildinfo"
	"github.com/curatebrr/curatebrr/internal/connections"
	"github.com/curatebrr/curatebrr/internal/store"
	"github.com/curatebrr/curatebrr/web"
)

// Option configures the API's optional service handlers.
type Option func(*routerOptions)

type routerOptions struct {
	db           *store.Store
	groups       http.Handler
	baseURL      string
	tautulli     http.Handler
	musicArt     http.Handler
	plays        http.Handler
	watchStats   http.Handler
	titleWatch   http.Handler
	viewers      http.Handler
	people       http.Handler
	streams      http.Handler
	additions    http.Handler
	arrWebhooks  http.Handler
	compare      http.Handler
	webUI        http.Handler
	requests     http.Handler
	household    http.Handler
	activity     http.Handler
	activityOpen http.Handler
	discover     http.Handler
}

// WithBaseURL mounts all routes at the normalized configuration path.
func WithBaseURL(baseURL string) Option {
	return func(options *routerOptions) { options.baseURL = baseURL }
}

func mount(baseURL string) func(http.Handler) http.Handler {
	prefix := strings.TrimSuffix(baseURL, "/")
	return func(next http.Handler) http.Handler {
		app := http.StripPrefix(prefix, next)
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch path := r.URL.EscapedPath(); {
			case path == prefix:
				target := url.URL{Path: baseURL, RawQuery: r.URL.RawQuery}
				http.Redirect(w, r, target.String(), http.StatusPermanentRedirect)
			case strings.HasPrefix(path, baseURL):
				app.ServeHTTP(w, r)
			default:
				http.NotFound(w, r)
			}
		})
	}
}

// WithDiscover mounts video browsing behind API authentication.
func WithDiscover(handler http.Handler) Option {
	return func(options *routerOptions) { options.discover = handler }
}

// WithActivity mounts the digest behind the shared API authentication check.
func WithActivity(handler http.Handler) Option {
	return func(options *routerOptions) { options.activity = handler }
}

// WithActivityOpen mounts native title redirects behind API authentication.
func WithActivityOpen(handler http.Handler) Option {
	return func(options *routerOptions) { options.activityOpen = handler }
}

// WithRequests mounts the request service behind API authentication.
func WithRequests(handler http.Handler) Option {
	return func(options *routerOptions) { options.requests = handler }
}

// WithHousehold mounts the isolated requester service outside the owner router.
func WithHousehold(handler http.Handler) Option {
	return func(options *routerOptions) { options.household = handler }
}

// WithWebUI mounts the UI data service behind API authentication.
func WithWebUI(handler http.Handler) Option {
	return func(options *routerOptions) { options.webUI = handler }
}

// WithCompare configures the authenticated compare trigger.
func WithCompare(handler http.Handler) Option {
	return func(options *routerOptions) { options.compare = handler }
}

// WithArrWebhooks configures the arr service's separately authenticated webhooks.
func WithArrWebhooks(handler http.Handler) Option {
	return func(options *routerOptions) { options.arrWebhooks = handler }
}

func compressLists(next http.Handler) http.Handler {
	compressed := middleware.Compress(3, "application/json")(next)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			switch r.URL.Path {
			case "/api/ui/activity", "/api/recently-added", "/api/plays", "/api/stats/watch", "/api/mismatches", "/api/requests":
				for token := range strings.SplitSeq(r.Header.Get("Accept-Encoding"), ",") {
					if strings.EqualFold(strings.TrimSpace(token), "gzip") {
						compressed.ServeHTTP(w, r)
						return
					}
				}
				w.Header().Add("Vary", "Accept-Encoding")
			}
		}
		next.ServeHTTP(w, r)
	})
}

// NewRouter serves authenticated APIs, public sign-in routes, health and embedded UI assets.
func NewRouter(signIn auth.Service, registry *connections.Service, options ...Option) (chi.Router, error) {
	assets, err := web.Assets()
	if err != nil {
		return nil, err
	}
	configured := routerOptions{baseURL: "/"}
	for _, option := range options {
		option(&configured)
	}
	r := chi.NewRouter()
	r.Use(middleware.Recoverer)
	if configured.baseURL != "/" {
		r.Use(mount(configured.baseURL))
	}
	r.Use(signIn.Middleware)
	r.Mount("/auth", signIn.PublicRoutes())
	gate := featureGate(r, configured.db)
	if configured.arrWebhooks != nil {
		r.Method(http.MethodPost, "/webhooks/arr/{id}", arrWebhookWork(configured.arrWebhooks))
	}
	if configured.household != nil {
		r.Route("/api/household", func(r chi.Router) {
			r.Use(signIn.RequireRequester)
			if configured.db != nil {
				r.Use(gate)
			}
			r.Post("/sign-out", signIn.RequesterSignOut)
			r.Mount("/", configured.household)
			r.NotFound(http.NotFound)
		})
	}
	r.Route("/api", func(r chi.Router) {
		r.Use(signIn.RequireOwner)
		if configured.db != nil {
			r.Use(gate)
		}
		r.Use(compressLists)
		if configured.groups != nil {
			r.Mount("/groups", configured.groups)
		}
		if configured.tautulli != nil {
			r.Mount("/watch/tautulli", configured.tautulli)
		}
		if configured.musicArt != nil {
			r.Method(http.MethodGet, "/music-art/{kind}/{id}", configured.musicArt)
		}
		if configured.plays != nil {
			r.Method(http.MethodGet, "/plays", configured.plays)
		}
		if configured.watchStats != nil {
			r.Method(http.MethodGet, "/stats/watch", configured.watchStats)
		}
		if configured.titleWatch != nil {
			r.Method(http.MethodGet, "/titles/{kind}/{id}/watch", configured.titleWatch)
		}
		if configured.viewers != nil {
			r.Method(http.MethodGet, "/viewers", configured.viewers)
		}
		if configured.people != nil {
			r.Mount("/people", configured.people)
		}
		if configured.streams != nil {
			r.Method(http.MethodGet, "/streams", configured.streams)
		}
		if configured.additions != nil {
			r.Method(http.MethodGet, "/recently-added", configured.additions)
		}
		if configured.discover != nil {
			r.Method(http.MethodGet, "/discover", configured.discover)
		}
		if configured.activity != nil {
			r.Method(http.MethodGet, "/activity", configured.activity)
		}
		if configured.activityOpen != nil {
			r.Method(http.MethodGet, "/activity/open", configured.activityOpen)
		}
		r.Mount("/auth", signIn.ProtectedRoutes())
		if configured.compare != nil {
			r.Method(http.MethodPost, "/compare", configured.compare)
		}
		if registry != nil {
			r.Mount("/connections", registry.Routes())
		}
		if configured.requests != nil {
			r.Mount("/requests", configured.requests)
		}
		if configured.webUI != nil {
			r.Mount("/", configured.webUI)
		}
		r.NotFound(http.NotFound)
	})
	r.Get("/health", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"status": "ok", "version": buildinfo.Version})
	})
	r.Get("/*", func(w http.ResponseWriter, req *http.Request) {
		name := strings.TrimPrefix(path.Clean(req.URL.Path), "/")
		if name == "api" || strings.HasPrefix(name, "api/") {
			http.NotFound(w, req)
			return
		}
		if name == "" || path.Ext(name) == "" {
			name = "index.html" // Let TanStack Router handle frontend locations.
		}
		if path.Ext(name) == ".js" || path.Ext(name) == ".css" {
			w.Header().Add("Vary", "Accept-Encoding")
			var gzip bool
			for encoding := range strings.SplitSeq(req.Header.Get("Accept-Encoding"), ",") {
				switch strings.ToLower(strings.TrimSpace(encoding)) {
				case "br":
					if serveCompressed(w, req, assets, name, "br", ".br") {
						return
					}
				case "gzip":
					gzip = true
				}
			}
			if gzip && serveCompressed(w, req, assets, name, "gzip", ".gz") {
				return
			}
		}
		content, err := fs.ReadFile(assets, name)
		if err != nil {
			http.NotFound(w, req)
			return
		}
		if name == "index.html" {
			w.Header().Set("Cache-Control", "no-cache")
			content = bytes.Replace(content, []byte(`<base href="/"`), []byte(`<base href="`+configured.baseURL+`"`), 1)
		}
		http.ServeContent(w, req, name, time.Time{}, bytes.NewReader(content))
	})
	return r, nil
}

func serveCompressed(w http.ResponseWriter, req *http.Request, assets fs.FS, name, encoding, suffix string) bool {
	data, err := fs.ReadFile(assets, name+suffix)
	if err != nil {
		return false
	}
	w.Header().Set("Content-Encoding", encoding)
	http.ServeContent(w, req, name, time.Time{}, bytes.NewReader(data))
	return true
}

// Arr authentication cannot consume the slots reserved for Owner sign-in/setup.
// Two concurrent verifications bound Argon2id memory use. Waiters stop when
// their request is cancelled or after 30 seconds without a free slot.
func arrWebhookWork(next http.Handler) http.Handler {
	slots := make(chan struct{}, 2)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
		defer cancel()
		select {
		case slots <- struct{}{}:
			defer func() { <-slots }()
		case <-ctx.Done():
		}
		if ctx.Err() != nil {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusServiceUnavailable)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "Password work wait ended; retry later"})
			return
		}
		next.ServeHTTP(w, r)
	})
}
