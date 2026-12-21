// SPDX-License-Identifier: GPL-2.0-or-later

package requests

import (
	"context"

	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
)

type requestRevision struct{}

func pinRequest(ctx context.Context, rt store.Runtime) context.Context {
	return context.WithValue(ctx, requestRevision{}, rt.Revisions[groups.Requests])
}

func currentRequest(ctx context.Context, rt store.Runtime) bool {
	revision, pinned := ctx.Value(requestRevision{}).(int64)
	return !pinned || revision == rt.Revisions[groups.Requests]
}

func (s *Service) beginRequest(ctx context.Context, household bool) (context.Context, error) {
	rt, err := s.db.Runtime(ctx)
	if err != nil {
		return ctx, err
	}
	if !rt.Ready(groups.Requests) || household && !rt.Option(groups.Requests, groups.Household) || !currentRequest(ctx, rt) {
		return ctx, store.ErrPaused
	}
	return pinRequest(ctx, rt), nil
}

func (s *Service) requestConnection(ctx context.Context, id string) (store.Connection, string, error) {
	rt, err := s.db.Runtime(ctx)
	if err != nil {
		return store.Connection{}, "", err
	}
	if !rt.Allows(groups.Requests, id) || !currentRequest(ctx, rt) {
		return store.Connection{}, "", store.ErrPaused
	}
	return s.db.ConnectionWithCredential(ctx, id)
}

func (s *Service) guarded(allowed func(store.Runtime) bool) *Service {
	return New(s.db, s.log, store.Guard(s.db, s.transport, allowed), WithClock(s.clock))
}

func (s *Service) effectiveRules(ctx context.Context) ([]store.RequestRule, error) {
	rt, err := s.db.Runtime(ctx)
	if err != nil || !rt.Option(groups.Requests, groups.Rules) {
		return nil, err
	}
	rules, err := s.db.RequestRules(ctx)
	if !rt.Option(groups.Requests, groups.Tags) {
		for i := range rules {
			rules[i].Tags = nil
		}
	}
	return rules, err
}
