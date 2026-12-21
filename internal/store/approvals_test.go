// SPDX-License-Identifier: GPL-2.0-or-later

package store

import (
	"database/sql"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestApprovalUpgradeKeepsOwnerRequests(t *testing.T) {
	ctx := t.Context()
	db, err := sql.Open("sqlite", ":memory:")
	require.NoError(t, err)
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	s := &Store{db: db, now: time.Now}
	require.NoError(t, s.migrate(ctx, migrationsBefore(t, 45)))
	_, err = s.CreateOwner(ctx, "owner", "local", "fixture")
	require.NoError(t, err)
	m, _, err := s.BeginMovieRequest(ctx, MovieRequest{OwnerID: "owner", ConnectionID: "movie", TMDBID: 62})
	require.NoError(t, err)
	m.State = "accepted"
	m.Movie = []byte(`{"id":13}`)
	m, err = s.SaveMovieRequest(ctx, m)
	require.NoError(t, err)
	tv, err := s.BeginSeriesRequest(ctx, SeriesRequest{OwnerID: "owner", ConnectionID: "tv", TVDBID: 63})
	require.NoError(t, err)
	tv.Accepted = true
	tv.Seasons = []int{0, 1, 2}
	tv, err = s.SaveSeriesRequest(ctx, tv)
	require.NoError(t, err)
	require.NoError(t, s.migrate(ctx, migrations))
	after, err := s.MovieRequest(ctx, m.ID, "owner")
	require.NoError(t, err)
	require.Equal(t, m, after)
	show, err := s.SeriesRequest(ctx, tv.ID, "owner")
	require.NoError(t, err)
	require.Equal(t, tv, show)
	owner, err := s.UserByID(ctx, "owner")
	require.NoError(t, err)
	require.True(t, owner.IsOwner())
	var issues int
	require.NoError(t, db.QueryRowContext(ctx, "SELECT count(*) FROM pragma_foreign_key_check").Scan(&issues))
	require.Zero(t, issues)
}

func TestHouseholdUpgradeKeepsManualDecisions(t *testing.T) {
	ctx := t.Context()
	db, err := sql.Open("sqlite", ":memory:")
	require.NoError(t, err)
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	s := &Store{db: db, now: time.Now}
	require.NoError(t, s.migrate(ctx, migrationsBefore(t, 46)))
	_, err = s.CreateOwner(ctx, "owner", "local", "fixture")
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, `INSERT INTO users (id,username,password_hash,role,created_at,requester_enabled,request_movies,request_tv)
		VALUES ('reader','reader','fixture','requester',CURRENT_TIMESTAMP,TRUE,TRUE,TRUE)`)
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, `INSERT INTO request_approvals
		(id,requester_id,kind,external_id,scope,edits,destination,state,revision,reason,request_id,created_at,updated_at)
		VALUES ('ask','reader','movie',42,'{"Source":"home","Title":"Snow"}','{"TagGeneration":0,"TagConnectionID":"home","Tags":[{"id":7,"label":"Fixture"}]}',
		'{"ConnectionID":"home","Generation":0,"Token":"original","Tags":[{"id":7,"label":"Fixture"}]}','pending',2,'','',CURRENT_TIMESTAMP,CURRENT_TIMESTAMP)`)
	require.NoError(t, err)
	require.NoError(t, s.migrate(ctx, migrations))
	account, err := s.Requester(ctx, "reader")
	require.NoError(t, err)
	require.Equal(t, RequestPermissions{Enabled: true, Movies: true, TV: true}, account.RequestPermissions)
	a, err := s.Approval(ctx, "ask")
	require.NoError(t, err)
	require.False(t, a.Automatic)
	require.Empty(t, a.SubmissionID)
	require.Equal(t, "pending", a.State)
	require.Equal(t, "original", a.Destination.Token)
	require.Equal(t, "home", a.Destination.ConnectionID)
	require.Equal(t, "home", a.Edits.TagConnectionID)
	require.Equal(t, new(int64(0)), a.Edits.TagGeneration)
	require.Equal(t, []RequestTag{{ID: 7, Label: "Fixture"}}, a.Edits.Tags)
	require.Equal(t, a.Edits.Tags, a.Destination.Tags)
	require.NoError(t, s.SetRequestPermissions(ctx, "reader", RequestPermissions{Enabled: true, Movies: true, AutoMovies: true}))
	_, err = s.ClaimAutomaticApproval(ctx, "owner", a)
	require.ErrorIs(t, err, ErrApprovalChanged)
	unchanged, err := s.Approval(ctx, "ask")
	require.NoError(t, err)
	require.Equal(t, a, unchanged)
}
