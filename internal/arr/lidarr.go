// SPDX-License-Identifier: GPL-2.0-or-later

package arr

import (
	"encoding/json"
	"errors"
	"net/http"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/curatebrr/curatebrr/internal/store"
)

// Payload fields follow Lidarr/Lidarr 0da14541927e22c7e5f6edc0dbe929ffdd8ad402,
// src/NzbDrone.Core/Notifications/Webhook/Webhook{Import,Rename,AlbumDelete,
// ArtistDelete}Payload.cs and WebhookArtist.cs.
// Fixtures are source-derived, not recorded.
type lidarrMessage struct {
	Type   string `json:"eventType"`
	Artist struct {
		Path string `json:"path"`
	} `json:"artist"`
	TrackFiles []struct {
		Path string `json:"path"`
	} `json:"trackFiles"`
	DeletedFiles      json.RawMessage `json:"deletedFiles"` // Array on upgrade, boolean on deletion.
	RenamedTrackFiles []struct {
		Path         string `json:"path"`
		PreviousPath string `json:"previousPath"`
	} `json:"renamedTrackFiles"`
}

func (s *Service) lidarrWebhook(w http.ResponseWriter, r *http.Request, source store.Connection, payload []byte, received time.Time) {
	var message lidarrMessage
	if json.Unmarshal(payload, &message) != nil {
		webhookFailure(w, http.StatusBadRequest, "Invalid webhook payload")
		return
	}
	folders, err := message.folders()
	if err != nil {
		webhookFailure(w, http.StatusBadRequest, "Invalid Lidarr folder paths")
		return
	}
	if len(folders) != 0 {
		event := store.ArrEvent{Type: message.Type, Date: received, Payload: payload}
		if err := s.db.SaveLidarrWebhook(r.Context(), source, event, folders); err != nil {
			if errors.Is(err, store.ErrArrPollStale) {
				webhookFailure(w, http.StatusConflict, "Webhook write skipped because the connection changed")
				return
			}
			webhookFailure(w, http.StatusInternalServerError, "Webhook storage unavailable")
			return
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

func (m lidarrMessage) folders() ([]string, error) {
	var files []string
	switch m.Type {
	case "Download": // Upgrades are Download with isUpgrade=true.
		for _, file := range m.TrackFiles {
			files = append(files, file.Path)
		}
		var deleted []struct {
			Path string `json:"path"`
		}
		if len(m.DeletedFiles) != 0 && json.Unmarshal(m.DeletedFiles, &deleted) != nil {
			return nil, errors.New("invalid deleted files")
		}
		for _, file := range deleted {
			files = append(files, file.Path)
		}
	case "Rename":
		for _, file := range m.RenamedTrackFiles {
			files = append(files, file.PreviousPath, file.Path)
		}
	case "AlbumDelete", "ArtistDelete":
		// These payloads have no track paths, and WebhookAlbum has no path.
	default:
		return nil, nil // Test, Grab, Retag and other notifications do not trigger.
	}
	folders := make([]string, 0)
	for _, file := range files {
		if file == "" {
			continue
		}
		folder := path.Dir(file)
		if !validLidarrFolder(file) || !validLidarrFolder(folder) {
			return nil, errors.New("invalid track path")
		}
		if !slices.Contains(folders, folder) {
			folders = append(folders, folder)
		}
	}
	if len(folders) == 0 {
		if !validLidarrFolder(m.Artist.Path) {
			return nil, errors.New("missing artist path")
		}
		folders = append(folders, path.Clean(m.Artist.Path))
	}
	return folders, nil
}

func validLidarrFolder(name string) bool {
	return path.IsAbs(name) && path.Clean(name) != "/" && !strings.ContainsRune(name, 0)
}
