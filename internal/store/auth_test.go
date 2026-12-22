// SPDX-License-Identifier: GPL-2.0-or-later

package store

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestCreateOwnerAllowsOneOwner(t *testing.T) {
	s, err := openTestStore(t.Context(), filepath.Join(t.TempDir(), "users.db"))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, s.Close()) })
	_, err = s.CreateOwner(t.Context(), "first", "owner", "encoded hash")
	require.NoError(t, err)
	_, err = s.CreateOwner(t.Context(), "second", "another-owner", "hash")
	require.ErrorIs(t, err, ErrSetupClosed)
	owner, err := s.UserByUsername(t.Context(), "owner")
	require.NoError(t, err)
	require.Equal(t, "first", owner.ID)
	_, err = s.UserByUsername(t.Context(), "another-owner")
	require.ErrorIs(t, err, ErrUserNotFound)

	_, err = s.db.ExecContext(t.Context(), "UPDATE users SET role = 'unknown' WHERE id = 'first'")
	require.NoError(t, err)
	_, err = s.CreateOwner(t.Context(), "second", "another-owner", "hash")
	require.ErrorIs(t, err, ErrSetupClosed)
}

func TestSessionStoreOverwritesExpiresAndDeletes(t *testing.T) {
	s, err := openTestStore(t.Context(), filepath.Join(t.TempDir(), "sessions.db"))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, s.Close()) })
	require.NoError(t, s.CommitCtx(t.Context(), "token", []byte("first"), time.Now().Add(time.Hour)))
	require.NoError(t, s.CommitCtx(t.Context(), "token", []byte("second"), time.Now().Add(time.Hour)))
	data, found, err := s.FindCtx(t.Context(), "token")
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, []byte("second"), data)
	require.NoError(t, s.CommitCtx(t.Context(), "expired", []byte("old"), time.Now().Add(-time.Hour)))
	_, found, err = s.FindCtx(t.Context(), "expired")
	require.NoError(t, err)
	require.False(t, found)
	require.NoError(t, s.DeleteCtx(t.Context(), "token"))
	require.NoError(t, s.DeleteCtx(t.Context(), "token"))
	_, found, err = s.FindCtx(t.Context(), "token")
	require.NoError(t, err)
	require.False(t, found)
}
