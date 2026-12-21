// SPDX-License-Identifier: GPL-2.0-or-later

package api

import (
	"context"
	"encoding/json/v2"
	"errors"
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"
	"github.com/rs/zerolog"

	"github.com/curatebrr/curatebrr/internal/requests"
	"github.com/curatebrr/curatebrr/internal/store"
)

// ArtistTracks resolves a MusicBrainz artist ID to the name its track plays
// carry and the albums of its tracks.
type ArtistTracks func(ctx context.Context, mbid string) (requests.ArtistTracks, error)

// WithTitleWatch mounts one title's Watched read behind API authentication.
func WithTitleWatch(db *store.Store, artistTracks ArtistTracks, log zerolog.Logger) Option {
	return func(options *routerOptions) { options.titleWatch = titleWatchHandler(db, artistTracks, log) }
}

func titleWatchHandler(db *store.Store, artistTracks ArtistTracks, log zerolog.Logger) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		id := chi.URLParam(r, "id")
		title := store.WatchTitle{Kind: store.WatchTitleKind(chi.URLParam(r, "kind"))}
		// Clients get a constant message; the cause stays in the log.
		failed := func(err error, message string) {
			log.Warn().Err(err).Str("kind", string(title.Kind)).Str("id", id).Msg(message)
		}
		var artist requests.ArtistTracks
		switch title.Kind {
		case store.WatchMovie, store.WatchSeries:
			n, err := strconv.ParseInt(id, 10, 64)
			if err != nil || n <= 0 {
				http.Error(w, `{"error":"Invalid title id"}`, http.StatusBadRequest)
				return
			}
			title.ID = n
		case store.WatchArtist:
			var err error
			artist, err = artistTracks(r.Context(), id)
			if errors.Is(err, requests.ErrArtistNotFound) {
				http.Error(w, `{"error":"Artist not found in Lidarr"}`, http.StatusNotFound)
				return
			}
			if err != nil {
				failed(err, "Title watch artist lookup failed")
				http.Error(w, `{"error":"Lidarr did not return the artist"}`, http.StatusBadGateway)
				return
			}
			title.Artist = artist.Name
		default:
			http.NotFound(w, r)
			return
		}
		watch, err := db.TitleWatch(r.Context(), title)
		if err != nil {
			failed(err, "Title watch read failed")
			http.Error(w, `{"error":"Plays unavailable"}`, http.StatusInternalServerError)
			return
		}
		if title.Kind == store.WatchArtist {
			for i := range watch.Units {
				watch.Units[i].Album = artist.Album(watch.Units[i].MusicBrainzID, watch.Units[i].Title)
			}
		}
		// The status is already sent, so a failed write can only be logged.
		if err := json.MarshalWrite(w, watch); err != nil {
			failed(err, "Title watch response write failed")
		}
	})
}
