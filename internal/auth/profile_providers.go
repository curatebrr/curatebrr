// SPDX-License-Identifier: GPL-2.0-or-later

package auth

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"unicode"

	"github.com/go-chi/chi/v5"
	"golang.org/x/text/unicode/norm"

	"github.com/google/uuid"

	"github.com/curatebrr/curatebrr/internal/emby"
	"github.com/curatebrr/curatebrr/internal/jellyfin"
	"github.com/curatebrr/curatebrr/internal/profile"
	"github.com/curatebrr/curatebrr/internal/silo"
	"github.com/curatebrr/curatebrr/internal/store"
)

var (
	providerLabel  = regexp.MustCompile(`^[\p{L}\p{Nd}][\p{L}\p{M}\p{Nd} _'’-]*$`)
	installationID = regexp.MustCompile(`^[A-Fa-f0-9]{32}$`)
)

func isProfile(kind string) bool { return kind == "jellyfin" || kind == "emby" || kind == "silo" }

func quickConnects(kind string) bool { return kind == "jellyfin" || kind == "silo" }

func (s *service) profileRoutes(r chi.Router) {
	r.With(browserOnly).Get("/profile-providers", s.listProviders)
	r.Route("/profiles", func(r chi.Router) {
		r.Use(s.profileBrowser)
		r.Get("/", s.listProfiles)
		r.Delete("/{id}", s.unlinkProfile)
		r.Post("/cancel", s.cancelAttempt)
		r.Post("/{kind}", func(w http.ResponseWriter, r *http.Request) { s.startProfile(w, r, link) })
		r.Post("/jellyfin/poll", func(w http.ResponseWriter, r *http.Request) { s.pollProfile(w, r, link) })
		r.Post("/silo/poll", func(w http.ResponseWriter, r *http.Request) { s.pollProfile(w, r, link) })
	})
}

func (s *service) profileBrowser(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !s.requesterBrowser(r) {
			failure(w, http.StatusForbidden, "Browser session required")
			return
		}
		user, err := s.authenticate(r)
		if err != nil || !eligible(user) {
			failure(w, http.StatusUnauthorized, "Sign in required")
			return
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), userContextKey{}, user)))
	})
}

func eligible(u store.User) bool {
	return u.IsOwner() || u.Role == store.RoleRequester && u.Permissions.Enabled
}

type providerSetting struct {
	ConnectionID string `json:"connectionId"`
	Label        string `json:"label"`
	AllowHTTP    bool   `json:"allowHTTP"`
}

func (s *service) providerSettings(w http.ResponseWriter, r *http.Request) {
	providers, err := s.db.ProfileProviders(r.Context())
	if err != nil {
		failure(w, http.StatusInternalServerError, "Sign-in settings unavailable")
		return
	}
	settings := make([]providerSetting, 0, len(providers))
	for _, p := range providers {
		settings = append(settings, providerSetting{p.ConnectionID, p.Label, p.AllowHTTP})
	}
	respond(w, http.StatusOK, map[string]any{"items": settings})
}

func (s *service) enableProvider(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Label     string
		AllowHTTP bool
	}
	if !decodeJSON(w, r, &input, "Invalid sign-in settings") {
		return
	}
	label := norm.NFC.String(strings.Trim(input.Label, " "))
	hidden := strings.ContainsFunc(label, func(r rune) bool {
		return unicode.In(r, unicode.Other_Default_Ignorable_Code_Point, unicode.Variation_Selector)
	})
	if hidden || !providerLabel.MatchString(label) || strings.Contains(label, "  ") {
		failure(w, http.StatusBadRequest, "Choose a public label starting with a letter or digit. Use single spaces between words.")
		return
	}
	// Verification can be slow. Only the latest save for this connection
	// may commit, and a disable must invalidate any pending save.
	id := chi.URLParam(r, "id")
	s.providerMu.Lock()
	if s.providerSaves == nil {
		s.providerSaves = make(map[string]*http.Request)
	}
	s.providerSaves[id] = r
	s.providerMu.Unlock()
	defer func() {
		s.providerMu.Lock()
		if s.providerSaves[id] == r {
			delete(s.providerSaves, id)
		}
		s.providerMu.Unlock()
	}()

	c, credential, err := s.db.ConnectionWithCredential(r.Context(), id)
	if err != nil || !isProfile(c.Kind) {
		failure(w, http.StatusNotFound, "Connection unavailable")
		return
	}
	if c.Kind != "silo" && !input.AllowHTTP && s.insecure(r, c.URL) {
		failure(w, http.StatusBadRequest, "Use HTTPS for the browser and server or explicitly allow HTTP")
		return
	}
	target, err := s.identifyProvider(r.Context(), c, credential)
	if errors.Is(err, silo.ErrNoPublicAddress) {
		failure(w, http.StatusBadRequest, "Set the Public URL in Silo's admin settings to the address people open Silo at, then enable sign-in again.")
		return
	}
	if err != nil {
		failure(w, http.StatusBadGateway, "Could not verify the installation")
		return
	}
	if !input.AllowHTTP && s.insecureTarget(r, target) {
		failure(w, http.StatusBadRequest, "Use HTTPS for the browser, Silo's web address and its Jellyfin-compatible address or explicitly allow HTTP")
		return
	}
	s.providerMu.Lock()
	if s.providerSaves[id] != r {
		s.providerMu.Unlock()
		failure(w, http.StatusConflict, "Sign-in settings changed")
		return
	}
	err = s.db.EnableProfileProvider(r.Context(), c, target.serverID, label, input.AllowHTTP)
	s.providerMu.Unlock()
	if err != nil {
		failure(w, http.StatusConflict, "Choose a unique label and check the saved connection")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *service) disableProvider(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	s.providerMu.Lock()
	delete(s.providerSaves, id)
	err := s.db.DisableProfileProvider(r.Context(), id)
	s.providerMu.Unlock()
	if err != nil {
		failure(w, http.StatusInternalServerError, "Could not disable sign-in")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// Trust the configured reverse proxy origin, never caller-supplied forwarding headers.
func (s *service) insecureTarget(r *http.Request, target profileTarget) bool {
	return s.insecure(r, target.address) || target.browser != "" && s.insecure(r, target.browser)
}

func listedAddress(p store.ProfileProvider, c store.Connection) string {
	switch {
	case p.Kind != "silo":
		return c.URL
	case p.AllowHTTP:
		return "http:"
	default:
		return "https:"
	}
}

func (s *service) insecure(r *http.Request, address string) bool {
	secure := r.TLS != nil || s.secure
	if s.publicURL != "" {
		public, err := url.Parse(s.publicURL)
		secure = err == nil && public.Scheme == "https"
	}
	upstream, err := url.Parse(address)
	return !secure || r.Header.Get("X-Curatebrr-Browser-HTTP") == "true" || err != nil || upstream.Scheme != "https"
}

type publicProvider struct {
	ID       string `json:"id"`
	Kind     string `json:"kind"`
	Label    string `json:"label"`
	Insecure bool   `json:"insecure"`
}

func (s *service) listProviders(w http.ResponseWriter, r *http.Request) {
	providers, err := s.db.ProfileProviders(r.Context())
	if err != nil {
		failure(w, http.StatusInternalServerError, "Sign-in choices unavailable")
		return
	}
	items := make([]publicProvider, 0, len(providers))
	for _, p := range providers {
		c, err := s.db.Connection(r.Context(), p.ConnectionID)
		if err != nil || c.CredentialRevision != p.Revision {
			continue
		}
		insecure := s.insecure(r, listedAddress(p, c))
		if !insecure || p.AllowHTTP {
			items = append(items, publicProvider{p.ID, p.Kind, p.Label, insecure})
		}
	}
	respond(w, http.StatusOK, map[string]any{"items": items})
}

// profileTarget is one verified installation. address is where curatebrr
// proves profiles: Silo's Jellyfin-compatible API for Silo. browser is the Silo
// web address a person approves on. Jellyfin and Emby report their installation
// ID on the same API, so for them compatID equals serverID.
type profileTarget struct {
	address  string
	serverID string
	compatID string
	browser  string
	quick    quickConnector
	jellyfin *jellyfin.Client
	emby     *emby.Client
	silo     *silo.Client
}

type quickConnector interface {
	StartQuickConnect(ctx context.Context, deviceID string) (profile.Challenge, error)
	ProveQuickConnect(ctx context.Context, deviceID, secret, expectedServerID string) (profile.Profile, error)
}

func (s *service) identifyProvider(ctx context.Context, c store.Connection, credential string) (profileTarget, error) {
	target := profileTarget{address: c.URL}
	switch c.Kind {
	case "jellyfin":
		client, err := jellyfin.New(c, credential, accountTimeout, s.transport)
		if err != nil {
			return target, err
		}
		server, err := client.Identity(ctx)
		if err != nil {
			return target, err
		}
		target.jellyfin, target.quick, target.serverID = client, client, strings.ToLower(server.ID)
	case "emby":
		client, err := emby.New(c, credential, accountTimeout, s.transport)
		if err != nil {
			return target, err
		}
		server, err := client.Identity(ctx)
		if err != nil {
			return target, err
		}
		target.emby, target.serverID = client, strings.ToLower(server.ID)
	case "silo":
		client, err := silo.New(c, credential, accountTimeout, s.log, s.transport)
		if err != nil {
			return target, err
		}
		signIn, err := client.SignIn(ctx)
		if err != nil {
			return target, err
		}
		target.silo, target.quick, target.serverID, target.compatID = client, signIn, signIn.ServerID, signIn.CompatServerID
		target.address, target.browser = signIn.Compat.String(), signIn.Web.String()
		if _, err := uuid.Parse(target.serverID); err != nil {
			return profileTarget{}, store.ErrConnectionChanged
		}
		return target, nil
	}
	if !installationID.MatchString(target.serverID) {
		return profileTarget{}, store.ErrConnectionChanged
	}
	target.compatID = target.serverID
	return target, nil
}

func (s *service) profileTarget(ctx context.Context, r *http.Request, p store.ProfileProvider, browserHTTP bool) (profileTarget, error) {
	c, credential, err := s.db.ConnectionWithCredential(ctx, p.ConnectionID)
	if err != nil || c.Kind != p.Kind || c.CredentialRevision != p.Revision || !p.AllowHTTP && (browserHTTP || r != nil && s.insecure(r, listedAddress(p, c))) {
		return profileTarget{}, store.ErrConnectionChanged
	}
	target, err := s.identifyProvider(ctx, c, credential)
	if err != nil || target.serverID != p.ServerID || !p.AllowHTTP && r != nil && s.insecureTarget(r, target) {
		return profileTarget{}, store.ErrConnectionChanged
	}
	if current, err := s.db.ProfileProvider(ctx, p.ID); err != nil || current != p {
		return profileTarget{}, store.ErrConnectionChanged
	}
	return target, nil
}
