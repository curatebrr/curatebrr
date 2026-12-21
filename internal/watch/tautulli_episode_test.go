// SPDX-License-Identifier: GPL-2.0-or-later

package watch

import (
	"encoding/json/v2"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/plex"
)

func episodeRow(id int, key, guid string) map[string]any {
	row := repairRow(id)
	row["rating_key"], row["guid"], row["media_type"] = key, guid, "episode"
	row["parent_media_index"], row["media_index"] = 1, id
	return row
}

type episodeMetadata struct {
	unsolicited []plex.WatchItem
	failedKey   string
}

func episodeRig(t *testing.T, items map[string]plex.WatchItem, showStatus *int, batches *[][]string, options ...episodeMetadata) *repairRig {
	t.Helper()
	r := newRepairRig(t)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		var body any
		switch {
		case req.URL.Path == "/identity":
			body = map[string]any{"machineIdentifier": "machine"}
		case strings.HasPrefix(req.URL.Path, "/library/metadata/"):
			keys := strings.Split(strings.TrimPrefix(req.URL.Path, "/library/metadata/"), ",")
			*batches = append(*batches, keys)
			assert.LessOrEqual(t, len(keys), 500)
			metadata := []plex.WatchItem{}
			for _, key := range keys {
				item, ok := items[key]
				if !ok {
					continue
				}
				if item.Type == "show" && *showStatus != 200 {
					w.WriteHeader(*showStatus)
					return
				}
				metadata = append(metadata, item)
			}
			for _, option := range options {
				if slices.Contains(keys, option.failedKey) {
					w.WriteHeader(http.StatusInternalServerError)
					return
				}
				if len(metadata) > 0 && metadata[0].Type == "episode" {
					metadata = append(metadata, option.unsolicited...)
				}
			}
			body = map[string]any{"Metadata": metadata}
		case req.URL.Path == "/status/sessions/history/all":
			body = map[string]any{"size": len(r.views), "totalSize": len(r.views), "Metadata": r.views}
		default:
			t.Errorf("unexpected Plex request %s", req.URL)
			w.WriteHeader(404)
			return
		}
		assert.NoError(t, json.MarshalWrite(w, map[string]any{"MediaContainer": body}))
	}))
	t.Cleanup(upstream.Close)
	r.plex.URL = upstream.URL
	var err error
	r.plex, err = r.db.UpdateConnection(t.Context(), r.plex, nil)
	require.NoError(t, err)
	return r
}

func modernEpisode(key, show string, episode int64) plex.WatchItem {
	return plex.WatchItem{RatingKey: key, Type: "episode", GUID: "plex://episode/5ea3e26f", GrandparentRatingKey: show, ParentIndex: new(int64(1)), Index: new(episode)}
}

func TestTautulliEpisodeSeriesIdentity(t *testing.T) {
	for _, scenario := range []string{"show TVDB", "show failure", "no show TVDB"} {
		t.Run(scenario, func(t *testing.T) {
			status := 200
			show := plex.WatchItem{RatingKey: "3000", Type: "show", GUIDs: []struct {
				ID string `json:"id"`
			}{{ID: "tvdb://393189"}}}
			if scenario == "show failure" {
				status = 500
			}
			if scenario == "no show TVDB" {
				show.GUIDs = nil
			}
			items := map[string]plex.WatchItem{"2001": modernEpisode("2001", "3000", 1), "3000": show}
			var batches [][]string
			r := episodeRig(t, items, &status, &batches)
			r.rows = []any{episodeRow(1, "2001", "plex://episode/5ea3e26f")}
			require.NoError(t, r.run(t))
			plays := r.plays(t)
			require.Len(t, plays, 1)
			if scenario == "show TVDB" {
				require.Equal(t, new(int64(393189)), plays[0].TVDBID)
			} else {
				require.Nil(t, plays[0].TVDBID)
			}
			require.Equal(t, [][]string{{"2001"}, {"3000"}}, batches)
			state, err := r.db.TautulliImport(t.Context(), r.source.ID)
			require.NoError(t, err)
			require.Equal(t, "done", state.Status)
			require.Equal(t, 1, state.Imported)
		})
	}
}

func TestTautulliEpisodeRunAgainRepairsSeriesSummary(t *testing.T) {
	status := 200
	items := map[string]plex.WatchItem{
		"2001": modernEpisode("2001", "3000", 1),
		"2002": {RatingKey: "2002", Type: "episode", GUID: "com.plexapp.agents.thetvdb://393189/1/2", GrandparentRatingKey: "3000"},
		"3000": {RatingKey: "3000", Type: "show"},
	}
	var batches [][]string
	r := episodeRig(t, items, &status, &batches)
	r.rows = []any{episodeRow(1, "2001", "plex://episode/5ea3e26f"), episodeRow(2, "2002", "com.plexapp.agents.thetvdb://393189/1/2")}
	r.views = []any{map[string]any{"ratingKey": "2001", "accountID": 42, "viewedAt": 1700000150}, map[string]any{"ratingKey": "2002", "accountID": 42, "viewedAt": 1700000250}}
	require.NoError(t, r.run(t))
	original := r.plays(t)
	require.Len(t, original, 2)
	require.Nil(t, original[1].TVDBID)
	summary, err := r.db.SeriesRequestWatch(t.Context(), 393189, []int{1}, 2)
	require.NoError(t, err)
	require.Equal(t, 1, summary.Watched)
	items["3000"] = plex.WatchItem{RatingKey: "3000", Type: "show", GUID: "tvdb://393189"}
	require.NoError(t, r.run(t))
	updated := r.plays(t)
	require.Len(t, updated, 2)
	for i, p := range updated {
		require.Equal(t, original[i].ID, p.ID)
		require.Equal(t, new(int64(393189)), p.TVDBID)
	}
	summary, err = r.db.SeriesRequestWatch(t.Context(), 393189, []int{1}, 2)
	require.NoError(t, err)
	require.Equal(t, 2, summary.Watched)
	state, err := r.db.TautulliImport(t.Context(), r.source.ID)
	require.NoError(t, err)
	require.Zero(t, state.Imported)
	require.Equal(t, 2, state.Existing)
	require.Equal(t, 2, state.CompletedTrue)
	items["3000"] = plex.WatchItem{RatingKey: "3000", Type: "show", GUID: "tvdb://393190"}
	require.NoError(t, r.run(t))
	require.Equal(t, new(int64(393190)), r.plays(t)[1].TVDBID)
	status = 500
	r.rows[0].(map[string]any)["guid"] = "com.plexapp.agents.thetvdb://999/1/1"
	require.NoError(t, r.run(t))
	retained := r.plays(t)
	require.Equal(t, new(int64(393190)), retained[1].TVDBID)
	require.Equal(t, new(int64(393189)), retained[0].TVDBID)
}

func TestTautulliEpisodeShowBatchBounds(t *testing.T) {
	for _, shows := range []int{500, 501, 1000} {
		t.Run(strconv.Itoa(shows), func(t *testing.T) {
			items := map[string]plex.WatchItem{}
			status := 200
			var batches [][]string
			r := episodeRig(t, items, &status, &batches)
			for i := range 1000 {
				key, show := strconv.Itoa(2000+i), strconv.Itoa(4000+i%shows)
				items[key] = modernEpisode(key, show, int64(i+1))
				items[show] = plex.WatchItem{RatingKey: show, Type: "show", GUID: fmt.Sprintf("tvdb://%d", 393189+i%shows)}
				r.rows = append(r.rows, episodeRow(i+1, key, "plex://episode/5ea3e26f"))
			}
			require.NoError(t, r.run(t))
			require.Len(t, r.plays(t), 1000)
			require.Len(t, batches, 2+(shows+499)/500)
			found := map[string]bool{}
			for _, batch := range batches[2:] {
				for _, key := range batch {
					require.False(t, found[key])
					found[key] = true
				}
			}
			require.Len(t, found, shows)
		})
	}
}

func TestTautulliLegacyEpisodeNeedsNoShowRead(t *testing.T) {
	status := 200
	items := map[string]plex.WatchItem{"2002": {RatingKey: "2002", Type: "episode", GUID: "com.plexapp.agents.thetvdb://393189/1/2", GrandparentRatingKey: "3000"}, "100": {RatingKey: "100", Type: "movie", GUID: "tmdb://7"}}
	var batches [][]string
	r := episodeRig(t, items, &status, &batches)
	r.rows = []any{episodeRow(2, "2002", "com.plexapp.agents.thetvdb://393189/1/2"), repairRow(3)}
	require.NoError(t, r.run(t))
	require.Len(t, batches, 1)
	require.ElementsMatch(t, []string{"100", "2002"}, batches[0])
	plays := r.plays(t)
	require.Equal(t, new(int64(393189)), plays[1].TVDBID)
	require.Equal(t, new(int64(7)), plays[0].TMDBID)
}

func TestTautulliLegacySiblingKeepsItsOwnSeriesID(t *testing.T) {
	status := 200
	items := map[string]plex.WatchItem{
		"2001": modernEpisode("2001", "3000", 1),
		"2002": {RatingKey: "2002", Type: "episode", GUID: "com.plexapp.agents.thetvdb://111/1/2", GrandparentRatingKey: "3000"},
		"3000": {RatingKey: "3000", Type: "show", GUID: "tvdb://222"},
	}
	var batches [][]string
	r := episodeRig(t, items, &status, &batches)
	r.rows = []any{episodeRow(1, "2001", "plex://episode/5ea3e26f"), episodeRow(2, "2002", items["2002"].GUID)}
	require.NoError(t, r.run(t))
	plays := r.plays(t)
	require.Len(t, plays, 2)
	require.Equal(t, new(int64(111)), plays[0].TVDBID)
	require.Equal(t, new(int64(222)), plays[1].TVDBID)
}

func TestTautulliUnrequestedEpisodesCannotExpandShowBudget(t *testing.T) {
	status := 200
	items := map[string]plex.WatchItem{
		"2001": modernEpisode("2001", "3000", 1),
		"3000": {RatingKey: "3000", Type: "show", GUID: "tvdb://393189"},
	}
	unsolicited := make([]plex.WatchItem, 0, 1001)
	for i := range 1001 {
		unsolicited = append(unsolicited, modernEpisode(strconv.Itoa(5000+i), strconv.Itoa(7000+i), 1))
	}
	var batches [][]string
	r := episodeRig(t, items, &status, &batches, episodeMetadata{unsolicited: unsolicited})
	r.rows = []any{episodeRow(1, "2001", "plex://episode/5ea3e26f")}
	require.NoError(t, r.run(t))
	require.Len(t, batches, 2)
	require.Equal(t, []string{"3000"}, batches[1])
	plays := r.plays(t)
	require.Len(t, plays, 1)
	require.Equal(t, new(int64(393189)), plays[0].TVDBID)
}

func TestTautulliShowBatchFailureKeepsOtherBatches(t *testing.T) {
	for _, failedKey := range []string{"4000", "4500"} {
		t.Run(failedKey, func(t *testing.T) {
			status := 200
			items := map[string]plex.WatchItem{}
			var batches [][]string
			r := episodeRig(t, items, &status, &batches, episodeMetadata{failedKey: failedKey})
			for i := range 501 {
				key, show := strconv.Itoa(2000+i), strconv.Itoa(4000+i)
				items[key] = modernEpisode(key, show, int64(i+1))
				items[show] = plex.WatchItem{RatingKey: show, Type: "show", GUID: "tvdb://393189"}
				r.rows = append(r.rows, episodeRow(i+1, key, "plex://episode/5ea3e26f"))
			}
			require.NoError(t, r.run(t))
			plays := r.plays(t)
			require.Len(t, plays, 501)
			filled := 0
			for _, p := range plays {
				if p.TVDBID != nil {
					require.Equal(t, int64(393189), *p.TVDBID)
					filled++
				}
			}
			if failedKey == "4000" {
				require.Equal(t, 1, filled)
			} else {
				require.Equal(t, 500, filled)
			}
			require.Len(t, batches, 4)
			state, err := r.db.TautulliImport(t.Context(), r.source.ID)
			require.NoError(t, err)
			require.Equal(t, "done", state.Status)
			require.Equal(t, 501, state.Imported)
		})
	}
}
