// SPDX-License-Identifier: GPL-2.0-or-later

package evidence_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/evidence"
)

func TestMappedPaths(t *testing.T) {
	current := evidence.File{Path: "/media/show/current.mkv", Size: 12}
	unknown := evidence.File{Path: current.Path}
	replacement := evidence.File{Path: current.Path, Size: 13}
	old := evidence.File{Path: "/media/old/show.mkv"}
	for _, tc := range []struct {
		name, kind     string
		catalog        bool
		expected, seen []evidence.File
		absent         []string
		result         evidence.Result
	}{
		{name: "zero and no path", kind: "plex", expected: []evidence.File{unknown}, result: evidence.Missing},
		{name: "positive difference", kind: "plex", expected: []evidence.File{current}, seen: []evidence.File{replacement}, result: evidence.SizeDiffers},
		{name: "match after difference and zero", kind: "plex", expected: []evidence.File{current}, seen: []evidence.File{replacement, unknown, current}, result: evidence.Match},
		{name: "missing sibling", kind: "plex", expected: []evidence.File{unknown, old}, seen: []evidence.File{current}, result: evidence.Missing},
		{name: "rename incomplete", kind: "plex", expected: []evidence.File{current}, seen: []evidence.File{unknown, old}, absent: []string{"/media/old"}, result: evidence.StillPresent},
		{name: "rename unknown", kind: "plex", expected: []evidence.File{current}, seen: []evidence.File{unknown}, absent: []string{"/media/old"}, result: evidence.Unknown},
		{name: "removed folder", kind: "plex", seen: []evidence.File{current}, absent: []string{"/media/sh"}, result: evidence.Match},
		{name: "Silo comparison", kind: "silo", catalog: true, expected: []evidence.File{current}, seen: []evidence.File{replacement}, result: evidence.SizeDiffers},
		{name: "Silo pass", kind: "silo", expected: []evidence.File{current}, seen: []evidence.File{unknown}, result: evidence.Match},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := evidence.Observation{Kind: tc.kind, Catalog: tc.catalog, Files: tc.seen}.Check(tc.expected, tc.absent)
			require.Equal(t, tc.result, got)
		})
	}
}
