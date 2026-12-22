// SPDX-License-Identifier: GPL-2.0-or-later

package api_test

import (
	"encoding/json/v2"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/api"
	"github.com/curatebrr/curatebrr/internal/auth"
	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
)

// TestHomeReadsLatency is the Home performance gate: on 100,000 stored plays, the reads Home's
// first paint makes against plays, sent together as the browser sends them, must all answer
// within 300 ms at p95, at Month (the default) and at Week. Streams and discovery read no plays.
// When the host's load average is above its core count, wall time measures the contention,
// so the verdict is INCONCLUSIVE and the gate applies to the process CPU time per round.
// It runs only with CURATEBRR_HOME_PERF set; CURATEBRR_HOME_PERF_REPORT names a JSON report file.
func TestHomeReadsLatency(t *testing.T) {
	if os.Getenv("CURATEBRR_HOME_PERF") == "" {
		t.Skip("set CURATEBRR_HOME_PERF=1 to run the 100,000-play Home latency gate")
	}
	const total, rounds, gateMs = 100_000, 40, 300.0
	db := perfStore(t, total)
	// Every played movie and series is in an arr with a stored poster, so each recent play pays
	// the poster lookup.
	for kind, count := range map[string]int{"radarr": 1500, "sonarr": 400} {
		source, err := db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Requests: true, Refreshes: true}, Kind: kind, URL: "http://" + kind}, "arr-token")
		require.NoError(t, err)
		titles := make([]store.ArrTitle, 0, count)
		for i := 1; i <= count; i++ {
			external := map[string]string{"radarr": "tmdb:", "sonarr": "tvdb:"}[kind] + strconv.Itoa(i)
			folder := "/media/" + kind + "/" + strconv.Itoa(i)
			titles = append(titles, store.ArrTitle{ID: int64(i), Key: folder, Name: external, Path: folder, ExternalID: external,
				PosterURL: "https://image.tmdb.org/t/p/w342/" + strconv.Itoa(i) + ".jpg", Files: []store.ArrFile{}})
		}
		require.NoError(t, db.SaveArrPoll(t.Context(), source, time.Now(), nil, titles, true))
	}
	ids := map[string]string{}
	for i := range 300 {
		ids[fmt.Sprintf("artist %d", i)] = fmt.Sprintf("mbid-%d", i)
	}
	artists := &fakeArtists{ids: ids}
	router, err := api.NewRouter(auth.New(db, false), nil,
		api.WithWatchStats(db, artists, zerolog.Nop()), api.WithPlays(db, artists))
	require.NoError(t, err)
	call := func(query string) []byte {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, query, nil)
		req.Header.Set("X-API-Key", "perf-key")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		require.Equal(t, http.StatusOK, w.Code, query+": "+w.Body.String())
		return w.Body.Bytes()
	}
	cpu := func() time.Duration {
		var usage syscall.Rusage
		require.NoError(t, syscall.Getrusage(syscall.RUSAGE_SELF, &usage))
		return time.Duration(usage.Utime.Nano() + usage.Stime.Nano())
	}
	load := func() float64 {
		data, err := os.ReadFile("/proc/loadavg")
		if err != nil {
			return 0
		}
		value, _ := strconv.ParseFloat(strings.Fields(string(data))[0], 64)
		return value
	}
	type result struct {
		Period string   `json:"period"`
		Reads  []string `json:"reads"`
		P50    float64  `json:"p50Ms"`
		P95    float64  `json:"p95Ms"`
		CPUP95 float64  `json:"cpuP95Ms"`
		Load   float64  `json:"load1"`
		GateMs float64  `json:"gateMs"`
	}
	results := make([]result, 0, 2)
	for _, period := range []string{"30d", "7d"} {
		reads := []string{
			"/api/stats/watch?tz=America%2FChicago&period=" + period,
			"/api/plays?tz=America%2FChicago&limit=8",
		}
		var first struct {
			Plays int `json:"plays"`
		}
		require.NoError(t, json.Unmarshal(call(reads[0]), &first))
		require.Positive(t, first.Plays, reads[0])
		var recent struct {
			Items []map[string]any `json:"items"`
		}
		require.NoError(t, json.Unmarshal(call(reads[1]), &recent))
		require.Len(t, recent.Items, 8)
		posters := 0
		for _, item := range recent.Items {
			if item["posterUrl"] != nil {
				posters++
			}
		}
		require.Positive(t, posters, "recent plays carry their arr posters")
		walls, cpus := make([]time.Duration, rounds), make([]time.Duration, rounds)
		for i := range rounds {
			began, used := time.Now(), cpu()
			var wg sync.WaitGroup
			for _, read := range reads {
				wg.Go(func() { call(read) })
			}
			wg.Wait()
			walls[i], cpus[i] = time.Since(began), cpu()-used
		}
		slices.Sort(walls)
		slices.Sort(cpus)
		ms := func(d time.Duration) float64 { return float64(d.Microseconds()) / 1000 }
		r := result{
			Period: period, Reads: reads, P50: ms(walls[rounds/2]), P95: ms(walls[rounds*95/100]),
			CPUP95: ms(cpus[rounds*95/100]), Load: load(), GateMs: gateMs,
		}
		results = append(results, r)
		t.Logf("%-4s plays %6d  p50 %6.2f ms  p95 %6.2f ms  cpu p95 %6.2f ms  load %.2f", period, first.Plays, r.P50, r.P95, r.CPUP95, r.Load)
	}
	if file := os.Getenv("CURATEBRR_HOME_PERF_REPORT"); file != "" {
		data, err := json.Marshal(map[string]any{"plays": total, "rounds": rounds, "cores": runtime.NumCPU(), "results": results})
		require.NoError(t, err)
		require.NoError(t, os.MkdirAll(filepath.Dir(file), 0o750)) //nolint:gosec // The operator names the report file for this opt-in gate.
		require.NoError(t, os.WriteFile(file, data, 0o600))        //nolint:gosec // The operator names the report file for this opt-in gate.
	}
	for _, r := range results {
		if r.Load > float64(runtime.NumCPU()) {
			t.Logf("INCONCLUSIVE %s: load %.2f above %d cores, wall p95 %.2f ms", r.Period, r.Load, runtime.NumCPU(), r.P95)
			require.LessOrEqual(t, r.CPUP95, r.GateMs, "%s CPU p95", r.Period)
			continue
		}
		require.LessOrEqual(t, r.P95, r.GateMs, "%s p95", r.Period)
	}
}
