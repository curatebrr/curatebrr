// SPDX-License-Identifier: GPL-2.0-or-later

package dispatch_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/dispatch"
	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
)

func TestRefreshNowRestartsOnlyRequestedMismatch(t *testing.T) {
	f, row := manualMismatch(t)
	other, err := f.db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Refreshes: true}, Kind: "silo", URL: "http://other.invalid", ProfileID: "admin",
		Libraries: []store.Library{{ID: "movies", Paths: []string{"/Movies"}}}, SelectedLibraries: []string{"movies"}}, "other-token")
	require.NoError(t, err)
	targets, err := f.db.RefreshTargets(t.Context(), other, row.Folder, nil)
	require.NoError(t, err)
	require.Len(t, targets, 1)
	require.NoError(t, f.db.RecordRefreshSent(t.Context(), other, targets, f.now, false))
	rowsBefore, err := f.db.PendingConfirmations(t.Context())
	require.NoError(t, err)
	require.Len(t, rowsBefore, 1)
	otherPending := rowsBefore[0]
	require.Equal(t, other.ID, otherPending.ServerID)
	otherMismatch := targets[0]
	otherMismatch.FirstSentAt = f.now
	otherMismatch.State, otherMismatch.FinishedAt = store.ConfirmationMismatch, f.now
	changed, err := f.db.AdvanceConfirmation(t.Context(), otherPending, otherMismatch)
	require.NoError(t, err)
	require.True(t, changed)
	before := f.refreshes
	f.now = f.now.Add(time.Minute)
	require.NoError(t, f.service.RefreshNow(t.Context(), row.ServerID, store.UIRefreshTitleID(row)))
	require.Equal(t, before+1, f.refreshes, "one containing-folder refresh")
	all, err := f.db.RefreshConfirmations(t.Context())
	require.NoError(t, err)
	var rows []store.RefreshConfirmation
	for _, confirmation := range all {
		if confirmation.ServerID == row.ServerID {
			rows = append(rows, confirmation)
		} else {
			require.Equal(t, otherMismatch, confirmation, "other media server keeps its mismatch")
		}
	}
	require.Len(t, rows, 1)
	require.Equal(t, store.ConfirmationPending, rows[0].State)
	require.Equal(t, f.now, rows[0].FirstSentAt)
	require.Zero(t, rows[0].RetryAt)
	require.Zero(t, rows[0].FinishedAt)
	require.Empty(t, rows[0].Seen)
	// The reset gets an entire confirmation interval and can then confirm.
	f.present = true
	require.NoError(t, f.service.Pass(t.Context(), f.now.Add(time.Hour-time.Nanosecond)))
	rows, err = f.db.PendingConfirmations(t.Context())
	require.NoError(t, err)
	require.Equal(t, store.ConfirmationPending, rows[0].State)
	require.NoError(t, f.service.Pass(t.Context(), f.now.Add(time.Hour)))
	all, err = f.db.RefreshConfirmations(t.Context())
	require.NoError(t, err)
	for _, confirmation := range all {
		if confirmation.ServerID == row.ServerID {
			require.Equal(t, store.ConfirmationConfirmed, confirmation.State)
		} else {
			require.Equal(t, otherMismatch, confirmation)
		}
	}
}

func TestRefreshNowRejectsNonMismatchWithoutChangingState(t *testing.T) {
	f := newPassFixture(t)
	f.importTitle(t)
	f.now = f.now.Add(2 * time.Minute)
	require.NoError(t, f.service.Dispatch(t.Context(), f.now))
	before, err := f.db.RefreshConfirmations(t.Context())
	require.NoError(t, err)
	require.Len(t, before, 1)
	require.ErrorIs(t, f.service.RefreshNow(t.Context(), before[0].ServerID, store.UIRefreshTitleID(before[0])), store.ErrNotMismatch)
	after, err := f.db.RefreshConfirmations(t.Context())
	require.NoError(t, err)
	require.Equal(t, before, after)
	require.Equal(t, 1, f.refreshes)
	held, err := f.db.HeldRefreshes(t.Context())
	require.NoError(t, err)
	require.Empty(t, held)
}

func TestManualRefreshFatalRejectionRestoresOriginalMismatch(t *testing.T) {
	for _, delayed := range []bool{false, true} {
		name := "immediate"
		if delayed {
			name = "after held recovery"
		}
		t.Run(name, func(t *testing.T) {
			f, before := manualMismatch(t)
			if delayed {
				f.service = dispatch.New(f.db, 2*time.Minute, zerolog.Nop(), nil,
					dispatch.WithAnchorPath(t.TempDir()+"/missing"), dispatch.WithClock(func() time.Time { return f.now }))
				require.NoError(t, f.service.RefreshNow(t.Context(), before.ServerID, store.UIRefreshTitleID(before)))
				f.now = f.now.Add(3 * time.Hour)
			}
			var calls atomic.Int32
			transport := dispatchTransport(func(*http.Request) (*http.Response, error) {
				calls.Add(1)
				return &http.Response{StatusCode: http.StatusForbidden, Body: io.NopCloser(strings.NewReader(""))}, nil
			})
			f.service = dispatch.New(f.db, 2*time.Minute, zerolog.Nop(), transport,
				dispatch.WithAvailability(manualAvailable{}), dispatch.WithClock(func() time.Time { return f.now }))
			var err error
			if delayed {
				err = f.service.SendHeldNow(t.Context(), before.ServerID)
			} else {
				err = f.service.RefreshNow(t.Context(), before.ServerID, store.UIRefreshTitleID(before))
			}
			require.Error(t, err)
			require.EqualValues(t, 1, calls.Load())
			after, err := f.db.RefreshConfirmations(t.Context())
			require.NoError(t, err)
			require.Equal(t, []store.RefreshConfirmation{before}, after, "fatal rejection restores the entire prior mismatch")
			pending, err := f.db.PendingConfirmations(t.Context())
			require.NoError(t, err)
			require.Empty(t, pending, "an unsent refresh cannot enter passes")
			held, err := f.db.HeldRefreshes(t.Context())
			require.NoError(t, err)
			require.Empty(t, held)
			require.NoError(t, f.service.Pass(t.Context(), f.now.Add(3*time.Hour)))
			require.EqualValues(t, 1, calls.Load(), "a fatal rejection sends no later confirmation or retry")
		})
	}
}

func TestManualRefreshRetiredAfterLibraryDeselectionRestoresMismatch(t *testing.T) {
	f, before := manualMismatch(t)
	f.service = dispatch.New(f.db, 2*time.Minute, zerolog.Nop(), nil,
		dispatch.WithAnchorPath(t.TempDir()+"/missing"), dispatch.WithClock(func() time.Time { return f.now }))
	require.NoError(t, f.service.RefreshNow(t.Context(), before.ServerID, store.UIRefreshTitleID(before)))
	server, err := f.db.Connection(t.Context(), before.ServerID)
	require.NoError(t, err)
	server.Libraries = append(server.Libraries, store.Library{ID: "tv", Paths: []string{"/TV"}})
	server.SelectedLibraries = []string{"tv"}
	_, err = f.db.UpdateConnection(t.Context(), server, nil)
	require.NoError(t, err)
	f.service = dispatch.New(f.db, 2*time.Minute, zerolog.Nop(), nil,
		dispatch.WithAvailability(manualAvailable{}), dispatch.WithClock(func() time.Time { return f.now }))
	require.NoError(t, f.service.SendHeldNow(t.Context(), before.ServerID))
	after, err := f.db.RefreshConfirmations(t.Context())
	require.NoError(t, err)
	require.Equal(t, []store.RefreshConfirmation{before}, after, "an unsent manual attempt retains its original mismatch")
	held, err := f.db.HeldRefreshes(t.Context())
	require.NoError(t, err)
	require.Empty(t, held)
}

// Empty target snapshots are a dispatch/Store contract: the claimed compare
// delivery can retire without making an upstream request. Keep real persisted
// manual observations and holds so restoration is verified through the store.
func TestManualRefreshRetiredWithNoCompareTargetsRestoresMismatch(t *testing.T) {
	f, before := manualMismatch(t)
	f.service = dispatch.New(f.db, 2*time.Minute, zerolog.Nop(), nil,
		dispatch.WithAnchorPath(t.TempDir()+"/missing"), dispatch.WithClock(func() time.Time { return f.now }))
	require.NoError(t, f.service.RefreshNow(t.Context(), before.ServerID, store.UIRefreshTitleID(before)))
	db := &emptyCompareTargetsStore{Store: f.db}
	var calls atomic.Int32
	transport := dispatchTransport(func(*http.Request) (*http.Response, error) {
		calls.Add(1)
		return &http.Response{StatusCode: http.StatusAccepted, Body: io.NopCloser(strings.NewReader(""))}, nil
	})
	f.service = dispatch.New(db, 2*time.Minute, zerolog.Nop(), transport,
		dispatch.WithAvailability(manualAvailable{}), dispatch.WithClock(func() time.Time { return f.now }))
	require.NoError(t, f.service.SendHeldNow(t.Context(), before.ServerID))
	require.Equal(t, 1, db.targetReads, "the claimed compare delivery reaches its empty target snapshot")
	require.Zero(t, calls.Load(), "empty compare targets send no refresh")
	after, err := f.db.RefreshConfirmations(t.Context())
	require.NoError(t, err)
	require.Equal(t, []store.RefreshConfirmation{before}, after, "an unsent manual attempt retains its original mismatch")
	held, err := f.db.HeldRefreshes(t.Context())
	require.NoError(t, err)
	require.Empty(t, held)
}

type emptyCompareTargetsStore struct {
	*store.Store
	targetReads int
}

func (db *emptyCompareTargetsStore) ClaimHeldRefresh(ctx context.Context, held store.HeldRefresh) (*store.HeldRefresh, error) {
	claimed, err := db.Store.ClaimHeldRefresh(ctx, held)
	if claimed != nil {
		claimed.CompareOnly = true
	}
	return claimed, err
}

func (db *emptyCompareTargetsStore) RefreshTargets(context.Context, store.Connection, string, []store.PendingRefresh) ([]store.RefreshConfirmation, error) {
	db.targetReads++
	return nil, nil
}

func TestRetiredManualHoldCannotRestoreNewerAttempt(t *testing.T) {
	f, before := manualMismatch(t)
	server, err := f.db.Connection(t.Context(), before.ServerID)
	require.NoError(t, err)
	old, err := f.db.ResetMismatch(t.Context(), before, time.Time{})
	require.NoError(t, err)
	restored, err := f.db.RestoreManualMismatch(t.Context(), server, *old)
	require.NoError(t, err)
	require.True(t, restored)
	current, err := f.db.ResetMismatch(t.Context(), before, time.Time{})
	require.NoError(t, err)
	require.NotEqual(t, old.Revision, current.Revision)
	restored, err = f.db.RestoreManualMismatch(t.Context(), server, *old)
	require.NoError(t, err)
	require.False(t, restored, "a retired hold cannot change a newer manual attempt")
	pending, err := f.db.RefreshConfirmations(t.Context())
	require.NoError(t, err)
	require.Equal(t, store.ConfirmationPending, pending[0].State)
	held, err := f.db.HeldRefreshes(t.Context())
	require.NoError(t, err)
	require.Equal(t, []store.HeldRefresh{*current}, held)
}

func TestRetiredManualHoldCannotRestoreReplacementEndpointAttempt(t *testing.T) {
	f, before := manualMismatch(t)
	oldServer, err := f.db.Connection(t.Context(), before.ServerID)
	require.NoError(t, err)
	oldHeld, err := f.db.ResetMismatch(t.Context(), before, time.Time{})
	require.NoError(t, err)
	replacement := oldServer
	replacement.URL = "http://replacement.invalid"
	replacement, err = f.db.UpdateConnection(t.Context(), replacement, nil)
	require.NoError(t, err)
	require.NotEqual(t, oldServer.Revision, replacement.Revision)
	f.now = f.now.Add(time.Hour)
	targets, err := f.db.RefreshTargets(t.Context(), replacement, before.Folder, nil)
	require.NoError(t, err)
	require.Len(t, targets, 1)
	require.NoError(t, f.db.RecordRefreshSent(t.Context(), replacement, targets, f.now, false))
	rowsBefore, err := f.db.RefreshConfirmations(t.Context())
	require.NoError(t, err)
	require.Len(t, rowsBefore, 1)
	pending := rowsBefore[0]
	require.Equal(t, replacement.Revision, pending.ServerRevision)
	mismatch := pending
	mismatch.State, mismatch.FinishedAt = store.ConfirmationMismatch, f.now
	pending.CredentialRevision = replacement.CredentialRevision
	changed, err := f.db.AdvanceConfirmation(t.Context(), pending, mismatch)
	require.NoError(t, err)
	require.True(t, changed)
	newHeld, err := f.db.ResetMismatch(t.Context(), mismatch, time.Time{})
	require.NoError(t, err)
	restored, err := f.db.RestoreManualMismatch(t.Context(), oldServer, *oldHeld)
	require.ErrorIs(t, err, store.ErrConnectionChanged, "an obsolete endpoint cannot mutate the replacement")
	require.False(t, restored)
	restored, err = f.db.RestoreManualMismatch(t.Context(), replacement, *oldHeld)
	require.NoError(t, err)
	require.False(t, restored, "an old hold cannot restore a replacement endpoint's newer attempt")
	rows, err := f.db.RefreshConfirmations(t.Context())
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.Equal(t, replacement.Revision, rows[0].ServerRevision)
	require.Equal(t, store.ConfirmationPending, rows[0].State)
	held, err := f.db.HeldRefreshes(t.Context())
	require.NoError(t, err)
	require.Equal(t, []store.HeldRefresh{*newHeld}, held)
}

func TestRefreshNowAndSendHeldRespectAnchor(t *testing.T) {
	f, row := manualMismatch(t)
	original := f.service
	f.service = dispatch.New(f.db, 2*time.Minute, zerolog.Nop(), nil, dispatch.WithAnchorPath(t.TempDir()+"/missing"), dispatch.WithClock(func() time.Time { return f.now }))
	before := f.refreshes
	require.NoError(t, f.service.RefreshNow(t.Context(), row.ServerID, store.UIRefreshTitleID(row)))
	require.NoError(t, f.service.SendHeldNow(t.Context(), row.ServerID))
	require.Equal(t, before, f.refreshes)
	held, err := f.db.HeldRefreshes(t.Context())
	require.NoError(t, err)
	require.Len(t, held, 1)
	rows, err := f.db.RefreshConfirmations(t.Context())
	require.NoError(t, err)
	require.Equal(t, store.ConfirmationPending, rows[0].State)
	require.Equal(t, row.FirstSentAt, rows[0].FirstSentAt, "queued manual work retains the previous receipt until acceptance")
	f.now = f.now.Add(3 * time.Hour)
	f.service = original
	require.NoError(t, f.service.SendHeldNow(t.Context(), row.ServerID))
	require.Equal(t, before+1, f.refreshes)
	rows, err = f.db.PendingConfirmations(t.Context())
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.Equal(t, f.now, rows[0].FirstSentAt, "recovery starts a fresh full confirmation interval")
}

func TestSendHeldNowKeepsQuietPeriodAndSharesInFlightReservation(t *testing.T) {
	f := newPassFixture(t)
	servers, err := f.db.Connections(t.Context())
	require.NoError(t, err)
	var server store.Connection
	for _, c := range servers {
		if c.Kind == "silo" {
			server = c
		}
	}
	require.NotEmpty(t, server.ID)
	folder := "/Movies/Test {tmdb-7}"
	require.NoError(t, f.db.HoldRefresh(t.Context(), server, folder, f.now))
	started, release := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	transport := dispatchTransport(func(r *http.Request) (*http.Response, error) {
		var body struct {
			Path string `json:"path"`
		}
		require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
		require.Equal(t, folder, body.Path)
		if calls.Add(1) == 1 {
			close(started)
		}
		select {
		case <-release:
		case <-r.Context().Done():
			return nil, r.Context().Err()
		}
		return &http.Response{StatusCode: 202, Body: io.NopCloser(strings.NewReader(""))}, nil
	})
	f.service = dispatch.New(f.db, 2*time.Minute, zerolog.Nop(), transport, dispatch.WithAvailability(manualAvailable{}), dispatch.WithClock(func() time.Time { return f.now }))
	require.NoError(t, f.service.SendHeldNow(t.Context(), server.ID))
	require.Zero(t, calls.Load(), "send now retains the trailing quiet deadline")
	f.now = f.now.Add(2 * time.Minute)
	done := make(chan error, 1)
	go func() { done <- f.service.SendHeldNow(t.Context(), server.ID) }()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("held refresh did not start")
	}
	require.NoError(t, f.service.SendHeldNow(t.Context(), server.ID))
	require.NoError(t, f.service.Dispatch(t.Context(), f.now))
	close(release)
	require.NoError(t, <-done)
	require.EqualValues(t, 1, calls.Load())
}

type manualAvailable struct{}

func (manualAvailable) Available(context.Context, store.Connection) (bool, error)    { return true, nil }
func (manualAvailable) RecordRefresh(context.Context, store.Connection, error) error { return nil }

func manualMismatch(t *testing.T) (*passFixture, store.RefreshConfirmation) {
	t.Helper()
	f := newPassFixture(t)
	f.importTitle(t)
	f.now = f.now.Add(2 * time.Minute)
	require.NoError(t, f.service.Dispatch(t.Context(), f.now))
	f.now = f.now.Add(time.Hour)
	require.NoError(t, f.service.Pass(t.Context(), f.now))
	f.now = f.now.Add(time.Hour)
	require.NoError(t, f.service.Pass(t.Context(), f.now))
	rows, err := f.db.RefreshConfirmations(t.Context())
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.Equal(t, store.ConfirmationMismatch, rows[0].State)
	return f, rows[0]
}
