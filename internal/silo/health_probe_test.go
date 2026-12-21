// SPDX-License-Identifier: GPL-2.0-or-later

package silo_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/silo"
)

func TestProbeWithoutSampleOnlyReadsBuild(t *testing.T) {
	var requests []string
	client, err := silo.New(connection(), "token", time.Second, zerolog.Nop(), transportFunc(func(r *http.Request) (*http.Response, error) {
		requests = append(requests, r.Method+" "+r.URL.Path)
		if r.URL.Path != "/api/v2/system/info" {
			return response(404, `{}`), nil
		}
		return response(200, `{"server_version":"observed-build"}`), nil
	}))
	require.NoError(t, err)
	probe, err := client.Probe(t.Context(), "")
	require.NoError(t, err, "an unknown sample is unproven capability, not an unhealthy media server")
	require.Equal(t, "observed-build", probe.Build)
	require.False(t, probe.ItemFiles)
	require.Equal(t, []string{"GET /api/v2/system/info"}, requests)
}
