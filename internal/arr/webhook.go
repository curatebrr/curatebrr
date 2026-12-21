// SPDX-License-Identifier: GPL-2.0-or-later

package arr

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
)

// Webhook uses only the arr connection's own basic-auth credentials. Radarr and
// Sonarr payloads nudge history polling; Lidarr payloads save folder intents.
// The router shares the existing separate webhook password-work pool for all three.
func (s *Service) Webhook(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	received := time.Now().UTC()
	id := chi.URLParam(r, "id")
	username, password, ok := r.BasicAuth()
	if !ok || username == "" || password == "" {
		webhookDenied(w)
		return
	}
	c, _, err := s.db.ConnectionWithCredential(r.Context(), id)
	if errors.Is(err, store.ErrConnectionNotFound) {
		s.verifyPassword(password, s.dummyPasswordHash)
		webhookDenied(w)
		return
	}
	if err != nil {
		webhookFailure(w, http.StatusInternalServerError, "Webhook storage unavailable")
		return
	}
	if (c.Kind != "radarr" && c.Kind != "sonarr" && c.Kind != "lidarr") || c.Webhook == nil {
		s.verifyPassword(password, s.dummyPasswordHash)
		webhookDenied(w)
		return
	}
	supplied := sha256.Sum256([]byte(username))
	saved := sha256.Sum256([]byte(c.Webhook.Username))
	usernameOK := subtle.ConstantTimeCompare(supplied[:], saved[:]) == 1
	passwordOK := s.verifyPassword(password, c.Webhook.PasswordHash)
	if !usernameOK || !passwordOK {
		webhookDenied(w)
		return
	}
	rt, err := s.db.Runtime(r.Context())
	if err != nil {
		webhookFailure(w, http.StatusInternalServerError, "Webhook storage unavailable")
		return
	}
	if !rt.Allows(groups.Refreshes, id) && (c.Kind == "lidarr" || !rt.Allows(groups.Requests, id)) {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	payload, err := io.ReadAll(r.Body)
	if err != nil {
		webhookFailure(w, http.StatusBadRequest, "Invalid webhook payload")
		return
	}
	if c.Kind == "lidarr" {
		s.lidarrWebhook(w, r, c, payload, received)
		return
	}
	var message struct {
		Type  string `json:"eventType"`
		Movie struct {
			titleResource
			FolderPath string `json:"folderPath"`
		} `json:"movie"`
		Series titleResource `json:"series"`
	}
	if json.Unmarshal(payload, &message) != nil {
		webhookFailure(w, http.StatusBadRequest, "Invalid webhook payload")
		return
	}
	if (c.Kind == "radarr" && message.Type == "MovieDelete") || (c.Kind == "sonarr" && message.Type == "SeriesDelete") {
		resource := message.Movie.titleResource
		resource.Path = message.Movie.FolderPath
		if c.Kind == "sonarr" {
			resource = message.Series
		}
		title := resource.title(c.Kind)
		title.Removed = true
		event := store.ArrEvent{TitleID: title.ID, TitleKey: title.Key,
			Type: message.Type, Date: received, Payload: payload}
		if err := s.db.SaveArrWebhook(r.Context(), c, event, title); err != nil {
			if errors.Is(err, store.ErrArrPollStale) {
				webhookFailure(w, http.StatusConflict, "Webhook write skipped because the connection changed")
				return
			}
			webhookFailure(w, http.StatusInternalServerError, "Webhook storage unavailable")
			return
		}
	}
	s.Wake(id)
	w.WriteHeader(http.StatusNoContent)
}

func webhookDenied(w http.ResponseWriter) {
	w.Header().Set("WWW-Authenticate", `Basic realm="curatebrr arr webhook"`)
	webhookFailure(w, http.StatusUnauthorized, "Webhook authentication required")
}

func webhookFailure(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": message})
}
