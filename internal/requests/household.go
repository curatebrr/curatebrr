// SPDX-License-Identifier: GPL-2.0-or-later

package requests

import (
	"errors"
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/curatebrr/curatebrr/internal/auth"
	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
)

// HouseholdRoutes serves only a requester's catalog and private decisions.
func (s *Service) HouseholdRoutes() chi.Router {
	r := chi.NewRouter()
	r.Get("/screens", s.householdScreens)
	r.Get("/search", s.householdCatalog)
	r.Get("/title", s.householdCatalog)
	r.Get("/discover", s.householdCatalog)
	r.Get("/requests", s.householdHistory)
	r.Post("/requests", s.submitHousehold)
	return r
}

type householdScreens struct {
	Paused    bool `json:"paused"`
	Discover  bool `json:"discover"`
	Movies    bool `json:"movies"`
	TV        bool `json:"tv"`
	Downloads bool `json:"downloads"`
}

func (s *Service) householdScreens(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	account, err := s.db.Requester(ctx, auth.CurrentUserID(ctx))
	if err != nil || !account.Enabled {
		fail(w, 403, store.ErrRequestDenied)
		return
	}
	rt, err := s.db.Runtime(ctx)
	if err != nil {
		fail(w, 503, errCatalogUnavailable)
		return
	}
	screens := householdScreens{Paused: !rt.Option(groups.Requests, groups.Household)}
	if !screens.Paused {
		for kind, allowed := range map[string]bool{"movie": account.Movies, "tv": account.TV} {
			if !allowed {
				continue
			}
			if _, err := s.db.HouseholdSource(ctx, kind); errors.Is(err, store.ErrRuleDestinationChanged) {
				continue
			} else if err != nil {
				fail(w, 503, errCatalogUnavailable)
				return
			}
			if kind == "movie" {
				screens.Movies = true
			} else {
				screens.TV = true
			}
		}
		screens.Discover = (screens.Movies || screens.TV) && rt.Resolution.VideoDiscovery
		screens.Downloads = rt.Option(groups.Requests, groups.Availability) && (account.Movies || account.TV)
	}
	if value := rt.OutsideSources().BrowserSources(true); value != "" {
		w.Header().Set("Curatebrr-Sources", value)
	}
	respond(w, 200, screens)
}

type householdRequest struct {
	ID         string `json:"id"`
	Kind       string `json:"kind"`
	TitleID    int64  `json:"titleId"`
	Title      string `json:"title"`
	Status     string `json:"status"`
	AllSeasons bool   `json:"allSeasons,omitempty"`
	Seasons    []int  `json:"seasons,omitempty"`
}

func (s *Service) householdResponse(w http.ResponseWriter, r *http.Request, approvals []store.Approval) {
	ctx := r.Context()
	id := auth.CurrentUserID(ctx)
	statuses, err := s.householdStatuses(ctx, id, approvals)
	account, accountErr := s.db.Requester(ctx, id)
	if accountErr != nil || !account.Enabled {
		fail(w, 403, store.ErrRequestDenied)
		return
	}
	if err != nil {
		fail(w, 503, errors.New("request status is unavailable"))
		return
	}
	result := make([]householdRequest, 0, len(approvals))
	for _, a := range approvals {
		if (a.Kind == "movie" && !account.Movies) || (a.Kind == "tv" && !account.TV) {
			continue
		}
		if status, ok := statuses[a.ID]; ok && a.RequesterID == id {
			result = append(result, householdRequest{ID: a.ID, Kind: a.Kind, TitleID: a.ExternalID, Title: a.Scope.Title, Status: status, AllSeasons: a.Scope.AllSeasons, Seasons: a.Scope.Seasons})
		}
	}
	respond(w, 200, result)
}

func (s *Service) householdHistory(w http.ResponseWriter, r *http.Request) {
	if r.URL.RawQuery != "" {
		fail(w, 400, errHouseholdInput)
		return
	}
	items, err := s.db.Approvals(r.Context(), auth.CurrentUserID(r.Context()))
	if err != nil {
		fail(w, 503, errors.New("request history is unavailable"))
		return
	}
	s.householdResponse(w, r, items)
}

func (s *Service) submitHousehold(w http.ResponseWriter, r *http.Request) {
	var input householdInput
	if !decode(w, r, &input) {
		return
	}
	if r.URL.RawQuery != "" {
		fail(w, 400, errHouseholdInput)
		return
	}
	ctx := r.Context()
	a, err := s.requestHousehold(ctx, auth.CurrentUserID(ctx), input)
	switch {
	case errors.Is(err, store.ErrRequestDenied):
		fail(w, 403, store.ErrRequestDenied)
	case errors.Is(err, errHouseholdInput):
		fail(w, 400, errHouseholdInput)
	case err != nil:
		fail(w, 503, errCatalogUnavailable)
	default:
		s.householdResponse(w, r, []store.Approval{a})
	}
}
