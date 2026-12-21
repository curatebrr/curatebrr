// SPDX-License-Identifier: GPL-2.0-or-later

package api_test

import (
	"encoding/json/v2"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/api"
	"github.com/curatebrr/curatebrr/internal/auth"
	"github.com/curatebrr/curatebrr/internal/store"
)

// TestPlaysFilterLatency is the History performance gate: on 100,000 stored plays,
// every filter's first page and a later page must answer within 100 ms at p95.
// Searches cover a term every play matches, a common one, a rare one and one nothing matches.
// It runs only with CURATEBRR_PLAYS_PERF set; CURATEBRR_PLAYS_PERF_REPORT names a JSON report file.
func TestPlaysFilterLatency(t *testing.T) {
	if os.Getenv("CURATEBRR_PLAYS_PERF") == "" {
		t.Skip("set CURATEBRR_PLAYS_PERF=1 to run the 100,000-play latency gate")
	}
	const total, rounds = 100_000, 60
	db := perfStore(t, total)
	now := time.Now().UTC()
	viewers, err := db.WatchViewers(t.Context())
	require.NoError(t, err)
	require.NotEmpty(t, viewers)
	// Every track artist is known to Lidarr, so each page also pays for its artist links.
	ids := map[string]string{}
	for i := range 300 {
		ids[fmt.Sprintf("artist %d", i)] = fmt.Sprintf("mbid-%d", i)
	}
	router, err := api.NewRouter(auth.New(db, false), nil, api.WithPlays(db, &fakeArtists{ids: ids}))
	require.NoError(t, err)
	call := func(query string) (time.Duration, []byte) {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/plays"+query, nil)
		req.Header.Set("X-API-Key", "perf-key")
		w := httptest.NewRecorder()
		began := time.Now()
		router.ServeHTTP(w, req)
		elapsed := time.Since(began)
		require.Equal(t, http.StatusOK, w.Code, query+": "+w.Body.String())
		return elapsed, w.Body.Bytes()
	}
	siloViewer := viewers[slices.IndexFunc(viewers, func(v store.WatchViewer) bool { return v.ServerKind == "silo" && v.Name == "Viewer 1" })]
	month := now.AddDate(0, 0, -30).Format(time.RFC3339)
	filters := map[string]string{
		"none":         "",
		"viewer":       "viewer=" + strconv.FormatInt(viewers[0].ID, 10),
		"server":       "server=plex",
		"type":         "type=movie",
		"type-track":   "type=track",
		"range-30d":    "from=" + month,
		"title-movie":  "title=movie:41",
		"title-series": "title=series:42",
		"title-artist": "title=artist:mbid-3",
		"search":       "q=title%2012",
		"search-every": "q=title",
		"search-rare":  "q=title%202999",
		"search-none":  "q=zzzz",
		"short-shown":  "short=show",
		"combined":     "viewer=" + strconv.FormatInt(siloViewer.ID, 10) + "&server=silo&type=episode&from=" + month,
		"person":       "person=" + strconv.FormatInt(*siloViewer.PersonID, 10),
	}
	type result struct {
		Filter string  `json:"filter"`
		Page   int     `json:"page"`
		Plays  int     `json:"plays"`
		P50    float64 `json:"p50Ms"`
		P95    float64 `json:"p95Ms"`
	}
	var results []result
	for _, name := range slices.Sorted(maps.Keys(filters)) {
		query := "?tz=America%2FChicago&limit=50"
		if filters[name] != "" {
			query += "&" + filters[name]
		}
		_, body := call(query)
		var first struct {
			Items      []store.Play `json:"items"`
			NextCursor *string      `json:"nextCursor"`
		}
		require.NoError(t, json.Unmarshal(body, &first))
		require.Equal(t, name == "search-none", len(first.Items) == 0, name)
		pages := []string{query}
		if first.NextCursor != nil {
			pages = append(pages, query+"&before="+*first.NextCursor)
		}
		for page, q := range pages {
			samples := make([]time.Duration, rounds)
			for i := range rounds {
				samples[i], _ = call(q)
			}
			slices.Sort(samples)
			ms := func(d time.Duration) float64 { return float64(d.Microseconds()) / 1000 }
			r := result{Filter: name, Page: page + 1, Plays: len(first.Items), P50: ms(samples[rounds/2]), P95: ms(samples[rounds*95/100])}
			results = append(results, r)
			t.Logf("%-13s page %d  p50 %6.2f ms  p95 %6.2f ms", r.Filter, r.Page, r.P50, r.P95)
		}
	}
	if file := os.Getenv("CURATEBRR_PLAYS_PERF_REPORT"); file != "" {
		data, err := json.Marshal(map[string]any{"plays": total, "rounds": rounds, "gateMs": 100, "results": results})
		require.NoError(t, err)
		require.NoError(t, os.MkdirAll(filepath.Dir(file), 0o750)) //nolint:gosec // The operator names the report file for this opt-in gate.
		require.NoError(t, os.WriteFile(file, data, 0o600))        //nolint:gosec // The operator names the report file for this opt-in gate.
	}
	for _, r := range results {
		require.LessOrEqual(t, r.P95, 100.0, "%s page %d p95", r.Filter, r.Page)
	}
}
