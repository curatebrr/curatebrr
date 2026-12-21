// SPDX-License-Identifier: GPL-2.0-or-later

package auth

import (
	"context"
	"crypto/rand"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/curatebrr/curatebrr/internal/profile"
	"github.com/curatebrr/curatebrr/internal/silo"
	"github.com/curatebrr/curatebrr/internal/store"
)

type ownProfile struct {
	ID        int64    `json:"id"`
	Kind      string   `json:"kind"`
	Label     string   `json:"label"`
	Name      string   `json:"name"`
	Providers []string `json:"providers"`
}

func (s *service) listProfiles(w http.ResponseWriter, r *http.Request) {
	links, err := s.db.ProfileLinks(r.Context(), CurrentUserID(r.Context()))
	providers, providerErr := s.db.ProfileProviders(r.Context())
	if err != nil || providerErr != nil {
		failure(w, http.StatusInternalServerError, "Account unavailable")
		return
	}
	items := make([]ownProfile, 0, len(links))
	for _, l := range links {
		item := ownProfile{l.ID, l.Kind, l.Label, l.Name, []string{}}
		for _, p := range providers {
			if p.Kind == l.Kind && p.ServerID == l.ServerID {
				if len(item.Providers) == 0 {
					item.Label = p.Label
				}
				item.Providers = append(item.Providers, p.ID)
			}
		}
		items = append(items, item)
	}
	respond(w, http.StatusOK, map[string]any{"items": items})
}

func (s *service) unlinkProfile(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil || id < 1 {
		failure(w, http.StatusBadRequest, "Invalid link")
		return
	}
	if err := s.db.UnlinkProfile(r.Context(), *currentUser(r), id); err != nil {
		failure(w, http.StatusNotFound, "Profile link unavailable")
		return
	}
	s.detachAttempt(r)
	s.db.NotifyUI()
	w.WriteHeader(http.StatusNoContent)
}

func (s *service) profileAccess(w http.ResponseWriter, r *http.Request, purpose string) bool {
	if !s.requesterBrowser(r) {
		failure(w, http.StatusForbidden, "Browser session required")
		return false
	}
	if purpose == signIn {
		// A revoked requester session can still carry a user ID. Use the same
		// access check as /auth/status before requiring a sign-out.
		_, err := s.authenticate(r)
		if err == nil {
			failure(w, http.StatusConflict, "Sign out before changing accounts")
			return false
		}
		if !errors.Is(err, store.ErrUserNotFound) {
			failure(w, http.StatusInternalServerError, "Authentication unavailable")
			return false
		}
	}
	return true
}

type profileStart struct {
	Provider    string
	BrowserHTTP bool
}

func (s *service) startProfile(w http.ResponseWriter, r *http.Request, purpose string) {
	if !s.profileAccess(w, r, purpose) {
		return
	}
	kind := chi.URLParam(r, "kind")
	var input profileStart
	var account credentials
	switch kind {
	case "jellyfin", "silo":
		if !decodeJSON(w, r, &input, "Invalid sign-in choice") {
			return
		}
	case "emby":
		body := struct {
			*profileStart
			*credentials
		}{&input, &account}
		if !decodeJSON(w, r, &body, "Invalid sign-in choice") {
			return
		}
		if strings.TrimSpace(account.Username) == "" || account.Password == "" {
			failure(w, http.StatusBadRequest, "Enter a username and password")
			return
		}
	default:
		failure(w, http.StatusNotFound, "Unknown profile type")
		return
	}
	if !s.profileStarts.allow(s.now()) {
		failure(w, http.StatusTooManyRequests, "Please try again in a minute")
		return
	}
	p, err := s.db.ProfileProvider(r.Context(), input.Provider)
	if err != nil || p.Kind != kind {
		failure(w, http.StatusConflict, "Sign-in choice unavailable")
		return
	}
	var bindings map[string]store.ProfileBinding
	if purpose == signIn {
		bindings, err = s.db.ProfileBindings(r.Context(), p)
		if err != nil {
			failure(w, http.StatusServiceUnavailable, "Sign-in unavailable")
			return
		}
	}
	s.detachAttempt(r)
	target, err := s.profileTarget(r.Context(), r, p, input.BrowserHTTP)
	if err != nil {
		failure(w, http.StatusBadGateway, "Profile verification unavailable")
		return
	}
	device := rand.Text()
	if quickConnects(kind) {
		s.beginQuickConnect(w, r, purpose, p, target, device, bindings)
		return
	}
	result, err := target.emby.ProvePassword(r.Context(), device, account.Username, account.Password, p.ServerID)
	s.finishProfile(w, r, purpose, p, target, result, bindings[result.ID], nil, err)
}

// An upstream call can outlive a local logout or a switch to another account.
// Load an independent copy rather than reusing the request's session snapshot.
func (s *service) profileSessionCurrent(r *http.Request) bool {
	if r.Context().Err() != nil {
		return false
	}
	token := s.sessions.Token(r.Context())
	if token == "" {
		return s.sessions.GetString(r.Context(), "userID") == ""
	}
	ctx, err := s.sessions.Load(context.Background(), token)
	return err == nil && s.sessions.Token(ctx) == token && s.sessions.GetString(ctx, "userID") == s.sessions.GetString(r.Context(), "userID")
}

func (s *service) finishProfile(w http.ResponseWriter, r *http.Request, purpose string, p store.ProfileProvider, target profileTarget, result profile.Profile, binding store.ProfileBinding, owner map[string]silo.OwnerProfile, proofErr error) {
	if proofErr != nil || !s.profileSessionCurrent(r) {
		if errors.Is(proofErr, profile.ErrCleanup) {
			s.log.Warn().Str("kind", p.Kind).Msg("Temporary profile logout unconfirmed")
		}
		failure(w, http.StatusUnauthorized, "Could not verify this profile")
		return
	}
	if purpose == link {
		if !s.ownerProfileProtected(r.Context(), *currentUser(r), p, target, result, owner) {
			failure(w, http.StatusForbidden, "As the owner, choose your Silo profile on the account curatebrr connects with. If that account has other profiles, give yours a PIN in Silo first.")
			return
		}
		if err := s.db.LinkProfile(r.Context(), *currentUser(r), p, result.ID, result.Name); err != nil {
			failure(w, http.StatusConflict, "Profile could not be linked")
			return
		}
		s.db.NotifyUI()
		w.WriteHeader(http.StatusNoContent)
		return
	}
	user, err := s.db.ProfileUser(r.Context(), p, result.ID, binding)
	if err != nil || !eligible(user) || !s.ownerProfileProtected(r.Context(), user, p, target, result, owner) {
		failure(w, http.StatusUnauthorized, "Could not verify this profile")
		return
	}
	if p.Kind == "silo" && user.IsOwner() {
		again, err := s.db.ProfileUser(r.Context(), p, result.ID, binding)
		if err != nil || again.ID != user.ID || !eligible(again) {
			failure(w, http.StatusUnauthorized, "Could not verify this profile")
			return
		}
	}
	s.replaceSession(w, r, user, http.StatusOK)
}

// Silo asks for the PIN when someone approves but keeps no record of it with
// the approval, so the profile must have been protected before the code was
// issued (before) and be unchanged since, which covers the approval.
func (s *service) ownerProfileProtected(ctx context.Context, user store.User, p store.ProfileProvider, target profileTarget, result profile.Profile, before map[string]silo.OwnerProfile) bool {
	if p.Kind != "silo" || !user.IsOwner() {
		return true
	}
	if target.silo == nil {
		return false
	}
	now, err := target.silo.OwnerProfiles(ctx)
	id := strings.ToLower(result.ID)
	current, ok := now[id]
	return err == nil && ok && current.Protected && before[id] == current
}
