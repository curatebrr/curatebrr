// SPDX-License-Identifier: GPL-2.0-or-later

package api

import (
	"encoding/json/v2"
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/curatebrr/curatebrr/internal/store"
)

// WithTautulli mounts authenticated import status and durable background start.
func WithTautulli(db *store.Store, wake func(string)) Option {
	return func(o *routerOptions) {
		r := chi.NewRouter()
		r.Get("/{id}", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Cache-Control", "no-store")
			c, err := db.Connection(r.Context(), chi.URLParam(r, "id"))
			if err != nil || c.Kind != "tautulli" {
				http.Error(w, `{"error":"Tautulli connection not found"}`, 404)
				return
			}
			state, err := db.TautulliImport(r.Context(), c.ID)
			if err != nil {
				http.Error(w, `{"error":"Import progress unavailable"}`, 500)
				return
			}
			_ = json.MarshalWrite(w, state)
		})
		r.Post("/{id}", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			c, err := db.Connection(r.Context(), chi.URLParam(r, "id"))
			if err != nil || c.Kind != "tautulli" {
				http.Error(w, `{"error":"Tautulli connection not found"}`, 404)
				return
			}
			if err = db.StartTautulli(r.Context(), c); err != nil {
				http.Error(w, `{"error":"Import could not start"}`, 500)
				return
			}
			wake(c.ID)
			w.WriteHeader(http.StatusAccepted)
			_, _ = w.Write([]byte(`{"accepted":true}`))
		})
		o.tautulli = r
	}
}
