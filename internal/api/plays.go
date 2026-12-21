// SPDX-License-Identifier: GPL-2.0-or-later

package api

import (
	"context"
	"encoding/base64"
	"encoding/json/v2"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	_ "time/tzdata" // History groups days in the browser's zone, even in a minimal container.
	"unicode/utf8"

	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/requests"
	"github.com/curatebrr/curatebrr/internal/store"
	"github.com/curatebrr/curatebrr/internal/watch"
)

// Artists names the Lidarr artists that track plays carry only by name.
// A nil Artists leaves every track unlinked and refuses an artist filter.
type Artists interface {
	ArtistTracks(ctx context.Context, mbid string) (requests.ArtistTracks, error)
	ArtistIDs(ctx context.Context) (map[string]string, error)
}

// WithPlays mounts retained plays behind the shared API authentication check.
func WithPlays(db *store.Store, artists Artists) Option {
	return func(options *routerOptions) { options.plays = playsHandler(db, artists, options) }
}

type historyPlay struct {
	store.Play `json:",inline"`
	ArtistID   *string `json:"artistId"`
	PosterURL  *string `json:"posterUrl"`
}

// Posters finds the arr posters saved for "tmdb:N" and "tvdb:N" title identities.
type Posters interface {
	OutsideSources(context.Context) (groups.SourceAccess, error)
	TitlePosters(ctx context.Context, identities []string) (map[string]string, error)
}

// posterIdentity is the arr identity a movie or episode's poster is stored under, or "".
func posterIdentity(mediaType *string, tmdbID, tvdbID *int64) string {
	switch {
	case mediaType == nil:
		return ""
	case *mediaType == "movie" && tmdbID != nil:
		return "tmdb:" + strconv.FormatInt(*tmdbID, 10)
	case *mediaType == "episode" && tvdbID != nil:
		return "tvdb:" + strconv.FormatInt(*tvdbID, 10)
	}
	return ""
}

// postersFor reads the stored posters for the given identities in one query.
func postersFor(ctx context.Context, w http.ResponseWriter, posters Posters, identities []string) (map[string]string, error) {
	wanted := make([]string, 0, len(identities))
	seen := make(map[string]bool, len(identities))
	for _, identity := range identities {
		if identity != "" && !seen[identity] {
			seen[identity] = true
			wanted = append(wanted, identity)
		}
	}
	found, err := posters.TitlePosters(ctx, wanted)
	if err != nil {
		return found, err
	}
	access, err := posters.OutsideSources(ctx)
	if err != nil {
		return nil, err
	}
	if sources := access.BrowserSources(false); sources != "" {
		w.Header().Set("Curatebrr-Sources", sources)
	}
	for id, raw := range found {
		if access.Poster(raw) == "" {
			delete(found, id)
		}
	}
	return found, nil
}

// posterURL is the poster stored for an identity, or nil.
func posterURL(found map[string]string, identity string) *string {
	if poster, ok := found[identity]; ok {
		return &poster
	}
	return nil
}

// artistID finds the Lidarr artist a track or album names.
func artistID(ctx context.Context, artists Artists, lookup *map[string]string, mediaType, artist *string) *string {
	if artists == nil || mediaType == nil || (*mediaType != "track" && *mediaType != "album") || artist == nil {
		return nil
	}
	if *lookup == nil {
		ids, err := artists.ArtistIDs(ctx)
		if err != nil || ids == nil {
			ids = map[string]string{}
		}
		*lookup = ids
	}
	if id, ok := (*lookup)[strings.ToLower(*artist)]; ok {
		return &id
	}
	return nil
}

// artistName resolves an artist filter from the shared Lidarr names before asking Lidarr.
func artistName(ctx context.Context, artists Artists, mbid string) (string, error) {
	if artists == nil {
		return "", requests.ErrArtistNotFound
	}
	if ids, err := artists.ArtistIDs(ctx); err == nil {
		for name, id := range ids {
			if strings.EqualFold(id, mbid) {
				return name, nil
			}
		}
	}
	artist, err := artists.ArtistTracks(ctx, mbid)
	return artist.Name, err
}

func playsHandler(db *store.Store, artists Artists, options *routerOptions) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		query := r.URL.Query()
		limit := 50
		if value := query.Get("limit"); value != "" {
			n, err := strconv.Atoi(value)
			if err != nil || n < 1 {
				http.Error(w, `{"error":"Invalid limit"}`, http.StatusBadRequest)
				return
			}
			limit = min(n, 500)
		}
		filter, location, problem := playFilter(query)
		if problem != "" {
			w.WriteHeader(http.StatusBadRequest)
			_ = json.MarshalWrite(w, map[string]string{"error": problem})
			return
		}
		if filter.Title != nil && filter.Title.Kind == "artist" {
			name, err := artistName(r.Context(), artists, filter.Title.Artist)
			if errors.Is(err, requests.ErrArtistNotFound) {
				http.Error(w, `{"error":"Artist not found in Lidarr"}`, http.StatusNotFound)
				return
			}
			if err != nil {
				http.Error(w, `{"error":"Lidarr did not return the artist"}`, http.StatusBadGateway)
				return
			}
			filter.Title.Artist = name
		}
		if err := db.ResolveSearch(r.Context(), &filter); err != nil {
			http.Error(w, `{"error":"Plays unavailable"}`, http.StatusInternalServerError)
			return
		}
		var before *store.PlayBefore
		if value := query.Get("before"); value != "" {
			data, err := base64.RawURLEncoding.DecodeString(value)
			before = &store.PlayBefore{}
			if err != nil || json.Unmarshal(data, before) != nil || before.ID <= 0 {
				http.Error(w, `{"error":"Invalid before cursor"}`, http.StatusBadRequest)
				return
			}
			at, err := time.Parse(time.RFC3339Nano, before.EndedAt)
			if err != nil {
				http.Error(w, `{"error":"Invalid before cursor"}`, http.StatusBadRequest)
				return
			}
			before.EndedAt = at.UTC().Format(store.WatchTimeFormat)
		}
		plays, err := db.FilteredPlays(r.Context(), filter, limit+1, before)
		if err != nil {
			http.Error(w, `{"error":"Plays unavailable"}`, http.StatusInternalServerError)
			return
		}
		var next *string
		if len(plays) > limit {
			plays = plays[:limit]
			last := plays[len(plays)-1]
			data, err := json.Marshal(store.PlayBefore{EndedAt: last.EndedAt, ID: last.ID})
			if err != nil {
				http.Error(w, `{"error":"Cursor unavailable"}`, http.StatusInternalServerError)
				return
			}
			next = new(base64.RawURLEncoding.EncodeToString(data))
		}
		var total, short *int
		if before == nil {
			count, shortCount, err := db.PlayCount(r.Context(), filter)
			if err != nil {
				http.Error(w, `{"error":"Plays unavailable"}`, http.StatusInternalServerError)
				return
			}
			total, short = &count, &shortCount
		}
		days := []store.PlayDay{}
		if len(plays) > 0 {
			last, errLast := time.Parse(time.RFC3339Nano, plays[0].EndedAt)
			first, errFirst := time.Parse(time.RFC3339Nano, plays[len(plays)-1].EndedAt)
			if errLast == nil && errFirst == nil {
				days, err = db.PlayDays(r.Context(), filter, location, first, last)
				if err != nil {
					http.Error(w, `{"error":"Plays unavailable"}`, http.StatusInternalServerError)
					return
				}
			}
		}
		identities := make([]string, len(plays))
		for i, play := range plays {
			identities[i] = posterIdentity(play.MediaType, play.TMDBID, play.TVDBID)
		}
		posters, err := postersFor(r.Context(), w, db, identities)
		if err != nil {
			http.Error(w, `{"error":"Plays unavailable"}`, http.StatusInternalServerError)
			return
		}
		items := make([]historyPlay, len(plays))
		var ids map[string]string
		for i, play := range plays {
			items[i] = historyPlay{Play: play, ArtistID: artistID(r.Context(), artists, &ids, play.MediaType, play.SeriesTitle), PosterURL: posterURL(posters, identities[i])}
			if play.MediaType != nil && *play.MediaType == "track" {
				items[i].PosterURL = options.cover("track", items[i].ArtistID, play.SeriesTitle, play.Title, &play)
			}
		}
		_ = json.MarshalWrite(w, struct {
			Items      []historyPlay   `json:"items"`
			NextCursor *string         `json:"nextCursor"`
			Total      *int            `json:"total"`
			ShortPlays *int            `json:"shortPlays"`
			Days       []store.PlayDay `json:"days"`
		}{Items: items, NextCursor: next, Total: total, ShortPlays: short, Days: days})
	})
}

// viewerOrPerson parses the viewer or person a filter names; a non-empty problem is the client's error.
func viewerOrPerson(query url.Values) (viewer, person int64, problem string) {
	for _, choice := range []struct {
		name   string
		target *int64
	}{{"viewer", &viewer}, {"person", &person}} {
		if value := query.Get(choice.name); value != "" {
			id, err := strconv.ParseInt(value, 10, 64)
			if err != nil || id < 1 {
				return 0, 0, "Invalid " + choice.name
			}
			*choice.target = id
		}
	}
	if viewer != 0 && person != 0 {
		return 0, 0, "Choose a viewer or a person, not both"
	}
	return viewer, person, ""
}

var (
	playServers    = []string{"plex", "silo", "jellyfin", "emby"}
	playMediaTypes = []string{"movie", "episode", "track", "other"}
)

// playFilter parses the History filters; a non-empty problem is the client's error.
func playFilter(query url.Values) (store.PlayFilter, *time.Location, string) {
	filter := store.PlayFilter{ShowShort: query.Get("short") == "show"}
	var problem string
	if filter.ViewerID, filter.PersonID, problem = viewerOrPerson(query); problem != "" {
		return filter, nil, problem
	}
	if value := query.Get("server"); value != "" {
		if !slices.Contains(playServers, value) {
			return filter, nil, "Invalid server; use plex, silo, jellyfin or emby"
		}
		filter.ServerKind = value
	}
	if value := query.Get("type"); value != "" {
		if !slices.Contains(playMediaTypes, value) {
			return filter, nil, "Invalid type; use movie, episode, track or other"
		}
		filter.MediaType = value
	}
	for _, bound := range []struct {
		name   string
		target *string
	}{{"from", &filter.EndedFrom}, {"to", &filter.EndedTo}} {
		if value := query.Get(bound.name); value != "" {
			at, err := time.Parse(time.RFC3339Nano, value)
			if err != nil {
				return filter, nil, "Invalid " + bound.name + "; use an RFC 3339 time"
			}
			*bound.target = at.UTC().Format(store.WatchTimeFormat)
		}
	}
	if value := query.Get("title"); value != "" {
		kind, id, _ := strings.Cut(value, ":")
		n, err := strconv.ParseInt(id, 10, 64)
		switch {
		case kind == "artist" && id != "" && len(id) <= 64:
			// The handler resolves the MusicBrainz ID to the artist name tracks carry.
			filter.Title = &store.PlayTitle{Kind: kind, Artist: id}
		case (kind != "movie" && kind != "series") || err != nil || n < 1:
			return filter, nil, "Invalid title; use movie:<tmdbId>, series:<tvdbId> or artist:<MusicBrainz ID>"
		default:
			filter.Title = &store.PlayTitle{Kind: kind, ID: n}
		}
	}
	filter.Search = strings.TrimSpace(query.Get("q"))
	if utf8.RuneCountInString(filter.Search) > 200 {
		return filter, nil, "Search is longer than 200 characters"
	}
	location := time.UTC
	if value := query.Get("tz"); value != "" {
		loaded, err := time.LoadLocation(value)
		if err != nil || value == "Local" {
			return filter, nil, "Invalid tz; use an IANA time zone"
		}
		location = loaded
	}
	return filter, location, ""
}

// WithViewers lists stored viewers for choosing plays by viewer.
func WithViewers(db *store.Store) Option {
	return func(options *routerOptions) {
		options.viewers = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Cache-Control", "no-store")
			viewers, err := db.WatchViewers(r.Context())
			if err != nil {
				http.Error(w, `{"error":"Viewers unavailable"}`, http.StatusInternalServerError)
				return
			}
			_ = json.MarshalWrite(w, struct {
				Items []store.WatchViewer `json:"items"`
			}{viewers})
		})
	}
}

// StreamSource lists what plays on every media server now.
type StreamSource interface {
	Streams(context.Context) (watch.StreamList, error)
}

type linkedStream struct {
	watch.Stream `json:",inline"`
	ArtistID     *string `json:"artistId"`
	PosterURL    *string `json:"posterUrl"`
}

// WithStreams mounts the live stream list behind the shared API authentication check.
func WithStreams(source StreamSource, artists Artists, posters Posters) Option {
	return func(options *routerOptions) {
		options.streams = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Cache-Control", "no-store")
			list, err := source.Streams(r.Context())
			if err != nil {
				http.Error(w, `{"error":"Streams unavailable"}`, http.StatusInternalServerError)
				return
			}
			identities := make([]string, len(list.Items))
			for i, stream := range list.Items {
				identities[i] = posterIdentity(stream.MediaType, stream.TMDBID, stream.TVDBID)
			}
			found, err := postersFor(r.Context(), w, posters, identities)
			if err != nil {
				http.Error(w, `{"error":"Streams unavailable"}`, http.StatusInternalServerError)
				return
			}
			items := make([]linkedStream, len(list.Items))
			var ids map[string]string
			for i, stream := range list.Items {
				items[i] = linkedStream{Stream: stream, ArtistID: artistID(r.Context(), artists, &ids, stream.MediaType, stream.SeriesTitle), PosterURL: posterURL(found, identities[i])}
				if stream.MediaType != nil && *stream.MediaType == "track" {
					items[i].PosterURL = options.cover("track", items[i].ArtistID, stream.SeriesTitle, stream.Title, stream.ArtworkTrack)
				}
			}
			_ = json.MarshalWrite(w, struct {
				Items   []linkedStream       `json:"items"`
				Servers []watch.StreamServer `json:"servers"`
				Count   *int                 `json:"count"`
			}{items, list.Servers, list.Count})
		})
	}
}
