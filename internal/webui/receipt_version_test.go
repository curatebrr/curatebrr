// SPDX-License-Identifier: GPL-2.0-or-later

package webui

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestReceiptVersionsStayDistinct(t *testing.T) {
	seen := map[string]bool{}
	for _, folder := range []string{"/Show/Season 01", "/Show/Season 01#1", "/Show/Season 011", "/1/Show"} {
		for version := range 3 {
			id := receiptVersion(folder, version)
			require.False(t, seen[id], id)
			seen[id] = true
		}
	}
}
