// SPDX-License-Identifier: GPL-2.0-or-later

package config

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestPublicURLRejectsInvalidOrigins(t *testing.T) {
	for _, value := range []string{"/relative", "ftp://example.com", "https://", "https://user:password@example.com", "https://example.com/path", "https://example.com?query", "https://example.com#fragment", "https://example.com?"} {
		t.Run(value, func(t *testing.T) {
			t.Setenv("CURATEBRR__PUBLIC_URL", value)
			_, err := Load(t.TempDir())
			require.ErrorContains(t, err, "invalid publicURL")
			require.NotContains(t, err.Error(), value, "configuration errors must not echo possible credentials")
		})
	}
}
