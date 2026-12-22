// SPDX-License-Identifier: GPL-2.0-or-later

package architecture_test

import (
	"os/exec"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestArrDoesNotDependOnRequests(t *testing.T) {
	cmd := exec.CommandContext(t.Context(), "go", "list", "-deps", "../arr")
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, string(out))
	const requests = "github.com/curatebrr/curatebrr/internal/requests"
	require.False(t, slices.Contains(strings.Fields(string(out)), requests), "wire series reconciliation in cmd/curatebrr")
}
