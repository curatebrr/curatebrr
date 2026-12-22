// SPDX-License-Identifier: GPL-2.0-or-later

package api_test

import (
	"database/sql"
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
	"syscall"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/api"
	"github.com/curatebrr/curatebrr/internal/auth"
	"github.com/curatebrr/curatebrr/internal/store"
	"github.com/curatebrr/curatebrr/internal/store/storetest"
)

// TestWatchStatsLatency is the Watch stats performance gate: on 100,000 stored plays, every
// period with every split, in plays and in hours, must answer within 200 ms at p95, and
// 1 year and All time within 300 ms.
// When the host's load average is above its core count, wall time measures the contention,
// so the verdict is INCONCLUSIVE and the gate applies to the process CPU time per request.
// It runs only with CURATEBRR_STATS_PERF set; CURATEBRR_STATS_PERF_REPORT names a JSON report file.
func TestWatchStatsLatency(t *testing.T) {
	if os.Getenv("CURATEBRR_STATS_PERF") == "" {
		t.Skip("set CURATEBRR_STATS_PERF=1 to run the 100,000-play Watch stats latency gate")
	}
	const total, rounds = 100_000, 40
	db := perfStore(t, total)
	people, err := db.People(t.Context())
	require.NoError(t, err)
	person := people[0].ID
	ids := map[string]string{}
	for i := range 300 {
		ids[fmt.Sprintf("artist %d", i)] = fmt.Sprintf("mbid-%d", i)
	}
	router, err := api.NewRouter(auth.New(db, false), nil, api.WithWatchStats(db, &fakeArtists{ids: ids}, zerolog.Nop()))
	require.NoError(t, err)
	cpu := func() time.Duration {
		var usage syscall.Rusage
		require.NoError(t, syscall.Getrusage(syscall.RUSAGE_SELF, &usage))
		return time.Duration(usage.Utime.Nano() + usage.Stime.Nano())
	}
	call := func(query string) (time.Duration, time.Duration, []byte) {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/stats/watch"+query, nil)
		req.Header.Set("X-API-Key", "perf-key")
		w := httptest.NewRecorder()
		began, used := time.Now(), cpu()
		router.ServeHTTP(w, req)
		elapsed, spent := time.Since(began), cpu()-used
		require.Equal(t, http.StatusOK, w.Code, query+": "+w.Body.String())
		return elapsed, spent, w.Body.Bytes()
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
		Query  string  `json:"query"`
		Plays  int     `json:"plays"`
		P50    float64 `json:"p50Ms"`
		P95    float64 `json:"p95Ms"`
		CPUP50 float64 `json:"cpuP50Ms"`
		CPUP95 float64 `json:"cpuP95Ms"`
		Load   float64 `json:"load1"`
		GateMs float64 `json:"gateMs"`
	}
	results := make([]result, 0, 40)
	for _, period := range []string{"7d", "30d", "90d", "1y", "all"} {
		gate := 200.0
		if period == "1y" || period == "all" {
			gate = 300
		}
		for _, split := range []string{"none", "type", "server", "viewer", "person"} {
			for _, show := range []string{"plays", "hours"} {
				query := "?tz=America%2FChicago&period=" + period + "&split=" + split + "&show=" + show
				if split == "person" {
					// A person's plays, split by media server: Viewer 1 on Plex and on Silo.
					query = "?tz=America%2FChicago&period=" + period + "&person=" + strconv.FormatInt(person, 10) + "&split=server&show=" + show
				}
				_, _, body := call(query)
				var first struct {
					Plays   int    `json:"plays"`
					SplitBy string `json:"splitBy"`
				}
				require.NoError(t, json.Unmarshal(body, &first))
				require.Positive(t, first.Plays, query)
				require.Equal(t, strings.Replace(split, "person", "server", 1), first.SplitBy, query)
				walls, cpus := make([]time.Duration, rounds), make([]time.Duration, rounds)
				for i := range rounds {
					walls[i], cpus[i], _ = call(query)
				}
				slices.Sort(walls)
				slices.Sort(cpus)
				ms := func(d time.Duration) float64 { return float64(d.Microseconds()) / 1000 }
				r := result{
					Query: query, Plays: first.Plays, P50: ms(walls[rounds/2]), P95: ms(walls[rounds*95/100]),
					CPUP50: ms(cpus[rounds/2]), CPUP95: ms(cpus[rounds*95/100]), Load: load(), GateMs: gate,
				}
				results = append(results, r)
				t.Logf("%-6s %-7s %-6s plays %6d  p95 %6.2f ms  cpu p95 %6.2f ms  load %.2f", period, split, show, r.Plays, r.P95, r.CPUP95, r.Load)
			}
		}
	}
	if file := os.Getenv("CURATEBRR_STATS_PERF_REPORT"); file != "" {
		data, err := json.Marshal(map[string]any{"plays": total, "rounds": rounds, "cores": runtime.NumCPU(), "results": results})
		require.NoError(t, err)
		require.NoError(t, os.MkdirAll(filepath.Dir(file), 0o750)) //nolint:gosec // The operator names the report file for this opt-in gate.
		require.NoError(t, os.WriteFile(file, data, 0o600))        //nolint:gosec // The operator names the report file for this opt-in gate.
	}
	for _, r := range results {
		if r.Load > float64(runtime.NumCPU()) {
			t.Logf("INCONCLUSIVE %s: load %.2f above %d cores, wall p95 %.2f ms", r.Query, r.Load, runtime.NumCPU(), r.P95)
			require.LessOrEqual(t, r.CPUP95, r.GateMs, "%s CPU p95", r.Query)
			continue
		}
		require.LessOrEqual(t, r.P95, r.GateMs, "%s p95", r.Query)
	}
}

// TestRecorderWriteDuringWatchStats measures how long a recorder play write waits while an
// All time Watch stats request runs on 100,000 plays. The store has one connection, so the
// write waits for the request's read. It runs only with CURATEBRR_STATS_PERF set and fails
// when a write waits longer than the recorder's 10 s poll interval.
func TestRecorderWriteDuringWatchStats(t *testing.T) {
	if os.Getenv("CURATEBRR_STATS_PERF") == "" {
		t.Skip("set CURATEBRR_STATS_PERF=1 to measure recorder writes during Watch stats")
	}
	const rounds = 20
	db := perfStore(t, 100_000)
	router, err := api.NewRouter(auth.New(db, false), nil, api.WithWatchStats(db, &fakeArtists{}, zerolog.Nop()))
	require.NoError(t, err)
	connections, err := db.Connections(t.Context())
	require.NoError(t, err)
	plex := connections[slices.IndexFunc(connections, func(c store.Connection) bool { return c.Kind == "plex" })]
	waits, requests := make([]time.Duration, rounds), make([]time.Duration, rounds)
	for i := range rounds {
		type answer struct {
			code    int
			body    string
			elapsed time.Duration
		}
		done := make(chan answer)
		go func() {
			req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/stats/watch?tz=America%2FChicago&period=all", nil)
			req.Header.Set("X-API-Key", "perf-key")
			w := httptest.NewRecorder()
			began := time.Now()
			router.ServeHTTP(w, req)
			done <- answer{w.Code, w.Body.String(), time.Since(began)}
		}()
		time.Sleep(5 * time.Millisecond)
		ended := time.Now().UTC()
		play := store.ViewerPlay{Viewer: store.Viewer{NativeID: "1", Name: "Viewer 1"}, Play: store.Play{
			ServerKind: "plex", ServerID: "plex-server", NativeID: fmt.Sprintf("write-%d", i), Source: "recorder", MediaType: new("movie"),
			Title: new("Written"), StartedAt: ended.Add(-time.Hour).Format(store.WatchTimeFormat), EndedAt: ended.Format(store.WatchTimeFormat),
		}}
		began := time.Now()
		require.NoError(t, db.SavePlexPoll(t.Context(), plex, "plex-server", plex.ID, nil, []store.ViewerPlay{play}))
		waits[i] = time.Since(began)
		stats := <-done
		require.Equal(t, http.StatusOK, stats.code, stats.body)
		requests[i] = stats.elapsed
	}
	slices.Sort(waits)
	slices.Sort(requests)
	t.Logf("recorder write during All time stats: p50 %v, max %v; stats request p50 %v, max %v",
		waits[rounds/2], waits[rounds-1], requests[rounds/2], requests[rounds-1])
	require.Less(t, waits[rounds-1], 10*time.Second)
}

// TestOpenSyncsPlayTimes times store.Open on 100,000 plays, with every play's integer times
// in step and with none set, as on the first start after migration 0036. It runs only with
// CURATEBRR_STATS_PERF set and fails when a start with the times in step takes a second.
func TestOpenSyncsPlayTimes(t *testing.T) {
	if os.Getenv("CURATEBRR_STATS_PERF") == "" {
		t.Skip("set CURATEBRR_STATS_PERF=1 to time store.Open on 100,000 plays")
	}
	path := filepath.Join(t.TempDir(), "plays.db")
	t.Setenv("CURATEBRR_PLAYS_PERF_DB", path)
	perfStore(t, 100_000)
	open := func() time.Duration {
		began := time.Now()
		db, err := storetest.Open(t.Context(), path)
		elapsed := time.Since(began)
		require.NoError(t, err)
		require.NoError(t, db.Close())
		return elapsed
	}
	inStep := open()
	raw, err := sql.Open("sqlite", "file:"+path)
	require.NoError(t, err)
	_, err = raw.ExecContext(t.Context(), `UPDATE watch_plays SET started_unix = NULL, ended_unix = NULL`)
	require.NoError(t, err)
	require.NoError(t, raw.Close())
	unset := open()
	t.Logf("store.Open on 100,000 plays: %v with times in step, %v with none set", inStep, unset)
	require.Less(t, inStep, time.Second)
}
