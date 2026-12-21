// SPDX-License-Identifier: GPL-2.0-or-later

package requests

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/curatebrr/curatebrr/internal/auth"
	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
	"github.com/curatebrr/curatebrr/internal/tmdb"
)

type householdTitle struct {
	Kind         string   `json:"kind"`
	TitleID      int64    `json:"titleId"`
	Title        string   `json:"title"`
	Year         int      `json:"year,omitempty"`
	Seasons      []int    `json:"seasons,omitempty"`
	PastRequests []string `json:"pastRequests,omitempty"`
	Poster       string   `json:"poster,omitempty"`
}

var errCatalogUnavailable = errors.New("title lookup is unavailable. Ask the owner to check request settings")

func (s *Service) householdLookup(ctx context.Context, kind, term string) ([]householdTitle, store.HouseholdSource, error) {
	ctx, err := s.beginRequest(ctx, true)
	if err != nil {
		return nil, store.HouseholdSource{}, err
	}
	source, err := s.db.HouseholdSource(ctx, kind)
	if err != nil {
		return nil, source, err
	}
	c, key, err := s.requestConnection(ctx, source.ConnectionID)
	if err != nil || c.Kind != arrKind(kind) || c.ArrGeneration != source.Generation {
		return nil, source, errCatalogUnavailable
	}
	titles := []householdTitle{}
	query := url.Values{"term": {term}}
	if kind == "movie" {
		var results []Movie
		if err := s.exchange(ctx, c, key, "GET", "/api/v3/movie/lookup", query, nil, &results); err != nil {
			return nil, source, err
		}
		for _, m := range results {
			if m.TMDBID > 0 && m.Title != "" {
				titles = append(titles, householdTitle{Kind: kind, TitleID: m.TMDBID, Title: m.Title, Year: m.Year})
			}
		}
	} else {
		var results []Series
		if err := s.exchange(ctx, c, key, "GET", "/api/v3/series/lookup", query, nil, &results); err != nil {
			return nil, source, err
		}
		for _, tv := range results {
			if tv.TVDBID <= 0 || tv.Title == "" {
				continue
			}
			title := householdTitle{Kind: kind, TitleID: tv.TVDBID, Title: tv.Title, Year: tv.Year}
			for _, season := range tv.Seasons {
				if season.Number >= 0 {
					title.Seasons = append(title.Seasons, season.Number)
				}
			}
			titles = append(titles, title)
		}
	}
	return titles, source, nil
}

func (s *Service) householdTitle(ctx context.Context, kind string, id int64) (householdTitle, store.HouseholdSource, error) {
	prefix := "tmdb:"
	if kind == "tv" {
		prefix = "tvdb:"
	}
	titles, source, err := s.householdLookup(ctx, kind, prefix+strconv.FormatInt(id, 10))
	if err == nil {
		for _, title := range titles {
			if title.TitleID == id {
				return title, source, nil
			}
		}
	}
	return householdTitle{}, source, errCatalogUnavailable
}

func (s *Service) householdDiscover(ctx context.Context, kind string) ([]householdTitle, error) {
	rt, err := s.db.Runtime(ctx)
	if err != nil || !rt.Option(groups.Requests, groups.Household) || rt.Chosen && !rt.Resolution.VideoDiscovery {
		return nil, errCatalogUnavailable
	}
	if rt.Chosen {
		if _, err := s.db.HouseholdSource(ctx, kind); err != nil {
			return nil, errCatalogUnavailable
		}
	}
	client := s.videoClient(ctx)
	if client == nil {
		return nil, errCatalogUnavailable
	}

	cards, err := client.Row(ctx, kind, "trending", "1")
	if err != nil {
		return nil, err
	}
	images, imageErr := client.Images(ctx)
	titles := []householdTitle{}
	if kind == "tv" {
		var row discoveryRow
		mapTVDB(ctx, client, cards, &row)
		for _, card := range row.Cards {
			if card.TVDBID > 0 {
				titles = append(titles, householdTitle{Kind: kind, TitleID: card.TVDBID, Title: card.Title, Poster: posterURL(images, imageErr, cards, card.TMDBID)})
			}
		}
	} else {
		for _, card := range cards {
			if card.ID > 0 {
				titles = append(titles, householdTitle{Kind: kind, TitleID: card.ID, Title: card.Title, Poster: tmdb.URL(images.Poster, card.PosterPath)})
			}
		}
	}
	return titles, nil
}

func (s *Service) titleHistory(ctx context.Context, requester string, title *householdTitle) error {
	rows, err := s.db.Approvals(ctx, requester)
	if err != nil {
		return err
	}
	var current *store.ApprovalDestination
	for _, row := range rows {
		if row.RequesterID != requester || row.Kind != title.Kind || row.ExternalID != title.TitleID {
			continue
		}
		if current == nil {
			candidate := store.Approval{RequesterID: requester, Kind: title.Kind, ExternalID: title.TitleID, Scope: store.ApprovalScope{Household: true, AllSeasons: title.Kind == "tv"}}
			_, d, err := s.previewApproval(ctx, candidate)
			if err != nil {
				d = store.ApprovalDestination{NeedsReview: true}
			}
			current = &d
		}
		applies, err := s.db.ApprovalApplies(ctx, row, *current)
		if err != nil {
			return err
		}
		if !applies {
			title.PastRequests = append(title.PastRequests, row.ID)
		}
	}
	return nil
}

func (s *Service) householdCatalog(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	q := r.URL.Query()
	kind := q.Get("kind")
	requester := auth.CurrentUserID(ctx)
	if err := s.db.CheckRequestPermission(ctx, requester, kind); err != nil {
		fail(w, 403, store.ErrRequestDenied)
		return
	}
	var result any
	var discovery []householdTitle
	var err error
	switch {
	case strings.HasSuffix(r.URL.Path, "/search"):
		term := strings.TrimSpace(q.Get("term"))
		if term == "" || len(q) != 2 {
			fail(w, 400, errors.New("enter a title"))
			return
		}
		result, _, err = s.householdLookup(ctx, kind, term)
	case strings.HasSuffix(r.URL.Path, "/title"):
		id, parseErr := strconv.ParseInt(q.Get("titleId"), 10, 64)
		if id <= 0 || parseErr != nil || len(q) != 2 {
			fail(w, 400, errors.New("choose a title"))
			return
		}
		var title householdTitle
		title, _, err = s.householdTitle(ctx, kind, id)
		if err == nil {
			err = s.titleHistory(ctx, requester, &title)
		}
		result = title
	default:
		if len(q) != 1 {
			fail(w, 400, errors.New("choose movies or TV"))
			return
		}
		discovery, err = s.householdDiscover(ctx, kind)
		result = discovery
	}
	access := s.responseSources(ctx, w, true)
	if discovery != nil && !access.Enabled(groups.TMDBAPI) {
		err = errCatalogUnavailable
	}
	for i := range discovery {
		discovery[i].Poster = access.Poster(discovery[i].Poster)
	}
	if err != nil {
		fail(w, 503, errCatalogUnavailable)
		return
	}
	if err := s.db.CheckRequestPermission(ctx, requester, kind); err != nil {
		fail(w, 403, store.ErrRequestDenied)
		return
	}
	respond(w, 200, result)
}
