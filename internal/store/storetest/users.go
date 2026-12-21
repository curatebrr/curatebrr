// SPDX-License-Identifier: GPL-2.0-or-later

// Package storetest builds account states the public API cannot create.
package storetest

import (
	"database/sql"
	"testing"

	"github.com/stretchr/testify/require"
)

// RemoveOwnerRole keeps the fixture user's existing sessions, links and key.
func RemoveOwnerRole(t testing.TB, file string) {
	t.Helper()
	seed(t, file, "UPDATE users SET role = 'unknown' WHERE role = 'owner'")
}

// AddOwner creates a separate owner for cross-user access tests.
func AddOwner(t testing.TB, file string) string {
	t.Helper()
	seed(t, file, `INSERT INTO users (id, username, password_hash, role, created_at)
		VALUES ('owner', 'owner', 'unused', 'owner', CURRENT_TIMESTAMP)`)
	return "owner"
}

func seed(t testing.TB, file, statement string) {
	t.Helper()
	db, err := sql.Open("sqlite", file)
	require.NoError(t, err)
	defer func() { require.NoError(t, db.Close()) }()
	result, err := db.ExecContext(t.Context(), statement)
	require.NoError(t, err)
	rows, err := result.RowsAffected()
	require.NoError(t, err)
	require.EqualValues(t, 1, rows)
}
