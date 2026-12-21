// SPDX-License-Identifier: GPL-2.0-or-later

package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// WatchTitleKind names the unit a title's plays count: a movie, a series'
// episodes or an artist's tracks.
type WatchTitleKind string

// Title kinds whose plays a title page reads.
const (
	WatchMovie  WatchTitleKind = "movie"
	WatchSeries WatchTitleKind = "series"
	WatchArtist WatchTitleKind = "artist"
)

// WatchTitle identifies one title's plays. Track plays carry no artist
// identity, so an artist's plays are its tracks under the artist's name.
type WatchTitle struct {
	Kind   WatchTitleKind
	ID     int64
	Artist string
}

// TitleWatch is everything curatebrr recorded about who played one title.
type TitleWatch struct {
	Plays        int           `json:"plays"`
	LastPlayedAt *string       `json:"lastPlayedAt"`
	Viewers      []TitleViewer `json:"viewers"`
	Units        []TitlePlay   `json:"units"`
	// ShortPlays counts the short video plays left out of everything above; History shows them on request.
	ShortPlays int `json:"shortPlays"`
}

// TitleViewer is one viewer's or one person's progress through a title. Key is "viewer:<id>"
// or "person:<id>", as Watch stats keys them; a person's plays and units are combined.
type TitleViewer struct {
	Key  string `json:"key"`
	Name string `json:"name"`
	// Servers are the media servers the plays came from, newest play first, each name once.
	Servers []TitleServer `json:"servers"`
	Plays   int           `json:"plays"`
	// Completed is nil when no play of this viewer reported completion.
	Completed *bool `json:"completed"`
	// Units counts completed episodes or played tracks; nil when unknown.
	Units  *int      `json:"units"`
	Latest TitlePlay `json:"latest"`
}

// TitleServer is a media server a viewer played the title on. Name is the connection
// that syncs it, nil when none still does.
type TitleServer struct {
	Kind string  `json:"kind"`
	Name *string `json:"name"`
}

// TitlePlay is the latest play of one disclosure row: a play for a movie,
// an episode per viewer or person for a series, or a track for an artist.
type TitlePlay struct {
	ViewerName      string   `json:"viewerName"`
	Title           *string  `json:"title"`
	SeasonNumber    *int64   `json:"seasonNumber"`
	EpisodeNumber   *int64   `json:"episodeNumber"`
	StartedAt       string   `json:"startedAt"`
	EndedAt         string   `json:"endedAt"`
	Plays           int      `json:"plays"`
	Completed       *bool    `json:"completed"`
	PositionSeconds *float64 `json:"positionSeconds"`
	DurationSeconds *float64 `json:"durationSeconds"`
	Source          string   `json:"source"`
	// MusicBrainzID places a track play on its album; Album is that album, nil when unknown.
	MusicBrainzID *string `json:"-"`
	Album         *string `json:"album,omitempty"`
}

// TitleUnitLimit bounds the disclosure rows; History holds every play.
const TitleUnitLimit = 50

type titleWatchQuery struct {
	filter    string
	unit      string
	counted   string
	uncertain string
	partition string
}

func titleWatchQueryFor(kind WatchTitleKind) (titleWatchQuery, error) {
	switch kind {
	case WatchMovie:
		return titleWatchQuery{filter: `p.tmdb_id=? AND p.media_type='movie'`, unit: `NULL`, counted: `FALSE`, uncertain: `FALSE`, partition: `t.id`}, nil
	case WatchSeries:
		return titleWatchQuery{
			filter:    `p.tvdb_id=? AND p.media_type='episode'`,
			unit:      `CAST(p.season_number AS TEXT)||'x'||CAST(p.episode_number AS TEXT)`,
			counted:   `t.completed=TRUE AND t.season_number>0`,
			uncertain: `t.completed IS NULL AND (t.season_number IS NULL OR t.season_number>0)`,
			partition: `t.season_number,t.episode_number,t.viewer_key`,
		}, nil
	case WatchArtist:
		return titleWatchQuery{
			filter:    `p.media_type='track' AND lower(p.series_title)=lower(?)`,
			unit:      `COALESCE(p.musicbrainz_id,p.plex_guid,p.server_kind||':'||p.server_id||':'||p.native_item_id,p.title)`,
			counted:   `TRUE`,
			uncertain: `FALSE`,
			partition: `t.unit`,
		}, nil
	}
	return titleWatchQuery{}, fmt.Errorf("unknown watch title kind %q", kind)
}

const titlePlayColumns = playViewerName + `,p.title,p.season_number,p.episode_number,p.started_at,p.ended_at,p.plays,p.completed,p.end_position_seconds,p.duration_seconds,p.source,p.musicbrainz_id`

func scanTitlePlay(play *TitlePlay) []any {
	return []any{&play.ViewerName, &play.Title, &play.SeasonNumber, &play.EpisodeNumber, &play.StartedAt, &play.EndedAt, &play.Plays, &play.Completed, &play.PositionSeconds, &play.DurationSeconds, &play.Source, &play.MusicBrainzID}
}

// TitleWatch reads one title's plays per viewer and per unit from stored
// plays only, without contacting a media server. Both reads share one
// transaction so the summary and the disclosure see the same plays.
func (s *Store) TitleWatch(ctx context.Context, title WatchTitle) (_ TitleWatch, err error) {
	q, err := titleWatchQueryFor(title.Kind)
	if err != nil {
		return TitleWatch{}, err
	}
	q.filter += " AND " + eligiblePlay
	var identity any = title.ID
	if title.Kind == WatchArtist {
		identity = title.Artist
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return TitleWatch{}, err
	}
	defer func() { err = errors.Join(err, tx.Rollback()) }()
	plays := `title_plays AS MATERIALIZED (SELECT p.id,p.viewer_id,p.server_kind,p.server_id,p.title,p.season_number,p.episode_number,p.started_at,p.ended_at,p.completed,p.end_position_seconds,p.duration_seconds,p.source,p.musicbrainz_id,` + q.unit + ` AS unit,
 CASE WHEN v.person_id IS NULL THEN 'viewer:'||CAST(p.viewer_id AS TEXT) ELSE 'person:'||CAST(v.person_id AS TEXT) END AS viewer_key
 FROM watch_plays p JOIN watch_viewers v ON v.id=p.viewer_id WHERE ` + q.filter + ` AND ` + longPlay + `)`
	result := TitleWatch{Viewers: []TitleViewer{}, Units: []TitlePlay{}}
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM watch_plays p WHERE `+q.filter+` AND `+shortTerms, identity).Scan(&result.ShortPlays); err != nil {
		return TitleWatch{}, err
	}
	rows, err := tx.QueryContext(ctx, `WITH `+plays+`,
 ranked AS (SELECT t.*,ROW_NUMBER() OVER (PARTITION BY t.viewer_key ORDER BY t.ended_at DESC,t.id DESC) AS n,COUNT(*) OVER (PARTITION BY t.viewer_key) AS plays,
 MAX(CASE WHEN t.completed=TRUE THEN 1 WHEN t.completed IS NOT NULL THEN 0 END) OVER (PARTITION BY t.viewer_key) AS completed_any FROM title_plays t),
 per_unit AS (SELECT t.viewer_key,t.unit,MAX(CASE WHEN `+q.counted+` THEN 1 ELSE 0 END) AS counted,MAX(CASE WHEN `+q.uncertain+` THEN 1 ELSE 0 END) AS uncertain FROM title_plays t GROUP BY t.viewer_key,t.unit),
 units AS (SELECT viewer_key,SUM(CASE WHEN counted=1 AND unit IS NOT NULL THEN 1 ELSE 0 END) AS units,
 SUM(CASE WHEN (counted=1 AND unit IS NULL) OR (counted=0 AND uncertain=1) THEN 1 ELSE 0 END) AS unknown FROM per_unit GROUP BY viewer_key)
 SELECT p.viewer_key,p.completed_any,COALESCE(u.units,0),COALESCE(u.unknown,0),COALESCE(pp.name,v.name),`+titlePlayColumns+`
 FROM ranked p`+playViewerJoin+` LEFT JOIN units u ON u.viewer_key=p.viewer_key
 WHERE p.n=1 ORDER BY p.ended_at DESC,p.id DESC`, identity)
	if err != nil {
		return TitleWatch{}, err
	}
	defer func() { err = errors.Join(err, rows.Close()) }()
	viewers := map[string]int{}
	for rows.Next() {
		viewer := TitleViewer{Servers: []TitleServer{}}
		var completed *int
		var units, unknown int
		if err := rows.Scan(append([]any{&viewer.Key, &completed, &units, &unknown, &viewer.Name}, scanTitlePlay(&viewer.Latest)...)...); err != nil {
			return TitleWatch{}, err
		}
		viewer.Plays = viewer.Latest.Plays
		if completed != nil {
			viewer.Completed = new(*completed == 1)
		}
		if unknown == 0 && (title.Kind == WatchArtist || (title.Kind == WatchSeries && completed != nil)) {
			viewer.Units = &units
		}
		result.Plays += viewer.Plays
		if result.LastPlayedAt == nil || viewer.Latest.EndedAt > *result.LastPlayedAt {
			result.LastPlayedAt = new(viewer.Latest.EndedAt)
		}
		viewers[viewer.Key] = len(result.Viewers)
		result.Viewers = append(result.Viewers, viewer)
	}
	if err := rows.Err(); err != nil {
		return TitleWatch{}, err
	}

	servers, err := tx.QueryContext(ctx, `WITH `+plays+`,
 per_server AS (SELECT t.viewer_key,t.server_kind,(SELECT c.name FROM watch_sync w JOIN connections c ON c.id=w.connection_id WHERE w.server_id=t.server_id AND c.kind=t.server_kind AND `+recordingConnection+`
 AND (c.kind NOT IN ('jellyfin','emby') OR w.credential_revision=c.credential_revision) ORDER BY c.name LIMIT 1) AS name,MAX(t.ended_at) AS ended_at
 FROM title_plays t GROUP BY t.viewer_key,t.server_kind,t.server_id)
 SELECT viewer_key,server_kind,name FROM per_server GROUP BY viewer_key,server_kind,name ORDER BY MAX(ended_at) DESC,server_kind,name`, identity)
	if err != nil {
		return TitleWatch{}, err
	}
	defer func() { err = errors.Join(err, servers.Close()) }()
	for servers.Next() {
		var key string
		var server TitleServer
		if err := servers.Scan(&key, &server.Kind, &server.Name); err != nil {
			return TitleWatch{}, err
		}
		viewer := &result.Viewers[viewers[key]]
		viewer.Servers = append(viewer.Servers, server)
	}
	if err := servers.Err(); err != nil {
		return TitleWatch{}, err
	}

	units, err := tx.QueryContext(ctx, `WITH `+plays+`,
 ranked AS (SELECT t.*,ROW_NUMBER() OVER (PARTITION BY `+q.partition+` ORDER BY t.ended_at DESC,t.id DESC) AS n,COUNT(*) OVER (PARTITION BY `+q.partition+`) AS plays FROM title_plays t)
 SELECT `+titlePlayColumns+` FROM ranked p`+playViewerJoin+`
 WHERE p.n=1 ORDER BY p.ended_at DESC,p.id DESC LIMIT ?`, identity, TitleUnitLimit)
	if err != nil {
		return TitleWatch{}, err
	}
	defer func() { err = errors.Join(err, units.Close()) }()
	for units.Next() {
		var play TitlePlay
		if err := units.Scan(scanTitlePlay(&play)...); err != nil {
			return TitleWatch{}, err
		}
		result.Units = append(result.Units, play)
	}
	return result, units.Err()
}
