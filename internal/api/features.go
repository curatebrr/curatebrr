// SPDX-License-Identifier: GPL-2.0-or-later

package api

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
)

type requirement func(store.Runtime) bool

func always(store.Runtime) bool           { return true }
func requestsReady(r store.Runtime) bool  { return r.Ready(groups.Requests) }
func refreshesReady(r store.Runtime) bool { return r.Ready(groups.Refreshes) }
func playbackReady(r store.Runtime) bool  { return r.Ready(groups.Playback) }
func shared(r store.Runtime) bool {
	return requestsReady(r) || refreshesReady(r) || playbackReady(r) || recent(r)
}
func recent(r store.Runtime) bool       { return len(r.Resolution.RecentlyAdded) > 0 }
func recording(r store.Runtime) bool    { return r.Option(groups.Playback, groups.Recording) }
func household(r store.Runtime) bool    { return r.Option(groups.Requests, groups.Household) }
func confirmation(r store.Runtime) bool { return r.Option(groups.Refreshes, groups.Confirmation) }
func comparison(r store.Runtime) bool   { return r.Option(groups.Refreshes, groups.Comparison) }
func mismatches(r store.Runtime) bool   { return confirmation(r) || comparison(r) }

var requirements = map[string]requirement{
	"/household/screens":                always,
	"/household/sign-out":               always,
	"/household/search":                 household,
	"/household/title":                  household,
	"/household/requests":               household,
	"/household/discover":               func(r store.Runtime) bool { return household(r) && r.Resolution.VideoDiscovery },
	"/requests":                         requestsReady,
	"/requests/{id}":                    requestsReady,
	"/requests/search":                  requestsReady,
	"/requests/title":                   func(r store.Runtime) bool { return requestsReady(r) || refreshesReady(r) },
	"/requests/details":                 shared,
	"/requests/collection":              requestsReady,
	"/requests/options":                 requestsReady,
	"/requests/defaults":                requestsReady,
	"/requests/preview":                 requestsReady,
	"/requests/tags":                    func(r store.Runtime) bool { return r.Option(groups.Requests, groups.Tags) },
	"/requests/rules":                   func(r store.Runtime) bool { return r.Option(groups.Requests, groups.Rules) },
	"/requests/sources":                 household,
	"/requests/sources/{kind}":          household,
	"/requests/approvals":               household,
	"/requests/approvals/{id}/{action}": household,
	"/discover":                         func(r store.Runtime) bool { return r.Option(groups.Requests, groups.Discover) },
	"/streams":                          playbackReady,
	"/plays":                            recording,
	"/stats/watch":                      recording,
	"/titles/{kind}/{id}/watch":         recording,
	"/people":                           recording,
	"/people/linked":                    recording,
	"/people/suggestions":               recording,
	"/people/{id}":                      recording,
	"/people/{id}/viewers":              recording,
	"/people/{id}/viewers/{viewer}":     recording,
	"/viewers":                          recording,
	"/watch/tautulli/{id}":              func(r store.Runtime) bool { return r.Option(groups.Playback, groups.Tautulli) },
	"/activity":                         confirmation,
	"/activity/open":                    confirmation,
	"/ui/activity":                      refreshesReady,
	"/activity/{id}/events":             refreshesReady,
	"/titles/{kind}/{id}/refresh":       refreshesReady,
	"/mismatches":                       mismatches,
	"/mismatches/{id}/refresh":          func(r store.Runtime) bool { return r.Option(groups.Refreshes, groups.Retries) },
	"/compare":                          comparison,
	"/servers/{id}/send-held":           refreshesReady,
	"/servers":                          shared,
	"/servers/{id}/libraries":           shared,
	"/music-art/{kind}/{id}":            shared,
	"/events":                           shared,
	"/recently-added":                   recent,
}

func routeRequirement(pattern string) requirement {
	key := strings.TrimSuffix(strings.TrimPrefix(strings.ReplaceAll(pattern, "/*/", "/"), "/api"), "/")
	area, _, _ := strings.Cut(strings.TrimPrefix(key, "/"), "/")
	switch area {
	case "auth", "connections", "groups":
		return always
	}
	return requirements[key]
}

func featureGate(router chi.Router, db *store.Store) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			rt, err := db.Runtime(r.Context())
			if err != nil {
				http.Error(w, "Settings unavailable", http.StatusServiceUnavailable)
				return
			}
			if rt.Chosen {
				pattern := router.Find(chi.NewRouteContext(), r.Method, r.URL.EscapedPath())
				allowed := routeRequirement(pattern)
				if allowed == nil || !allowed(rt) {
					http.NotFound(w, r)
					return
				}
			}
			next.ServeHTTP(w, r)
		})
	}
}

// CheckFeatureRoutes checks the full application router for unclassified API routes.
func CheckFeatureRoutes(router chi.Router) error {
	return chi.Walk(router, func(method, pattern string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		if strings.HasPrefix(pattern, "/api/") && routeRequirement(pattern) == nil {
			return fmt.Errorf("missing feature for %s %s", method, pattern)
		}
		return nil
	})
}
