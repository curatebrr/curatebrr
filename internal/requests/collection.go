// SPDX-License-Identifier: GPL-2.0-or-later

package requests

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"

	"github.com/curatebrr/curatebrr/internal/auth"
	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
	"github.com/curatebrr/curatebrr/internal/tmdb"
)

type radarrCollection struct {
	ID        int64 `json:"id"`
	TMDBID    int64 `json:"tmdbId"`
	Monitored bool  `json:"monitored"`
}

type collectionPart struct {
	TMDBID    int64  `json:"tmdbId"`
	Title     string `json:"title"`
	Year      int    `json:"year"`
	PosterURL string `json:"posterUrl"`
	Managed   bool   `json:"managed"`
}

func (s *Service) tmdbCollection(w http.ResponseWriter, r *http.Request, id int64) (tmdb.Collection, *tmdb.Client, bool) {
	client := s.videoClient(r.Context())
	if client == nil {
		respond(w, 200, map[string]string{"status": "unavailable", "reason": "TMDB application credential unavailable"})
		return tmdb.Collection{}, nil, false
	}

	collection, err := client.Collection(r.Context(), id)
	if err != nil {
		reason := "TMDB collection unavailable"
		if errors.Is(err, tmdb.ErrNotFound) {
			reason = "No TMDB match for this collection"
		}
		respond(w, 200, map[string]string{"status": "unavailable", "reason": reason})
		return tmdb.Collection{}, nil, false
	}
	return collection, client, true
}

func (s *Service) managedMovies(ctx context.Context, c store.Connection, key string) (map[int64]bool, error) {
	var movies []Movie
	if err := s.exchange(ctx, c, key, "GET", "/api/v3/movie", nil, nil, &movies); err != nil {
		return nil, err
	}
	if movies == nil {
		return nil, errors.New("invalid Radarr movie response")
	}
	managed := make(map[int64]bool, len(movies))
	for _, movie := range movies {
		if movie.TMDBID > 0 {
			managed[movie.TMDBID] = true
		}
	}
	return managed, nil
}

func (s *Service) radarrCollection(ctx context.Context, c store.Connection, key string, id int64) (radarrCollection, error) {
	var collections []radarrCollection
	if err := s.exchange(ctx, c, key, "GET", "/api/v3/collection", url.Values{"tmdbId": {strconv.FormatInt(id, 10)}}, nil, &collections); err != nil {
		return radarrCollection{}, err
	}
	if collections == nil {
		return radarrCollection{}, errors.New("invalid Radarr collection response")
	}
	for _, collection := range collections {
		if collection.TMDBID == id && collection.ID > 0 {
			return collection, nil
		}
	}
	return radarrCollection{}, nil
}

func (s *Service) collectionOptions(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	id, err := strconv.ParseInt(r.URL.Query().Get("id"), 10, 64)
	if err != nil || id <= 0 {
		fail(w, 400, errors.New("choose a TMDB collection id"))
		return
	}
	c, key, ok := s.connection(w, r, r.URL.Query().Get("connectionId"))
	if !ok {
		return
	}
	if c.Kind != "radarr" {
		fail(w, 400, errors.New("choose a Radarr connection for a collection"))
		return
	}
	collection, client, ok := s.tmdbCollection(w, r, id)
	if !ok {
		return
	}
	managed, err := s.managedMovies(r.Context(), c, key)
	if err != nil {
		fail(w, 502, err)
		return
	}
	upstream, err := s.radarrCollection(r.Context(), c, key, id)
	if err != nil {
		fail(w, 502, err)
		return
	}
	images, _ := client.Images(r.Context())
	access := s.responseSources(r.Context(), w, false)
	if !access.Enabled(groups.TMDBAPI) {
		respond(w, 200, map[string]string{"status": "unavailable", "reason": "TMDB collection unavailable"})
		return
	}
	if !access.Enabled(groups.TMDBImages) {
		images = tmdb.Images{}
	}
	parts := make([]collectionPart, 0, len(collection.Parts))
	for _, part := range collection.Parts {
		year := 0
		if len(part.ReleaseDate) >= 4 {
			year, _ = strconv.Atoi(part.ReleaseDate[:4])
		}
		parts = append(parts, collectionPart{TMDBID: part.ID, Title: part.Title, Year: year, PosterURL: tmdb.URL(images.Poster, part.PosterPath), Managed: managed[part.ID]})
	}
	respond(w, 200, map[string]any{"tmdbId": collection.ID, "name": collection.Name, "posterUrl": tmdb.URL(images.Poster, collection.PosterPath), "monitored": upstream.Monitored, "parts": parts})
}

type collectionMonitoring struct {
	TagFailures []int64 `json:"tagFailures,omitempty"`
	TMDBID      int64   `json:"tmdbId"`
	Name        string  `json:"name"`
	Monitoring  string  `json:"monitoring"`
	Problem     string  `json:"problem,omitempty"`
}

func (s *Service) submitCollection(w http.ResponseWriter, r *http.Request, c store.Connection, key string, input submission, collection tmdb.Collection, managed map[int64]bool) {
	if collection.ID == 0 {
		var ok bool
		collection, _, ok = s.tmdbCollection(w, r, input.CollectionID)
		if !ok {
			return
		}
	}
	if !slices.ContainsFunc(collection.Parts, func(p tmdb.Part) bool { return p.ID == input.TMDBID }) {
		fail(w, 400, errors.New("movie does not belong to this TMDB collection"))
		return
	}
	if managed == nil {
		var err error
		managed, err = s.managedMovies(r.Context(), c, key)
		if err != nil {
			fail(w, 502, err)
			return
		}
	}
	owner := auth.CurrentUserID(r.Context())
	targets := []int64{input.TMDBID}
	for _, part := range collection.Parts {
		if !slices.Contains(targets, part.ID) {
			targets = append(targets, part.ID)
		}
	}
	result := collectionMonitoring{TMDBID: collection.ID, Name: collection.Name, Monitoring: "monitored"}
	records := make([]store.MovieRequest, 0, len(targets))
	for _, id := range targets {
		rt, runtimeErr := s.db.Runtime(r.Context())
		if runtimeErr != nil || !currentRequest(r.Context(), rt) || !rt.Allows(groups.Requests, c.ID) {
			fail(w, 409, store.ErrPaused)
			return
		}
		record, err := s.db.MovieRequestForTitle(r.Context(), owner, c.ID, c.ArrGeneration, id)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			fail(w, 500, errors.New("saved movie request unavailable"))
			return
		}
		skip := errors.Is(err, sql.ErrNoRows) && managed[id] && id != input.TMDBID
		if len(input.tagIDs) > 0 && (skip || record.State == "accepted") {
			movie, err := s.managedMovie(r.Context(), c, key, id)
			if err == nil && movie.ID > 0 {
				err = s.appendTags(r.Context(), c, key, movie.ID, movie.Tags, input.tagIDs)
			}
			if err != nil || movie.ID == 0 {
				s.log.Warn().Err(err).Int64("tmdbId", id).Msg("Collection movie tags unavailable")
				result.TagFailures = append(result.TagFailures, id)
			}
		}
		if skip {
			continue
		}
		if record.State != "accepted" {
			partInput := input
			partInput.TMDBID = id
			partInput.attachOnly = managed[id]
			record, _, err = s.requestMovie(r.Context(), c, key, owner, partInput)
			if err != nil {
				fail(w, 500, err)
				return
			}
		}
		records = append(records, record)
	}
	upstream, err := s.radarrCollection(r.Context(), c, key, collection.ID)
	switch {
	case err != nil:
	case upstream.ID > 0:
		err = s.exchange(r.Context(), c, key, "PUT", "/api/v3/collection", nil, map[string]any{
			"collectionIds": []int64{upstream.ID}, "monitored": true, "qualityProfileId": input.QualityProfileID,
			"rootFolderPath": input.RootFolderPath, "minimumAvailability": input.minimumAvailability, "searchOnAdd": true,
		}, nil)
	default:
		managed, err = s.managedMovies(r.Context(), c, key)
		if err == nil {
			if slices.ContainsFunc(collection.Parts, func(part tmdb.Part) bool { return managed[part.ID] }) {
				result.Monitoring = "pending"
			} else {
				err = errors.New("radarr has no record of the collection yet")
			}
		}
	}
	if err != nil {
		result.Monitoring, result.Problem = "failed", err.Error()
	}
	values := make([]movieRecord, 0, len(records))
	rows := make([]store.SavedRequest, len(records))
	for i := range records {
		rows[i] = store.SavedRequest{ID: records[i].ID, Movie: &records[i]}
	}
	catalog := s.submittedCatalog(r.Context(), owner, rows...)
	for _, record := range records {
		value, err := movieRead(record, catalog)
		if err != nil {
			s.log.Error().Err(err).Str("requestId", record.ID).Str("kind", "movie").Msg("Saved request enrichment failed")
		}
		values = append(values, value)
	}
	respond(w, 200, map[string]any{"collection": result, "requests": values})
}
