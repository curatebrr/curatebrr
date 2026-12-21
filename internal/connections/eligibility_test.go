// SPDX-License-Identifier: GPL-2.0-or-later

package connections_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/connections"
	"github.com/curatebrr/curatebrr/internal/store"
)

func TestLibraryRootsAreNeverRefreshEligible(t *testing.T) {
	for _, kind := range []string{"plex", "silo"} {
		for _, root := range []string{"/", "/server/library/Movies"} {
			c := store.Connection{Kind: kind, SelectedLibraries: []string{"library"}, Libraries: []store.Library{{ID: "library", Paths: []string{root}}}}
			_, eligible := connections.EligiblePath(c, root)
			require.False(t, eligible, "%s root %s", kind, root)
		}
	}
}
