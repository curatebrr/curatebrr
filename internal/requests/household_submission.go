// SPDX-License-Identifier: GPL-2.0-or-later

package requests

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"

	"github.com/curatebrr/curatebrr/internal/store"
)

type householdInput struct {
	SubmissionID string `json:"submissionId"`
	Kind         string `json:"kind"`
	TitleID      int64  `json:"titleId"`
	AllSeasons   bool   `json:"allSeasons"`
	Seasons      []int  `json:"seasons"`
}

var errHouseholdInput = errors.New("choose a movie or TV series and a valid request scope")

func (s *Service) requestHousehold(ctx context.Context, requester string, input householdInput) (store.Approval, error) {
	started := s.db.RequestTime()
	var a store.Approval
	account, err := s.db.Requester(ctx, requester)
	if err != nil || !account.Enabled || s.db.CheckRequestPermission(ctx, requester, input.Kind) != nil {
		return a, store.ErrRequestDenied
	}
	input.Seasons = slices.Clone(input.Seasons)
	slices.Sort(input.Seasons)
	input.Seasons = slices.Compact(input.Seasons)
	scope := store.ApprovalScope{Household: true, PermissionRevision: account.PermissionRevision, AllSeasons: input.AllSeasons, Seasons: input.Seasons}
	if strings.TrimSpace(input.SubmissionID) == "" || input.TitleID <= 0 || !validApprovalScope(input.Kind, scope) {
		return a, errHouseholdInput
	}
	a = store.Approval{RequesterID: requester, SubmissionID: input.SubmissionID, Kind: input.Kind, ExternalID: input.TitleID, Scope: scope, CreatedAt: started}
	prior, err := s.db.ReplayHousehold(ctx, a)
	if errors.Is(err, store.ErrSubmissionConflict) {
		return store.Approval{}, errHouseholdInput
	}
	if err != nil || prior.ID != "" {
		return prior, err
	}
	ctx, err = s.beginRequest(ctx, true)
	if err != nil {
		return a, err
	}
	rules, err := s.effectiveRules(ctx)
	if err != nil {
		return a, err
	}
	title, source, err := s.householdTitle(ctx, input.Kind, input.TitleID)
	if err != nil {
		return a, err
	}
	for _, n := range scope.Seasons {
		if !slices.Contains(title.Seasons, n) {
			return a, errHouseholdInput
		}
	}
	a.Scope.Title = title.Title
	a.Scope.Source = source.ConnectionID
	_, d, previewErr := s.previewApproval(ctx, a)
	current, rulesErr := s.effectiveRules(ctx)
	live, sourceErr := s.db.HouseholdSource(ctx, a.Kind)
	if previewErr != nil || rulesErr != nil || !reflect.DeepEqual(rules, current) || sourceErr != nil || live != source {
		d = store.ApprovalDestination{Reason: "Review the request rules and destination before approving.", NeedsReview: true}
	}
	if _, err := s.beginRequest(ctx, true); err != nil {
		return a, err
	}
	a.Destination = d
	created, fresh, err := s.db.SubmitHousehold(ctx, a)
	if errors.Is(err, store.ErrSubmissionConflict) {
		return store.Approval{}, errHouseholdInput
	}
	if err != nil || !fresh {
		return created, err
	}
	defer s.db.NotifyUI()
	if created.Destination.NeedsReview {
		return created, nil
	}
	owner, err := s.db.AutomaticApprover(ctx, created)
	if err != nil || owner == "" {
		return created, nil
	}
	result, err := s.runApproval(ctx, owner, created.ID, created.Revision, "", true)
	if err != nil {
		return s.db.Approval(ctx, created.ID)
	}
	return result, nil
}
