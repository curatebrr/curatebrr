// SPDX-License-Identifier: GPL-2.0-or-later

package auth

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/curatebrr/curatebrr/internal/store"
)

const requesterEpochKey = "requesterEpoch"

func (s *service) requesterBrowser(r *http.Request) bool {
	return r.Header.Get("X-API-Key") == "" && s.sameOrigin(r)
}

func (s *service) RequireRequester(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !s.requesterBrowser(r) {
			failure(w, http.StatusForbidden, "Requester session required")
			return
		}
		user, err := s.authenticate(r)
		if errors.Is(err, store.ErrUserNotFound) {
			failure(w, http.StatusUnauthorized, "Sign in required")
			return
		}
		if err != nil {
			failure(w, http.StatusInternalServerError, "Authentication unavailable")
			return
		}
		if user.Role != store.RoleRequester {
			failure(w, http.StatusForbidden, "Requester access required")
			return
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), userContextKey{}, user)))
	})
}

func (s *service) RequesterSignOut(w http.ResponseWriter, r *http.Request) {
	s.signOut(w, r)
}

func (s *service) listRequesters(w http.ResponseWriter, r *http.Request) {
	accounts, err := s.db.Requesters(r.Context())
	if err != nil {
		failure(w, http.StatusInternalServerError, "Requesters unavailable")
		return
	}
	respond(w, http.StatusOK, accounts)
}

func (s *service) createRequester(w http.ResponseWriter, r *http.Request) {
	var input struct {
		credentials
		store.RequestPermissions
	}
	if !decodeJSON(w, r, &input, "Invalid requester") {
		return
	}
	input.Username = strings.TrimSpace(input.Username)
	if input.Username == "" {
		failure(w, http.StatusBadRequest, "Username is required")
		return
	}
	if !validNewPassword(w, input.Password) || !s.beginPasswordWork(w) {
		return
	}
	defer func() { <-s.passwordWork }()
	id, err := s.db.CreateRequester(r.Context(), input.Username, s.hashPassword(input.Password), input.RequestPermissions)
	if errors.Is(err, store.ErrUsernameTaken) {
		failure(w, http.StatusConflict, "Username already taken")
		return
	}
	if err != nil {
		failure(w, http.StatusInternalServerError, "Requester creation failed")
		return
	}
	respond(w, http.StatusCreated, store.Requester{ID: id, Username: input.Username, RequestPermissions: input.RequestPermissions})
}

func (s *service) updateRequester(w http.ResponseWriter, r *http.Request) {
	var permissions *store.RequestPermissions
	if !decodeJSON(w, r, &permissions, "Invalid request permissions") {
		return
	}
	if permissions == nil {
		failure(w, http.StatusBadRequest, "Invalid request permissions")
		return
	}
	id := chi.URLParam(r, "id")
	err := s.db.SetRequestPermissions(r.Context(), id, *permissions)
	if errors.Is(err, store.ErrUserNotFound) {
		failure(w, http.StatusNotFound, "Requester not found")
		return
	}
	if err != nil {
		failure(w, http.StatusInternalServerError, "Requester update failed")
		return
	}
	account, err := s.db.Requester(r.Context(), id)
	if err != nil {
		failure(w, http.StatusInternalServerError, "Requester unavailable")
		return
	}
	respond(w, http.StatusOK, account)
}
