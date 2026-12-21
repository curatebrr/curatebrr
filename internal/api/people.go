// SPDX-License-Identifier: GPL-2.0-or-later

package api

import (
	"encoding/json/v2"
	"errors"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
	"github.com/rs/zerolog"

	"github.com/curatebrr/curatebrr/internal/store"
)

// WithPeople mounts people behind the shared API authentication check. Only these routes
// and account linking join or separate viewers; suggestions are read, never applied.
func WithPeople(db *store.Store, log zerolog.Logger) Option {
	return func(options *routerOptions) {
		r := chi.NewRouter()
		fail := func(w http.ResponseWriter, err error) {
			status, message := http.StatusInternalServerError, "People unavailable"
			switch {
			case errors.Is(err, store.ErrPersonNotFound):
				status, message = http.StatusNotFound, "Person not found"
			case errors.Is(err, store.ErrViewerNotFound):
				status, message = http.StatusNotFound, "Viewer not found"
			case errors.Is(err, store.ErrViewerJoined):
				status, message = http.StatusConflict, "Viewer is joined into another person"
			case errors.Is(err, store.ErrPersonLinked):
				status, message = http.StatusConflict, "Linked accounts form this person; unlink them from Account"
			case errors.Is(err, store.ErrTooFewViewers):
				status, message = http.StatusBadRequest, "Join two or more viewers"
			default:
				log.Error().Err(err).Msg("People unavailable")
			}
			writeJSON(w, status, map[string]string{"error": message})
		}
		r.Get("/", func(w http.ResponseWriter, r *http.Request) {
			people, err := db.People(r.Context())
			if err != nil {
				fail(w, err)
				return
			}
			writeJSON(w, http.StatusOK, struct {
				Items []store.Person `json:"items"`
			}{people})
		})
		r.Get("/linked", func(w http.ResponseWriter, r *http.Request) {
			people, err := db.LinkedPeople(r.Context())
			if err != nil {
				fail(w, err)
				return
			}
			writeJSON(w, http.StatusOK, struct {
				Items []store.LinkedPerson `json:"items"`
			}{people})
		})
		r.Get("/suggestions", func(w http.ResponseWriter, r *http.Request) {
			suggestions, err := db.PersonSuggestions(r.Context())
			if err != nil {
				fail(w, err)
				return
			}
			writeJSON(w, http.StatusOK, struct {
				Items []store.PersonSuggestion `json:"items"`
			}{suggestions})
		})
		r.Post("/", func(w http.ResponseWriter, r *http.Request) {
			var input struct {
				Name    string  `json:"name"`
				Viewers []int64 `json:"viewers"`
			}
			if !decodeBody(w, r, &input) {
				return
			}
			name := strings.TrimSpace(input.Name)
			if utf8.RuneCountInString(name) > 100 {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Name is longer than 100 characters"})
				return
			}
			person, err := db.JoinViewers(r.Context(), name, input.Viewers)
			if err != nil {
				fail(w, err)
				return
			}
			writeJSON(w, http.StatusCreated, person)
		})
		r.Delete("/{id}", func(w http.ResponseWriter, r *http.Request) {
			id, ok := pathID(w, r, "id", "person")
			if !ok {
				return
			}
			if err := db.SeparatePerson(r.Context(), id); err != nil {
				fail(w, err)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		})
		r.Post("/{id}/viewers", func(w http.ResponseWriter, r *http.Request) {
			id, ok := pathID(w, r, "id", "person")
			if !ok {
				return
			}
			var input struct {
				Viewer int64 `json:"viewer"`
			}
			if !decodeBody(w, r, &input) {
				return
			}
			person, err := db.AddPersonViewer(r.Context(), id, input.Viewer)
			if err != nil {
				fail(w, err)
				return
			}
			writeJSON(w, http.StatusOK, person)
		})
		r.Delete("/{id}/viewers/{viewer}", func(w http.ResponseWriter, r *http.Request) {
			id, ok := pathID(w, r, "id", "person")
			if !ok {
				return
			}
			viewer, ok := pathID(w, r, "viewer", "viewer")
			if !ok {
				return
			}
			if _, err := db.RemovePersonViewer(r.Context(), id, viewer); err != nil {
				fail(w, err)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		})
		options.people = r
	}
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.MarshalWrite(w, value)
}

func pathID(w http.ResponseWriter, r *http.Request, param, name string) (int64, bool) {
	id, err := strconv.ParseInt(chi.URLParam(r, param), 10, 64)
	if err != nil || id < 1 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid " + name})
		return 0, false
	}
	return id, true
}

// decodeBody reads one small JSON object with no unknown members.
func decodeBody(w http.ResponseWriter, r *http.Request, target any) bool {
	contentType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || contentType != "application/json" {
		writeJSON(w, http.StatusUnsupportedMediaType, map[string]string{"error": "Use application/json"})
		return false
	}
	if json.UnmarshalRead(http.MaxBytesReader(w, r.Body, 16*1024), target, json.RejectUnknownMembers(true)) != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid request body"})
		return false
	}
	return true
}
