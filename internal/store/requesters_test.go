// SPDX-License-Identifier: GPL-2.0-or-later

package store

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestRequesterPermissionChanges(t *testing.T) {
	ctx := t.Context()
	s, err := openTestStore(ctx, filepath.Join(t.TempDir(), "requesters.db"))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, s.Close()) })
	_, err = s.CreateOwner(ctx, "owner", "owner", "fixture")
	require.NoError(t, err)
	p := RequestPermissions{Enabled: true, Movies: true, AutoTV: true}
	id, err := s.CreateRequester(ctx, "viewer", "fixture", p)
	require.NoError(t, err)
	require.NoError(t, s.CheckRequestPermission(ctx, id, "movie"))
	require.ErrorIs(t, s.CheckRequestPermission(ctx, id, "tv"), ErrRequestDenied)
	require.ErrorIs(t, s.SetRequestPermissions(ctx, "owner", p), ErrUserNotFound)
	_, err = s.Requester(ctx, "owner")
	require.ErrorIs(t, err, ErrUserNotFound)
	_, err = s.CreateRequester(ctx, "owner", "fixture", p)
	require.ErrorIs(t, err, ErrUsernameTaken)

	for _, tc := range []struct {
		change          func(*RequestPermissions)
		revision, epoch int64
	}{
		{func(*RequestPermissions) {}, 0, 0},
		{func(p *RequestPermissions) { p.AutoMovies = true }, 1, 0},
		{func(p *RequestPermissions) { p.AutoTV = false }, 2, 0},
		{func(p *RequestPermissions) { p.TV = true }, 3, 0},
		{func(p *RequestPermissions) { p.Movies = false }, 4, 0},
		{func(p *RequestPermissions) { p.Enabled = false }, 5, 1},
		{func(p *RequestPermissions) { p.Enabled = false }, 5, 1},
		{func(p *RequestPermissions) { p.Enabled = true }, 6, 1},
	} {
		tc.change(&p)
		require.NoError(t, s.SetRequestPermissions(ctx, id, p))
		account, err := s.Requester(ctx, id)
		require.NoError(t, err)
		require.Equal(t, Requester{ID: id, Username: "viewer", PermissionRevision: tc.revision, RequestPermissions: p}, account)
		user, err := s.UserByID(ctx, id)
		require.NoError(t, err)
		require.Equal(t, tc.epoch, user.RequesterEpoch)
	}
	require.ErrorIs(t, s.CheckRequestPermission(ctx, id, "movie"), ErrRequestDenied)
	require.NoError(t, s.CheckRequestPermission(ctx, id, "tv"))
}
