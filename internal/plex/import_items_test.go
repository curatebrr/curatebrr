// SPDX-License-Identifier: GPL-2.0-or-later

package plex

import (
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/store"
)

func TestImportItemsScopeAndFailure(t *testing.T) {
	for _, failed := range []bool{false, true} {
		t.Run(strconv.FormatBool(failed), func(t *testing.T) {
			keys := make([]string, 501)
			for i := range keys {
				keys[i] = strconv.Itoa(i)
			}
			calls := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++
				assert.Equal(t, "1", r.URL.Query().Get("includeGuids"))
				batch := strings.Split(strings.TrimPrefix(r.URL.Path, "/library/metadata/"), ",")
				assert.LessOrEqual(t, len(batch), 500)
				items := []WatchItem{}
				if calls == 1 {
					for _, key := range keys {
						items = append(items, WatchItem{RatingKey: key})
					}
					items = append(items, WatchItem{RatingKey: "unrequested"})
				} else if failed {
					w.WriteHeader(http.StatusInternalServerError)
					return
				}
				assert.NoError(t, json.MarshalWrite(w, map[string]any{"MediaContainer": map[string]any{"Metadata": items}}))
			}))
			t.Cleanup(server.Close)
			client, err := New(store.Connection{URL: server.URL}, "key", time.Second, zerolog.Nop(), nil)
			require.NoError(t, err)
			items, err := client.ImportItems(t.Context(), keys)
			require.Equal(t, 2, calls)
			if failed {
				require.Error(t, err)
				require.Nil(t, items)
			} else {
				require.NoError(t, err)
				require.Len(t, items, 500)
				require.NotContains(t, items, "500")
				require.NotContains(t, items, "unrequested")
			}
		})
	}
}
