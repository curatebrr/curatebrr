// SPDX-License-Identifier: GPL-2.0-or-later

package api

import (
	"encoding/json/v2"
	"net/http"

	"github.com/rs/zerolog"

	"github.com/curatebrr/curatebrr/internal/watch"
)

type linkedAddition struct {
	watch.Addition `json:",inline"`
	ArtistID       *string `json:"artistId"`
	PosterURL      *string `json:"posterUrl"`
}

// WithRecentlyAdded mounts the selected libraries' newest additions behind API authentication.
func WithRecentlyAdded(source *watch.Service, artists Artists, posters Posters, log zerolog.Logger) Option {
	return func(options *routerOptions) {
		options.additions = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Cache-Control", "no-store")
			kind := r.URL.Query().Get("mediaType")
			switch kind {
			case "", "movie", "episode", "album":
			default:
				log.Warn().Str("mediaType", kind).Msg("Invalid recently added media type")
				http.Error(w, `{"error":"Invalid media type"}`, http.StatusBadRequest)
				return
			}
			items, unavailable, err := source.RecentlyAdded(r.Context(), kind)
			if err != nil {
				log.Error().Err(err).Str("mediaType", kind).Msg("Recently added unavailable")
				http.Error(w, `{"error":"Recently added unavailable"}`, http.StatusInternalServerError)
				return
			}
			identities := make([]string, len(items))
			for i, item := range items {
				identities[i] = posterIdentity(&item.MediaType, item.TMDBID, item.TVDBID)
			}
			found, err := postersFor(r.Context(), w, posters, identities)
			if err != nil {
				log.Warn().Err(err).Str("mediaType", kind).Int("items", len(items)).Msg("Recently added posters unavailable")
				found = nil
			}
			linked := make([]linkedAddition, len(items))
			var ids map[string]string
			for i, item := range items {
				linked[i] = linkedAddition{Addition: item, ArtistID: artistID(r.Context(), artists, &ids, &item.MediaType, item.Artist), PosterURL: posterURL(found, identities[i])}
				if item.MediaType == "album" {
					linked[i].PosterURL = options.cover("album", linked[i].ArtistID, item.Artist, item.Title, nil)
				}
			}
			if err := json.MarshalWrite(w, struct {
				Items       []linkedAddition `json:"items"`
				Unavailable []string         `json:"unavailable"`
			}{linked, unavailable}); err != nil {
				log.Error().Err(err).Str("mediaType", kind).Msg("Writing recently added response failed")
			}
		})
	}
}
