// SPDX-License-Identifier: GPL-2.0-or-later

package store

import (
	"context"
	"encoding/json"
)

// RequestWatch summarizes completed plays across media servers, or is absent when none match.
type RequestWatch struct {
	Watched    int    `json:"watched"`
	Total      *int   `json:"total,omitempty"`
	Viewers    int    `json:"viewers"`
	ViewerName string `json:"viewerName"`
	EndedAt    string `json:"endedAt"`
}

// MovieRequestWatch reads movie completion and the most recent viewer without changing acquisition evidence.
func (s *Store) MovieRequestWatch(ctx context.Context, tmdbID int64) (*RequestWatch, error) {
	summaries, err := s.requestWatches(ctx, `SELECT '' AS id,? AS identity,1 AS total,'[]' AS seasons`, []any{tmdbID}, false)
	return summaries[""], err
}

// SeriesRequestWatch counts distinct completed episodes within the requested seasons.
func (s *Store) SeriesRequestWatch(ctx context.Context, tvdbID int64, seasons []int, total int) (*RequestWatch, error) {
	if len(seasons) == 0 {
		return nil, nil
	}
	scope, err := json.Marshal(seasons)
	if err != nil {
		return nil, err
	}
	summaries, err := s.requestWatches(ctx, `SELECT '' AS id,? AS identity,? AS total,? AS seasons`, []any{tvdbID, total, string(scope)}, true)
	return summaries[""], err
}

// OwnerRequestWatches batches movie and series summaries in two indexed reads.
func (s *Store) OwnerRequestWatches(ctx context.Context, owner string) (map[string]*RequestWatch, error) {
	movies, err := s.requestWatches(ctx, `SELECT id,tmdb_id AS identity,1 AS total,'[]' AS seasons FROM requests WHERE owner_id=?`, []any{owner}, false)
	if err != nil {
		return nil, err
	}
	series, err := s.requestWatches(ctx, `SELECT id,tvdb_id AS identity,COALESCE(json_extract(progress,'$.total'),0) AS total,seasons FROM series_requests WHERE owner_id=?`, []any{owner}, true)
	if err != nil {
		return nil, err
	}
	for id, summary := range series {
		movies[id] = summary
	}
	return movies, nil
}

// Seek distinct viewers and episode pairs through indexes, skipping repeat plays.
func (s *Store) requestWatches(ctx context.Context, requested string, args []any, series bool) (map[string]*RequestWatch, error) {
	identity := "tmdb_id"
	scope := " AND " + eligiblePlay
	episodes := ""
	watched := "1"
	episodeJoin := ""
	if series {
		identity = "tvdb_id"
		scope += ` AND p.season_number IS NOT NULL AND p.episode_number IS NOT NULL AND p.season_number IN (SELECT value FROM json_each(r.seasons))`
		episodes = `,episodes(request_id,identity,seasons,total,season,episode,watched) AS (
 SELECT r.id,r.identity,r.seasons,r.total,p.season_number,p.episode_number,1
 FROM requested r JOIN watch_plays p ON p.id=(SELECT p.id FROM watch_plays p WHERE p.tvdb_id=r.identity AND p.completed=TRUE` + scope + ` ORDER BY p.season_number,p.episode_number LIMIT 1)
 UNION ALL
 SELECT r.request_id,r.identity,r.seasons,r.total,p.season_number,p.episode_number,r.watched+1
 FROM episodes r JOIN watch_plays p ON p.id=(SELECT p.id FROM watch_plays p WHERE p.tvdb_id=r.identity AND p.completed=TRUE` + scope + ` AND (p.season_number,p.episode_number)>(r.season,r.episode) ORDER BY p.season_number,p.episode_number LIMIT 1)
 WHERE r.total<=0 OR r.watched<r.total),
 episode_counts AS (SELECT request_id,MAX(watched) AS watched FROM episodes GROUP BY request_id)`
		watched = "e.watched"
		episodeJoin = " JOIN episode_counts e ON e.request_id=r.id"
	}
	rows, err := s.db.QueryContext(ctx, `WITH RECURSIVE requested AS MATERIALIZED (`+requested+`),
 viewer_ids(request_id,identity,seasons,viewer_id) AS (
 SELECT r.id,r.identity,r.seasons,(SELECT MIN(p.viewer_id) FROM watch_plays p WHERE p.`+identity+`=r.identity AND p.completed=TRUE`+scope+`) FROM requested r
 UNION ALL
 SELECT r.request_id,r.identity,r.seasons,(SELECT MIN(p.viewer_id) FROM watch_plays p WHERE p.`+identity+`=r.identity AND p.completed=TRUE`+scope+` AND p.viewer_id>r.viewer_id)
 FROM viewer_ids r WHERE r.viewer_id IS NOT NULL),
 viewer_counts AS (SELECT request_id,COUNT(viewer_id) AS viewers FROM viewer_ids GROUP BY request_id HAVING COUNT(viewer_id)>0)`+episodes+`
 SELECT r.id,`+watched+`,r.total,c.viewers,`+playViewerName+`,p.ended_at
 FROM requested r JOIN viewer_counts c ON c.request_id=r.id`+episodeJoin+`
 JOIN watch_plays p ON p.id=(SELECT p.id FROM watch_plays p WHERE p.`+identity+`=r.identity AND p.completed=TRUE`+scope+` ORDER BY p.ended_at DESC,p.id DESC LIMIT 1)`+playViewerJoin, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	result := map[string]*RequestWatch{}
	for rows.Next() {
		var id string
		var total int
		var summary RequestWatch
		if err := rows.Scan(&id, &summary.Watched, &total, &summary.Viewers, &summary.ViewerName, &summary.EndedAt); err != nil {
			return nil, err
		}
		if total > 0 {
			summary.Total = new(total)
			summary.Watched = min(summary.Watched, total)
		}
		result[id] = &summary
	}
	return result, rows.Err()
}
