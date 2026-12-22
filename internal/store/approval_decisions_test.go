// SPDX-License-Identifier: GPL-2.0-or-later

package store

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/groups"
)

func pendingSeriesApproval(t *testing.T) (*Store, Approval) {
	t.Helper()
	ctx := t.Context()
	s, err := openTestStore(ctx, filepath.Join(t.TempDir(), "approvals.db"))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, s.Close()) })
	_, err = s.CreateOwner(ctx, "owner", "owner", "fixture")
	require.NoError(t, err)
	requester, err := s.CreateRequester(ctx, "viewer", "fixture", RequestPermissions{Enabled: true, TV: true})
	require.NoError(t, err)
	c, err := s.CreateConnection(ctx, Connection{Uses: &groups.Uses{Requests: true, Refreshes: true}, Kind: "sonarr", Name: "Shows", URL: "http://tv.invalid"}, "fixture")
	require.NoError(t, err)
	scope := ApprovalScope{Title: "Example", Choice: "Family", Seasons: []int{0, 2}}
	destination := ApprovalDestination{ConnectionID: c.ID, Generation: c.ArrGeneration, Token: "original"}
	a, err := s.CreateApproval(ctx, Approval{
		RequesterID: requester, Kind: "tv", ExternalID: 63, Scope: scope, Destination: destination,
		ID: "supplied", State: "approved", Revision: 9, DecidedBy: "owner", Reason: "supplied", RequestID: "supplied",
	})
	require.NoError(t, err)
	require.NotEmpty(t, a.ID)
	require.NotEqual(t, "supplied", a.ID)
	require.Equal(t, Approval{
		ID: a.ID, RequesterID: requester, Kind: "tv", ExternalID: 63, Scope: scope, Destination: destination,
		State: "pending", Revision: 1, CreatedAt: a.CreatedAt, UpdatedAt: a.CreatedAt,
	}, a)
	return s, a
}

func TestApprovalReviewAndHistory(t *testing.T) {
	ctx := t.Context()
	s, first := pendingSeriesApproval(t)
	other, err := s.CreateRequester(ctx, "other", "fixture", RequestPermissions{Enabled: true, TV: true})
	require.NoError(t, err)
	edit := first
	edit.RequesterID, edit.Kind, edit.ExternalID, edit.Scope = other, "movie", 12, ApprovalScope{}
	edit.Edits = ApprovalEdits{Tags: []RequestTag{{ID: 5, Label: "family"}}, TagConnectionID: first.Destination.ConnectionID, TagGeneration: new(first.Destination.Generation)}
	edit.Destination.Tags = []RequestTag{{ID: 3, Label: "rule"}, {ID: 5, Label: "family"}}
	edit.Destination.Token = "reviewed"
	reviewed, err := s.ReviewApproval(ctx, "owner", edit)
	require.NoError(t, err)
	want := first
	want.Edits, want.Destination, want.Revision, want.UpdatedAt = edit.Edits, edit.Destination, 2, reviewed.UpdatedAt
	require.Equal(t, want, reviewed)
	_, err = s.ClaimApproval(ctx, "owner", first, "")
	require.ErrorIs(t, err, ErrApprovalChanged)
	_, err = s.ReviewApproval(ctx, "owner", first)
	require.ErrorIs(t, err, ErrApprovalChanged)
	_, err = s.DeclineApproval(ctx, "owner", first, "")
	require.ErrorIs(t, err, ErrApprovalChanged)
	receipt, err := s.BeginSeriesRequest(ctx, SeriesRequest{OwnerID: first.RequesterID, ConnectionID: first.Destination.ConnectionID, ArrGeneration: first.Destination.Generation, TVDBID: first.ExternalID})
	require.NoError(t, err)
	receipt.Accepted, receipt.State = true, "accepted"
	_, err = s.FinishSeriesApproval(ctx, reviewed, receipt)
	require.ErrorIs(t, err, ErrApprovalChanged)

	next := first
	next.RequesterID = other
	second, err := s.CreateApproval(ctx, next)
	require.NoError(t, err)
	third, err := s.CreateApproval(ctx, first)
	require.NoError(t, err)
	declined, err := s.DeclineApproval(ctx, "owner", third, "duplicate")
	require.NoError(t, err)
	require.Equal(t, "declined", declined.State)
	require.Equal(t, "duplicate", declined.Reason)
	require.Equal(t, "owner", declined.DecidedBy)
	claimed, err := s.ClaimApproval(ctx, "owner", reviewed, "looks good")
	require.NoError(t, err)
	want.State, want.DecidedBy, want.Reason, want.Revision, want.UpdatedAt = "approving", "owner", "looks good", 3, claimed.UpdatedAt
	require.Equal(t, want, claimed)
	queue, err := s.Approvals(ctx, "")
	require.NoError(t, err)
	require.Equal(t, []Approval{second, claimed}, queue)
	_, err = s.DeclineApproval(ctx, "owner", claimed, "late")
	require.ErrorIs(t, err, ErrApprovalChanged)
	_, err = s.FinishSeriesApproval(ctx, reviewed, receipt)
	require.ErrorIs(t, err, ErrApprovalChanged)
	finished, err := s.FinishSeriesApproval(ctx, claimed, receipt)
	require.NoError(t, err)
	want.State, want.RequestID, want.Revision, want.UpdatedAt = "approved", receipt.ID, 4, finished.UpdatedAt
	require.Equal(t, want, finished)
	_, err = s.FinishSeriesApproval(ctx, finished, receipt)
	require.ErrorIs(t, err, ErrApprovalChanged)

	for _, tt := range []struct {
		requester string
		want      []Approval
	}{
		{"", []Approval{second}},
		{first.RequesterID, []Approval{declined, finished}},
		{other, []Approval{second}},
		{"unknown", []Approval{}},
	} {
		history, err := s.Approvals(ctx, tt.requester)
		require.NoError(t, err)
		require.Equal(t, tt.want, history)
	}
}

func TestApprovalChecksCurrentPermissions(t *testing.T) {
	ctx := t.Context()
	s, a := pendingSeriesApproval(t)
	other, err := s.CreateRequester(ctx, "other", "fixture", RequestPermissions{Enabled: true, TV: true})
	require.NoError(t, err)
	require.NoError(t, s.SetRequestPermissions(ctx, a.RequesterID, RequestPermissions{Enabled: true, Movies: true}))
	for _, tt := range []struct{ requester, kind string }{
		{a.RequesterID, "tv"}, {other, "movie"}, {"owner", "tv"}, {"missing", "tv"},
	} {
		_, err = s.CreateApproval(ctx, Approval{RequesterID: tt.requester, Kind: tt.kind})
		require.ErrorIs(t, err, ErrRequestDenied)
	}
	for _, tt := range []struct{ requester, kind string }{
		{a.RequesterID, "tv"}, {other, "tv"}, {a.RequesterID, "movie"},
	} {
		attempt := a
		attempt.RequesterID, attempt.Kind = tt.requester, tt.kind
		_, err = s.ClaimApproval(ctx, "owner", attempt, "refused")
		require.ErrorIs(t, err, ErrRequestDenied)
	}
	require.NoError(t, s.SetRequestPermissions(ctx, a.RequesterID, RequestPermissions{TV: true}))
	_, err = s.ClaimApproval(ctx, "owner", a, "disabled")
	require.ErrorIs(t, err, ErrRequestDenied)
	queue, err := s.Approvals(ctx, "")
	require.NoError(t, err)
	require.Equal(t, []Approval{a}, queue)
	_, err = s.DeclineApproval(ctx, "owner", a, "no longer enabled")
	require.NoError(t, err)
}

func TestApprovalRequiresCurrentOwner(t *testing.T) {
	ctx := t.Context()
	s, a := pendingSeriesApproval(t)
	_, err := s.db.ExecContext(ctx, "UPDATE users SET role=? WHERE id='owner'", RoleRequester)
	require.NoError(t, err)
	_, err = s.ReviewApproval(ctx, "owner", a)
	require.ErrorIs(t, err, ErrRequestDenied)
	_, err = s.ClaimApproval(ctx, "owner", a, "")
	require.ErrorIs(t, err, ErrRequestDenied)
	_, err = s.DeclineApproval(ctx, "owner", a, "")
	require.ErrorIs(t, err, ErrRequestDenied)
	got, err := s.Approval(ctx, a.ID)
	require.NoError(t, err)
	require.Equal(t, a, got)
}

func TestApprovalClaimRequiresReviewedConnectionGeneration(t *testing.T) {
	ctx := t.Context()
	s, a := pendingSeriesApproval(t)
	c, err := s.Connection(ctx, a.Destination.ConnectionID)
	require.NoError(t, err)
	c.URL = "http://replacement.invalid"
	replacement, err := s.UpdateConnection(ctx, c, nil)
	require.NoError(t, err)
	_, err = s.ClaimApproval(ctx, "owner", a, "")
	require.ErrorIs(t, err, ErrApprovalChanged)
	edit := a
	edit.Destination.Generation = replacement.ArrGeneration
	_, err = s.ClaimApproval(ctx, "owner", edit, "")
	require.ErrorIs(t, err, ErrApprovalChanged)
	reviewed, err := s.ReviewApproval(ctx, "owner", edit)
	require.NoError(t, err)
	_, err = s.ClaimApproval(ctx, "owner", reviewed, "")
	require.NoError(t, err)
}

func TestApprovalConcurrentDecisions(t *testing.T) {
	ctx := t.Context()
	s, a := pendingSeriesApproval(t)
	type result struct {
		approval Approval
		err      error
	}
	start := make(chan struct{})
	results := make(chan result, 3)
	for _, decide := range []func() (Approval, error){
		func() (Approval, error) { return s.ClaimApproval(ctx, "owner", a, "first") },
		func() (Approval, error) { return s.ClaimApproval(ctx, "owner", a, "second") },
		func() (Approval, error) { return s.DeclineApproval(ctx, "owner", a, "decline") },
	} {
		go func() {
			<-start
			got, err := decide()
			results <- result{got, err}
		}()
	}
	close(start)
	var winners []Approval
	for range 3 {
		r := <-results
		if r.err != nil {
			require.ErrorIs(t, r.err, ErrApprovalChanged)
		} else {
			winners = append(winners, r.approval)
		}
	}
	require.Len(t, winners, 1)
	got, err := s.Approval(ctx, a.ID)
	require.NoError(t, err)
	require.Equal(t, winners[0], got)
}
