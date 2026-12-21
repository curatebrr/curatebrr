// SPDX-License-Identifier: GPL-2.0-or-later

package api

import (
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
)

type groupResponse struct {
	Active    bool                   `json:"active"`
	Chosen    bool                   `json:"chosen"`
	Origin    string                 `json:"origin"`
	Settings  groups.Settings        `json:"settings"`
	Revisions map[groups.Group]int64 `json:"revisions"`
	Resolved  groups.Resolution      `json:"resolved"`
}

// WithGroups mounts the owner-only settings preview. It never saves or activates choices.
func WithGroups(db *store.Store, providers groups.Providers) Option {
	return func(options *routerOptions) {
		r := chi.NewRouter()
		handle := func(w http.ResponseWriter, r *http.Request) {
			snapshot, err := db.GroupSettings(r.Context(), providers)
			if err != nil {
				writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Could not load group settings"})
				return
			}
			settings := snapshot.Settings
			if r.Method == http.MethodPost {
				settings = groups.Settings{}
				if !decodeBody(w, r, &settings) {
					return
				}
				if err := settings.Validate(snapshot.Connections); err != nil {
					writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
					return
				}
			}
			writeJSON(w, http.StatusOK, groupResponse{Chosen: snapshot.Chosen, Origin: snapshot.Origin, Settings: settings, Revisions: snapshot.Revisions, Resolved: settings.Resolve(snapshot.Connections, providers)})
		}
		r.Get("/", handle)
		r.Post("/preview", handle)
		options.groups = r
		options.db = db
	}
}
