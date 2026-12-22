// SPDX-License-Identifier: GPL-2.0-or-later

package requests

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"sync"

	"github.com/curatebrr/curatebrr/internal/store"
)

func validApprovalScope(kind string, scope store.ApprovalScope) bool {
	switch kind {
	case "movie":
		return !scope.AllSeasons && len(scope.Seasons) == 0
	case "tv":
		if scope.AllSeasons {
			return !slices.ContainsFunc(scope.Seasons, func(n int) bool { return n != 0 })
		}
		return len(scope.Seasons) > 0 && !slices.ContainsFunc(scope.Seasons, func(n int) bool { return n < 0 })
	}
	return false
}

func (s *Service) propose(ctx context.Context, requester, kind string, externalID int64, scope store.ApprovalScope) (store.Approval, error) {
	a := store.Approval{RequesterID: requester, Kind: kind, ExternalID: externalID, Scope: scope}
	if err := s.db.CheckRequestPermission(ctx, requester, kind); err != nil {
		return a, err
	}
	if externalID <= 0 || !validApprovalScope(kind, scope) {
		return a, errors.New("invalid request scope")
	}
	_, d, err := s.previewApproval(ctx, a)
	if err != nil {
		return a, err
	}
	a.Destination = d
	return s.db.CreateApproval(ctx, a)
}

func (input submission) recovers(d destination) bool {
	return input.recoverAdd != nil && input.recoverAdd.ConnectionID == d.ConnectionID && input.recoverAdd.Generation == d.Generation
}

func (s *Service) previewApproval(ctx context.Context, a store.Approval) (submission, store.ApprovalDestination, error) {
	edits := a.Edits
	input := submission{
		ConnectionID: a.Scope.Source, Choice: a.Scope.Choice, Seasons: a.Scope.Seasons, AllSeasons: a.Scope.AllSeasons,
		OverrideConnectionID: edits.OverrideConnectionID, QualityProfileID: edits.QualityProfileID, RootFolderPath: edits.RootFolderPath,
		Tags: edits.Tags, TagGeneration: edits.TagGeneration, TagConnectionID: edits.TagConnectionID,
	}
	if input.OverrideConnectionID != "" {
		input.Choice = ""
	}
	if a.Kind == "movie" {
		input.TMDBID = a.ExternalID
	} else {
		input.TVDBID = a.ExternalID
	}
	var d store.ApprovalDestination
	ctx, err := s.beginRequest(ctx, true)
	if err != nil {
		return input, d, err
	}
	var source store.HouseholdSource
	if a.Scope.Household && input.OverrideConnectionID == "" {
		current, err := s.db.HouseholdSource(ctx, a.Kind)
		if err != nil {
			return input, d, err
		}
		source = current
		input.ConnectionID = source.ConnectionID
	}
	rules, err := s.effectiveRules(ctx)
	if err != nil {
		return input, d, err
	}
	if a.Destination.ConnectionID != "" && !a.Destination.Managed {
		prior, err := s.db.ApprovalAdd(ctx, a)
		if err != nil {
			return input, d, err
		}
		input.recoverAdd = prior
	}
	p, err := s.resolve(ctx, rules, input, true)
	if err != nil {
		return input, d, err
	}
	if p.Problem != "" {
		return input, d, errors.New(p.Problem)
	}
	if p.Token == "" {
		return input, d, errRequestTarget
	}
	current, err := s.effectiveRules(ctx)
	if err != nil {
		return input, d, err
	}
	if !reflect.DeepEqual(current, rules) {
		return input, d, store.ErrApprovalChanged
	}
	d = store.ApprovalDestination{ConnectionID: p.ConnectionID, Generation: p.Generation, RequestTarget: p.RequestTarget, Tags: p.Tags, Reason: p.Reason, Managed: p.Managed && !input.recovers(p.destination)}
	if p.Options != nil {
		d.MinimumAvailability = p.Options.Defaults.Availability()
	}
	if source.ConnectionID != "" {
		live, err := s.db.HouseholdSource(ctx, a.Kind)
		if err != nil || source != live {
			return input, d, store.ErrApprovalChanged
		}
		d.NeedsReview = p.Language == "" && slices.ContainsFunc(rules, func(rule store.RequestRule) bool {
			return rule.Kind == a.Kind && rule.Choice == "" && rule.OriginalLanguage != ""
		})
		if d.NeedsReview {
			d.Reason = "Original language unavailable. " + d.Reason
		}
	}
	d.Token, err = routeToken(p.Token, a.Scope, edits, d.Managed, p.seriesType, source, d.NeedsReview, p.Reason)
	if err != nil {
		return input, d, err
	}
	input.ConnectionID = p.ConnectionID
	input.generation = &p.Generation
	input.QualityProfileID = p.QualityProfileID
	input.RootFolderPath = p.RootFolderPath
	input.minimumAvailability = d.MinimumAvailability
	input.attachOnly = p.Managed
	input.SeriesType = p.seriesType
	for _, tag := range p.Tags {
		input.tagIDs = append(input.tagIDs, tag.ID)
	}
	return input, d, nil
}

func (s *Service) approvalForOwner(ctx context.Context, owner, id string) (store.Approval, error) {
	actor, err := s.db.UserByID(ctx, owner)
	if errors.Is(err, store.ErrUserNotFound) || err == nil && !actor.IsOwner() {
		return store.Approval{}, store.ErrRequestDenied
	}
	if err != nil {
		return store.Approval{}, fmt.Errorf("look up approval owner: %w", err)
	}
	return s.db.Approval(ctx, id)
}

func (s *Service) approvalLock(kind string) *sync.Mutex {
	if kind == "tv" {
		return &s.seriesMu
	}
	return &s.movieMu
}

func (s *Service) reviewApproval(ctx context.Context, owner, id string, revision int64, edits store.ApprovalEdits) (store.Approval, error) {
	a, err := s.approvalForOwner(ctx, owner, id)
	if err != nil {
		return a, err
	}
	lock := s.approvalLock(a.Kind)
	lock.Lock()
	defer lock.Unlock()
	if a.Revision != revision || a.State != "pending" && a.State != "approving" && a.State != "reconfirm" {
		return a, store.ErrApprovalChanged
	}
	a.Edits = edits
	_, d, err := s.previewApproval(ctx, a)
	if err != nil {
		return a, err
	}
	a.Destination = d
	return s.db.ReviewApproval(ctx, owner, a)
}

func (s *Service) approve(ctx context.Context, owner, id string, revision int64, reason string) (store.Approval, error) {
	return s.runApproval(ctx, owner, id, revision, reason, false)
}

func (s *Service) runApproval(ctx context.Context, owner, id string, revision int64, reason string, automatic bool) (result store.Approval, err error) {
	first, err := s.approvalForOwner(ctx, owner, id)
	if err != nil {
		return first, err
	}
	ctx, err = s.beginRequest(ctx, true)
	if err != nil {
		return first, err
	}
	lock := s.approvalLock(first.Kind)
	lock.Lock()
	defer lock.Unlock()
	a, err := s.db.Approval(ctx, id)
	if err != nil || a.State == "approved" {
		return a, err
	}
	if automatic && (a.State != "pending" || a.Revision != 1 || a.Destination.NeedsReview || a.Destination.Token == "") {
		return a, store.ErrApprovalChanged
	}
	replay := a.State == "approving" && revision == a.Revision-1
	if a.State == "declined" || a.State == "superseded" || revision != a.Revision && !replay {
		return a, store.ErrApprovalChanged
	}
	defer func() {
		if err != nil && a.State == "approving" {
			released, releaseErr := s.db.ReleaseUnsentApproval(context.WithoutCancel(ctx), a)
			if releaseErr == nil {
				result = released
			} else {
				err = errors.Join(err, releaseErr)
			}
		}
	}()
	if err := s.db.CheckRequestPermission(ctx, a.RequesterID, a.Kind); err != nil {
		return a, err
	}
	input, d, err := s.previewApproval(ctx, a)
	if err != nil {
		return a, err
	}
	if a.Destination.Token != d.Token {
		if a.State == "pending" || a.State == "reconfirm" {
			a.Destination = d
			a, err = s.db.ReviewApproval(ctx, owner, a)
			if err != nil {
				return a, err
			}
		}
		return a, store.ErrApprovalChanged
	}
	c, key, err := s.requestConnection(ctx, d.ConnectionID)
	if err != nil {
		return a, err
	}
	if c.ArrGeneration != d.Generation {
		return a, store.ErrApprovalChanged
	}
	if a.State == "pending" || a.State == "reconfirm" {
		if automatic {
			a, err = s.db.ClaimAutomaticApproval(ctx, owner, a)
		} else {
			a, err = s.db.ClaimApproval(ctx, owner, a, reason)
		}
		if err != nil {
			return a, err
		}
	}
	writer := &approvedWriter{approval: a}
	if input.attachOnly && !d.Managed {
		writer.recoveredAdd = input.recoverAdd
	}
	op := requestOperation{arrClient{s, c, key}, writer}
	if a.Kind == "movie" {
		record, _, err := op.requestMovie(ctx, a.RequesterID, input)
		if err != nil {
			return a, err
		}
		if record.State != "accepted" {
			return a, errors.New(record.Problem)
		}
		return s.db.FinishMovieApproval(ctx, a, record)
	}
	s.seriesWriteMu.Lock()
	defer s.seriesWriteMu.Unlock()
	record, _, err := op.requestSeries(ctx, a.RequesterID, input)
	if err != nil {
		return a, err
	}
	if record.State != "accepted" {
		return a, errors.New(record.Problem)
	}
	return s.db.FinishSeriesApproval(ctx, a, record)
}

func approvalEffect(kind string, id int64) string {
	return kind + "/" + strconv.FormatInt(id, 10)
}

func (op requestOperation) approval() *approvedWriter {
	w, _ := op.writer.(*approvedWriter)
	return w
}

func (w *approvedWriter) completedEffect(done map[string]bool, kind string, id int64) bool {
	return w != nil && done[w.approval.ID+"/"+approvalEffect(kind, id)]
}

func (op requestOperation) approvalEffects(kind string, ids []int64) []string {
	if op.approval() == nil {
		return nil
	}
	actions := make([]string, 0, len(ids))
	for _, id := range ids {
		actions = append(actions, approvalEffect(kind, id))
	}
	return actions
}

type approvedWriter struct {
	approval     store.Approval
	recoveredAdd *store.ReservedAdd
}

func (w *approvedWriter) write(ctx context.Context, client arrClient, change arrWrite) error {
	a := w.approval
	endpoint, effects := change.endpoint, change.effects
	s := client.Service
	live, d, err := s.previewApproval(ctx, a)
	if err != nil {
		return err
	}
	if d.Token != a.Destination.Token {
		return store.ErrApprovalChanged
	}
	actions := []string{a.ID + endpoint}
	if endpoint == "/api/v3/movie" || endpoint == "/api/v3/series" {
		if live.attachOnly {
			return store.ErrApprovalChanged
		}
		actions[0] = "add"
	} else if len(effects) > 0 {
		actions = make([]string, len(effects))
		for i, effect := range effects {
			actions[i] = a.ID + "/" + effect
		}
	}
	send, err := s.db.ReserveApprovalActions(ctx, a, actions, change.addSeasons)
	if err != nil {
		return err
	}
	if !send {
		if a.Kind == "movie" && endpoint == "/api/v3/command" {
			return nil
		}
		return store.ErrActionUncertain
	}
	err = client.send(ctx, change.request(), change.target)
	unsent := errors.Is(err, store.ErrPaused)
	if err != nil && !rejected(err) && !unsent {
		return err
	}
	return errors.Join(err, s.db.RecordApprovalActions(context.WithoutCancel(ctx), a, actions, unsent || rejected(err)))
}
