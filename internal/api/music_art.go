// SPDX-License-Identifier: GPL-2.0-or-later

package api

import (
	"cmp"
	"context"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/curatebrr/curatebrr/internal/musicart"
	"github.com/curatebrr/curatebrr/internal/requests"
	"github.com/curatebrr/curatebrr/internal/store"
)

// WithMusicArt resolves artwork only when the browser requests an image.
func WithMusicArt(db *store.Store, source *requests.Service, images *musicart.Service) Option {
	return func(o *routerOptions) {
		o.musicArt = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "private, no-store")
			w.Header().Set("X-Content-Type-Options", "nosniff")
			query, ok := artworkQuery(r)
			if !ok {
				http.NotFound(w, r)
				return
			}
			connections, err := db.Connections(r.Context())
			if err != nil {
				http.Error(w, "Artwork unavailable", http.StatusInternalServerError)
				return
			}
			key := artworkKey(query, connections)
			data, err := images.Image(r.Context(), key, func(ctx context.Context) musicart.Sources {
				return source.ArtworkSources(ctx, query, connections)
			})
			if err != nil || len(data) == 0 {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", http.DetectContentType(data))
			_, _ = w.Write(data)
		})
	}
}

func artworkKey(q requests.ArtworkQuery, connections []store.Connection) string {
	if q.Kind == "track" && q.ServerID != "" && q.RatingKey != "" && q.GUID != "" {
		q.ArtistID = ""
	}
	values := []string{q.Kind, q.ArtistID, q.Artist, q.ReleaseGroupID, q.Album, q.TrackID, q.Track, q.ServerID, q.RatingKey, q.GUID}
	for _, c := range connections {
		if c.Kind == "plex" || c.Kind == "lidarr" {
			values = append(values, c.ID, c.Revision, c.CredentialRevision)
		}
	}
	var key strings.Builder
	for _, value := range values {
		key.WriteString(strconv.Quote(value))
	}
	return key.String()
}

func musicID(value string) string {
	if id, err := uuid.Parse(value); err == nil && id != uuid.Nil {
		return id.String()
	}
	return ""
}

func artworkQuery(r *http.Request) (requests.ArtworkQuery, bool) {
	params := r.URL.Query()
	raw := chi.URLParam(r, "id")
	id := musicID(raw)
	q := requests.ArtworkQuery{Kind: chi.URLParam(r, "kind"), Artist: params.Get("artist"), ArtistID: musicID(params.Get("artistId"))}
	if raw != "unknown" && id == "" {
		return q, false
	}
	switch q.Kind {
	case "artist":
		q.ArtistID, q.Artist = id, params.Get("name")
		return q, q.ArtistID != "" || q.Artist != ""
	case "album":
		q.ReleaseGroupID, q.Album = id, params.Get("name")
		return q, q.ReleaseGroupID != "" || q.Album != "" && q.Artist != ""
	case "track":
		q.TrackID, q.Track = id, params.Get("name")
		q.ServerID, q.RatingKey, q.GUID = params.Get("serverId"), params.Get("ratingKey"), params.Get("guid")
		return q, q.ServerID != "" && q.RatingKey != "" || q.ArtistID != "" && (q.Track != "" || q.TrackID != "")
	}
	return q, false
}

func (o *routerOptions) cover(kind string, artistID, artist, title *string, track *store.Play) *string {
	if o.musicArt == nil {
		return nil
	}
	params := url.Values{}
	for key, value := range map[string]*string{"artistId": artistID, "artist": artist, "name": title} {
		if value != nil && *value != "" {
			params.Set(key, *value)
		}
	}
	id := "unknown"
	if track != nil && track.MusicBrainzID != nil {
		id = cmp.Or(musicID(*track.MusicBrainzID), id)
	}
	switch {
	case track != nil && track.ServerKind == "plex" && track.NativeItemID != nil && track.ServerID != "":
		params.Set("serverId", track.ServerID)
		params.Set("ratingKey", *track.NativeItemID)
		if track.PlexGUID != nil && strings.HasPrefix(*track.PlexGUID, "plex://track/") {
			guid, _, _ := strings.Cut(*track.PlexGUID, "?")
			params.Set("guid", guid)
		}
	case kind == "track" && artistID == nil:
		return nil
	case kind == "album" && (artist == nil || title == nil):
		return nil
	}
	return new(strings.TrimSuffix(o.baseURL, "/") + "/api/music-art/" + kind + "/" + id + "?" + params.Encode())
}
