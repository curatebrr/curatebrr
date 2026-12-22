// SPDX-License-Identifier: GPL-2.0-or-later

package architecture_test

import (
	"go/build"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestEvidenceHasNoIODependencies(t *testing.T) {
	pkg, err := build.ImportDir("../evidence", 0)
	require.NoError(t, err)
	require.Subset(t, []string{"path", "slices", "strings", "time"}, pkg.Imports)
}
