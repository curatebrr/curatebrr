// SPDX-License-Identifier: GPL-2.0-or-later

package requests

import (
	"errors"
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/curatebrr/curatebrr/internal/auth"
	"github.com/curatebrr/curatebrr/internal/store"
)

func (s *Service) householdSources(w http.ResponseWriter, r *http.Request) {
	sources, err := s.db.HouseholdSources(r.Context())
	if err != nil {
		fail(w, 500, errors.New("could not read household defaults"))
		return
	}
	respond(w, 200, sources)
}

func (s *Service) saveHouseholdSource(w http.ResponseWriter, r *http.Request) {
	var input struct {
		ConnectionID string `json:"connectionId"`
		Generation   *int64 `json:"arrGeneration"`
	}
	if !decode(w, r, &input) {
		return
	}
	if input.Generation == nil {
		fail(w, 400, errors.New("choose the current connection"))
		return
	}
	source := store.HouseholdSource{ConnectionID: input.ConnectionID, Generation: *input.Generation}
	if err := s.db.SaveHouseholdSource(r.Context(), chi.URLParam(r, "kind"), source); err != nil {
		fail(w, 409, errors.New("the lookup server changed. Choose it again"))
		return
	}
	s.householdSources(w, r)
}

type approvalReview struct {
	ID          string                    `json:"id"`
	RequesterID string                    `json:"requesterId"`
	Kind        string                    `json:"kind"`
	Title       string                    `json:"title"`
	Seasons     []int                     `json:"seasons,omitempty"`
	AllSeasons  bool                      `json:"allSeasons"`
	Choice      string                    `json:"choice,omitempty"`
	Edits       store.ApprovalEdits       `json:"edits"`
	Destination store.ApprovalDestination `json:"destination"`
	State       string                    `json:"state"`
	Revision    int64                     `json:"revision"`
	Reason      string                    `json:"reason"`
	Automatic   bool                      `json:"automatic"`
}

func ownerReview(a store.Approval) approvalReview {
	d := a.Destination
	d.Token = ""
	if a.Kind != "movie" {
		d.MinimumAvailability = ""
	}
	return approvalReview{
		ID: a.ID, RequesterID: a.RequesterID, Kind: a.Kind, Title: a.Scope.Title,
		Seasons: a.Scope.Seasons, AllSeasons: a.Scope.AllSeasons, Choice: a.Scope.Choice,
		Edits: a.Edits, Destination: d, State: a.State, Revision: a.Revision,
		Reason: a.Reason, Automatic: a.Automatic,
	}
}

func (s *Service) approvalQueue(w http.ResponseWriter, r *http.Request) {
	items, err := s.db.Approvals(r.Context(), "")
	if err != nil {
		fail(w, 500, errors.New("could not read approvals"))
		return
	}
	queue := make([]approvalReview, 0, len(items))
	for _, a := range items {
		queue = append(queue, ownerReview(a))
	}
	respond(w, 200, queue)
}

func (s *Service) decision(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Revision int64                `json:"revision"`
		Reason   string               `json:"reason"`
		Edits    *store.ApprovalEdits `json:"edits"`
	}
	if !decode(w, r, &input) {
		return
	}
	ctx := r.Context()
	owner := auth.CurrentUserID(ctx)
	id, action := chi.URLParam(r, "id"), chi.URLParam(r, "action")
	if input.Revision <= 0 || (action == "review") != (input.Edits != nil) {
		fail(w, 400, errors.New("review the request before making a decision"))
		return
	}
	var a store.Approval
	var err error
	defer s.db.NotifyUI()
	switch action {
	case "review":
		a, err = s.reviewApproval(ctx, owner, id, input.Revision, *input.Edits)
	case "approve":
		a, err = s.approve(ctx, owner, id, input.Revision, input.Reason)
	case "decline":
		a, err = s.db.DeclineApproval(ctx, owner, store.Approval{ID: id, Revision: input.Revision}, input.Reason)
	default:
		http.NotFound(w, r)
		return
	}
	switch {
	case errors.Is(err, store.ErrRequestDenied):
		fail(w, 403, store.ErrRequestDenied)
	case errors.Is(err, store.ErrApprovalChanged):
		fail(w, 409, errors.New("the request or destination changed. Review it again. For a sent add, restore the original profile, folder and availability"))
	case err != nil:
		fail(w, 409, errors.New("could not confirm the request. Check the connection, permissions and tags. An earlier action may still need confirmation"))
	default:
		respond(w, 200, ownerReview(a))
	}
}
