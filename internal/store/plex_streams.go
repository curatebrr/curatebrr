// SPDX-License-Identifier: GPL-2.0-or-later

package store

import (
	"context"
	"errors"

	"github.com/curatebrr/curatebrr/internal/groups"
)

// PlexStream is a persisted progress sample and the nullable play it will become.
type PlexStream struct {
	ConnectionID string
	SessionID    string
	SessionKey   string
	PlayerID     string
	RatingKey    string
	Viewer       Viewer
	Play         Play
	LastSeenAt   string
	LastState    string
	LastPosition *float64
	// PositionLag is playing time, seen while the position stood still, that a later report may still cover.
	PositionLag float64
	// PositionStalled records that the position stood still between two playing polls: the client reports less often than the recorder polls.
	PositionStalled bool
	// UncountedStart is play a report showed beyond its poll's wall time before the position first stood still. It ran before the first poll.
	UncountedStart float64
	// PositionInterrupted records a failed or missed poll since the stream began.
	PositionInterrupted bool
	// ReclaimablePause is pause a slower reporter was charged as it paused or resumed. A later jump the elapsed time
	// cannot pay for shows it was played, and moves it back to watched.
	ReclaimablePause float64
	MissedPolls      int
	// FirstMissingAt is nil when the first absent poll followed a failed poll.
	FirstMissingAt *string
}

// PlexStreams restores open streams without contacting Plex.
func (s *Store) PlexStreams(ctx context.Context, id string) (_ []PlexStream, err error) {
	return s.plexStreams(ctx, `WHERE connection_id=?`, id)
}

// PlexRecorderStreams includes streams observed through other connections to this installation.
func (s *Store) PlexRecorderStreams(ctx context.Context, id, serverID string) ([]PlexStream, error) {
	return s.plexStreams(ctx, `WHERE connection_id=? OR server_id=?`, id, serverID)
}

// AllPlexStreams reads every stream the Plex recorder follows, without contacting Plex.
func (s *Store) AllPlexStreams(ctx context.Context) ([]PlexStream, error) {
	return s.plexStreams(ctx, "")
}

func (s *Store) plexStreams(ctx context.Context, where string, args ...any) (_ []PlexStream, err error) {
	rows, err := s.db.QueryContext(ctx, `SELECT connection_id,server_id,session_id,session_key,rating_key,viewer_native_id,viewer_name,media_type,tmdb_id,tvdb_id,season_number,episode_number,musicbrainz_id,plex_guid,native_item_id,title,series_title,player,platform,client_ip,stream_location,play_method,duration_seconds,start_position_seconds,started_at,last_seen_at,last_state,last_position,watched_seconds,paused_seconds,missed_polls,first_missing_at,player_id,library_id,library_name,position_lag_seconds,position_stalled,uncounted_start_seconds,position_interrupted,reclaimable_pause_seconds FROM plex_streams `+where+` ORDER BY started_at,connection_id`, args...) //nolint:gosec // where is a constant clause; every value is a bound argument.
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, rows.Close()) }()
	result := []PlexStream{}
	for rows.Next() {
		var r PlexStream
		if err := rows.Scan(&r.ConnectionID, &r.Play.ServerID, &r.SessionID, &r.SessionKey, &r.RatingKey, &r.Viewer.NativeID, &r.Viewer.Name, &r.Play.MediaType, &r.Play.TMDBID, &r.Play.TVDBID, &r.Play.SeasonNumber, &r.Play.EpisodeNumber, &r.Play.MusicBrainzID, &r.Play.PlexGUID, &r.Play.NativeItemID, &r.Play.Title, &r.Play.SeriesTitle, &r.Play.Player, &r.Play.Platform, &r.Play.ClientIP, &r.Play.StreamLocation, &r.Play.PlayMethod, &r.Play.DurationSeconds, &r.Play.StartPositionSeconds, &r.Play.StartedAt, &r.LastSeenAt, &r.LastState, &r.LastPosition, &r.Play.WatchedSeconds, &r.Play.PausedSeconds, &r.MissedPolls, &r.FirstMissingAt, &r.PlayerID, &r.Play.LibraryID, &r.Play.LibraryName, &r.PositionLag, &r.PositionStalled, &r.UncountedStart, &r.PositionInterrupted, &r.ReclaimablePause); err != nil {
			return nil, err
		}
		r.Play.ServerKind, r.Play.Source, r.Play.Measured = "plex", "recorder", new(true)
		result = append(result, r)
	}
	return result, rows.Err()
}

// SavePlexPoll atomically replaces open streams with the new samples and ended plays.
// Both connection revisions fence every write, including stream deletion.
func (s *Store) SavePlexPoll(ctx context.Context, c Connection, serverID, expectedOwner string, streams []PlexStream, plays []ViewerPlay) (err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer rollbackConnection(tx, &err)
	rt, err := s.recording(ctx, tx, c)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO watch_sync(connection_id,server_id,server_revision,credential_revision,last_status,updated_at) VALUES(?,?,?,?,?,?) ON CONFLICT(connection_id) DO UPDATE SET server_id=excluded.server_id,server_revision=excluded.server_revision,credential_revision=excluded.credential_revision`, c.ID, serverID, c.Revision, c.CredentialRevision, "Recording", s.now().UTC().Format(WatchTimeFormat))
	if err != nil {
		return err
	}
	var owner string
	if err := tx.QueryRowContext(ctx, plexRecorderOwnerQuery, serverID, c.ID).Scan(&owner); err != nil {
		return err
	}
	if owner != expectedOwner || (owner != c.ID && len(streams) > 0) {
		return ErrConnectionChanged
	}
	byServer := make(map[string][]ViewerPlay)
	for _, play := range plays {
		if !recordedPlay(rt, c.ID, play.Play) {
			return ErrConnectionChanged
		}
		byServer[play.Play.ServerID] = append(byServer[play.Play.ServerID], play)
	}
	for id, group := range byServer {
		if err := saveWatchPlays(ctx, tx, c, id, group); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM plex_streams WHERE (connection_id=? AND server_id<>?) OR (server_id=? AND ?)`, c.ID, serverID, serverID, owner == c.ID); err != nil {
		return err
	}
	for _, r := range streams {
		if r.ConnectionID != c.ID || r.Play.ServerID != serverID || rt.Chosen && r.Play.StartedAt < rt.Since(groups.Playback, c.ID).UTC().Format(WatchTimeFormat) {
			return ErrConnectionChanged
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO plex_streams(connection_id,server_id,session_id,session_key,rating_key,viewer_native_id,viewer_name,media_type,tmdb_id,tvdb_id,season_number,episode_number,musicbrainz_id,plex_guid,native_item_id,title,series_title,player,platform,client_ip,stream_location,play_method,duration_seconds,start_position_seconds,started_at,last_seen_at,last_state,last_position,watched_seconds,paused_seconds,missed_polls,first_missing_at,player_id,library_id,library_name,position_lag_seconds,position_stalled,uncounted_start_seconds,position_interrupted,reclaimable_pause_seconds) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, r.ConnectionID, r.Play.ServerID, r.SessionID, r.SessionKey, r.RatingKey, r.Viewer.NativeID, r.Viewer.Name, r.Play.MediaType, r.Play.TMDBID, r.Play.TVDBID, r.Play.SeasonNumber, r.Play.EpisodeNumber, r.Play.MusicBrainzID, r.Play.PlexGUID, r.Play.NativeItemID, r.Play.Title, r.Play.SeriesTitle, r.Play.Player, r.Play.Platform, r.Play.ClientIP, r.Play.StreamLocation, r.Play.PlayMethod, r.Play.DurationSeconds, r.Play.StartPositionSeconds, r.Play.StartedAt, r.LastSeenAt, r.LastState, r.LastPosition, r.Play.WatchedSeconds, r.Play.PausedSeconds, r.MissedPolls, r.FirstMissingAt, r.PlayerID, r.Play.LibraryID, r.Play.LibraryName, r.PositionLag, r.PositionStalled, r.UncountedStart, r.PositionInterrupted, r.ReclaimablePause); err != nil {
			return err
		}
	}
	return tx.Commit()
}

const plexRecorderOwnerQuery = `SELECT MIN(id) FROM (SELECT c.id AS id FROM connections c JOIN watch_sync w ON w.connection_id=c.id WHERE c.kind='plex' AND ` + recordingConnection + ` AND w.server_id=? AND w.server_revision=c.revision AND w.credential_revision=c.credential_revision UNION ALL SELECT ?)`

// PlexRecorderOwner includes this connection's observed identity without committing a poll.
func (s *Store) PlexRecorderOwner(ctx context.Context, c Connection, serverID string) (string, error) {
	var owner string
	err := s.db.QueryRowContext(ctx, plexRecorderOwnerQuery, serverID, c.ID).Scan(&owner)
	return owner, err
}
