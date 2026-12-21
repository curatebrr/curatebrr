// SPDX-License-Identifier: GPL-2.0-or-later

package api

import (
	"errors"
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
)

type groupUpdate struct {
	Settings groups.Settings `json:"settings"`
	Version  string          `json:"version"`
}

// WithGroups mounts owner settings, including a local preview that never saves.
func WithGroups(db *store.Store, providers groups.Providers) Option {
	return func(options *routerOptions) {
		r := chi.NewRouter()
		handle := func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodPut && !saveGroups(w, r, db) {
				return
			}
			snapshot, err := db.GroupSettings(r.Context(), providers)
			if err != nil {
				writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Group settings unavailable"})
				return
			}
			view := snapshot.View(providers)
			if value := view.BrowserSources(); value != "" {
				w.Header().Set("Curatebrr-Sources", value)
			}
			if r.Method == http.MethodPost {
				var preview groups.Settings
				if !decodeBody(w, r, &preview) {
					return
				}
				if err := preview.Validate(snapshot.Connections); err != nil {
					writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
					return
				}
				snapshot.Settings = preview
				view = snapshot.View(providers)
				view.Active = false
			}
			writeJSON(w, http.StatusOK, view)
		}
		r.Get("/", handle)
		r.Put("/", handle)
		r.Post("/preview", handle)
		options.groups = r
		options.db = db
	}
}

func saveGroups(w http.ResponseWriter, r *http.Request, db *store.Store) bool {
	var input groupUpdate
	if !decodeBody(w, r, &input) {
		return false
	}
	if input.Version == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "A settings version is required"})
		return false
	}
	err := db.SaveGroupSettings(r.Context(), store.GroupSnapshot{Version: input.Version}, input.Settings)
	switch {
	case err == nil:
		return true
	case errors.Is(err, store.ErrGroupsChanged):
		writeJSON(w, http.StatusConflict, map[string]string{"error": "Settings changed, reload and try again"})
	case errors.Is(err, store.ErrInvalidGroupSettings):
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid or incomplete group settings"})
	default:
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Could not save group settings"})
	}
	return false
}
