// SPDX-License-Identifier: GPL-2.0-or-later

package requests

import (
	"errors"
	"math"
	"net/http"
	"strconv"
	"sync"

	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/tmdb"
)

type collectionRef struct {
	TMDBID int64  `json:"tmdbId"`
	Name   string `json:"name"`
}

type titleDetails struct {
	Collection    *collectionRef `json:"collection,omitzero"`
	Status        string         `json:"status"`
	TMDBID        int64          `json:"tmdbId"`
	IMDBID        string         `json:"imdbId,omitempty"`
	Title         string         `json:"title"`
	Year          int            `json:"year,omitempty"`
	Overview      string         `json:"overview,omitempty"`
	Tagline       string         `json:"tagline,omitempty"`
	Runtime       int            `json:"runtime,omitempty"`
	Genres        []string       `json:"genres"`
	Score         int            `json:"score,omitempty"`
	ReleaseStatus string         `json:"releaseStatus,omitempty"`
	ReleaseDate   string         `json:"releaseDate,omitempty"`
	Seasons       int            `json:"seasons,omitempty"`
	PosterURL     string         `json:"posterUrl,omitempty"`
	BackdropURL   string         `json:"backdropUrl,omitempty"`
}

func (s *Service) titleDetails(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	kind := r.URL.Query().Get("kind")
	id, err := strconv.ParseInt(r.URL.Query().Get("id"), 10, 64)
	if (kind != "movie" && kind != "tv") || err != nil || id <= 0 {
		fail(w, http.StatusBadRequest, errors.New("choose a movie TMDB id or a TV TVDB id"))
		return
	}
	unavailable := func(reason string) {
		respond(w, http.StatusOK, map[string]string{"status": "unavailable", "reason": reason})
	}
	ctx := r.Context()
	client := s.videoClient(ctx)
	if client == nil {
		unavailable("TMDB application credential unavailable")
		return
	}

	var images tmdb.Images
	var imageErr error
	var wg sync.WaitGroup
	wg.Go(func() { images, imageErr = client.Images(ctx) })
	var details tmdb.Details
	if kind == "movie" {
		details, err = client.Movie(ctx, id)
	} else {
		details, err = client.SeriesByTVDB(ctx, id)
	}
	wg.Wait()
	access := s.responseSources(ctx, w, false)
	if !access.Enabled(groups.TMDBAPI) {
		unavailable("TMDB details unavailable")
		return
	}
	if errors.Is(err, tmdb.ErrNotFound) {
		unavailable("No TMDB match for this title")
		return
	}
	if err != nil {
		unavailable("TMDB details unavailable")
		return
	}
	result := titleDetails{
		Status: "available", TMDBID: details.ID, IMDBID: details.IMDBID, Title: details.Title, Overview: details.Overview,
		Tagline: details.Tagline, Runtime: details.Runtime, Genres: details.Genres, Score: int(math.Round(details.Score * 10)),
		ReleaseStatus: details.Status, ReleaseDate: details.Date, Seasons: details.Seasons,
	}
	if details.Collection != nil {
		result.Collection = &collectionRef{TMDBID: details.Collection.ID, Name: details.Collection.Name}
	}
	if len(details.Date) >= 4 {
		result.Year, _ = strconv.Atoi(details.Date[:4])
	}
	if imageErr == nil && access.Enabled(groups.TMDBImages) {
		result.PosterURL = tmdb.URL(images.Poster, details.PosterPath)
		result.BackdropURL = tmdb.URL(images.Backdrop, details.BackdropPath)
	}
	respond(w, http.StatusOK, result)
}
