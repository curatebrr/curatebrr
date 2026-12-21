// SPDX-License-Identifier: GPL-2.0-or-later

package api

import (
	"encoding/json/v2"
	"net/http"
	"net/url"
	"slices"
	"time"

	"github.com/rs/zerolog"

	"github.com/curatebrr/curatebrr/internal/store"
)

// WithWatchStats mounts Watch stats behind the shared API authentication check.
func WithWatchStats(db *store.Store, artists Artists, log zerolog.Logger) Option {
	return func(options *routerOptions) {
		options.watchStats = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Cache-Control", "no-store")
			query, problem := statsQuery(r.URL.Query())
			if problem != "" {
				w.WriteHeader(http.StatusBadRequest)
				_ = json.MarshalWrite(w, map[string]string{"error": problem})
				return
			}
			stats, err := db.WatchStats(r.Context(), query)
			if err != nil {
				log.Error().Err(err).Str("period", query.Period).Msg("Watch stats unavailable")
				http.Error(w, `{"error":"Watch stats unavailable"}`, http.StatusInternalServerError)
				return
			}
			var ids map[string]string
			resolve := func(titles []store.StatsTitle) {
				for i, t := range titles {
					titles[i].ArtistID = artistID(r.Context(), artists, &ids, t.MediaType, t.Name)
				}
			}
			resolve(stats.TopTitles)
			resolve(stats.Leaderboards.Played["track"])
			resolve(stats.Leaderboards.Popular["track"])
			_ = json.MarshalWrite(w, stats)
		})
	}
}

// statsQuery parses the Watch stats scope; a non-empty problem is the client's error.
func statsQuery(values url.Values) (store.StatsQuery, string) {
	query := store.StatsQuery{Period: "30d", Show: "plays", SplitBy: "none", Location: time.UTC}
	for _, choice := range []struct {
		name, problem string
		options       []string
		target        *string
	}{
		{"period", "Invalid period; use 7d, 30d, 90d, 1y or all", store.StatsPeriods, &query.Period},
		{"type", "Invalid type; use movie, episode, track or other", playMediaTypes, &query.MediaType},
		{"group", "Invalid group; use day, week or month", []string{"day", "week", "month"}, &query.GroupBy},
		{"show", "Invalid show; use plays or hours", []string{"plays", "hours"}, &query.Show},
		{"split", "Invalid split; use none, type, server or viewer", store.StatsSplits, &query.SplitBy},
	} {
		if value := values.Get(choice.name); value != "" {
			if !slices.Contains(choice.options, value) {
				return query, choice.problem
			}
			*choice.target = value
		}
	}
	var problem string
	if query.ViewerID, query.PersonID, problem = viewerOrPerson(values); problem != "" {
		return query, problem
	}
	if value := values.Get("tz"); value != "" {
		location, err := time.LoadLocation(value)
		if err != nil || value == "Local" {
			return query, "Invalid tz; use an IANA time zone"
		}
		query.Location = location
	}
	return query, ""
}
