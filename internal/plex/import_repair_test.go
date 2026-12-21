// SPDX-License-Identifier: GPL-2.0-or-later

package plex

import (
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/store"
)

func TestRepairImportViewsBounded(t *testing.T) {
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		offset, _ := strconv.Atoi(r.URL.Query().Get("X-Plex-Container-Start"))
		items := make([]any, 1000)
		for i := range items {
			items[i] = map[string]any{"ratingKey": "100", "accountID": 42, "viewedAt": 1700000000 + offset + i}
		}
		assert.NoError(t, json.MarshalWrite(w, map[string]any{"MediaContainer": map[string]any{"size": 1000, "totalSize": 5000, "offset": offset, "Metadata": items}}))
	}))
	defer server.Close()
	client, err := New(store.Connection{URL: server.URL}, "key", time.Second, zerolog.Nop(), nil)
	require.NoError(t, err)
	views, err := client.ImportViews(t.Context(), time.Unix(1600000000, 0), time.Unix(1800000000, 0))
	require.ErrorIs(t, err, ErrImportHistoryLimit)
	require.Nil(t, views)
	require.Equal(t, ImportHistoryPageLimit, calls)
}

func TestRepairImportViewsRejectsOversizedPage(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		items := make([]any, 1001)
		for i := range items {
			items[i] = map[string]any{"ratingKey": "100", "accountID": 42, "viewedAt": 1700000000 + i}
		}
		assert.NoError(t, json.MarshalWrite(w, map[string]any{"MediaContainer": map[string]any{"size": 1001, "totalSize": 1001, "Metadata": items}}))
	}))
	defer server.Close()
	client, err := New(store.Connection{URL: server.URL}, "key", time.Second, zerolog.Nop(), nil)
	require.NoError(t, err)
	views, err := client.ImportViews(t.Context(), time.Unix(1600000000, 0), time.Unix(1800000000, 0))
	require.ErrorIs(t, err, ErrResponse)
	require.Nil(t, views)
}
