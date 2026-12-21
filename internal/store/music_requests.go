// SPDX-License-Identifier: GPL-2.0-or-later

package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

// MusicDefaults reads the Lidarr connection's saved request defaults.
func (s *Store) MusicDefaults(ctx context.Context, connection string) (RequestDefaults, error) {
	return s.requestDefaults(ctx, "lidarr", connection)
}

// SaveMusicDefaults replaces the Lidarr connection's request defaults.
func (s *Store) SaveMusicDefaults(ctx context.Context, connection string, defaults RequestDefaults) error {
	return s.saveRequestDefaults(ctx, "lidarr", connection, defaults)
}

// MusicRequest retains owner intent and the Lidarr action receipt.
type MusicRequest struct {
	PendingTags      []RequestTag    `json:"-"`
	ID               string          `json:"id"`
	OwnerID          string          `json:"ownerId"`
	ConnectionID     string          `json:"connectionId"`
	ArrGeneration    int64           `json:"-"`
	TargetID         string          `json:"-"`
	ArtistMbid       string          `json:"artistMbid"`
	ReleaseGroupID   string          `json:"releaseGroupId,omitempty"`
	QualityProfileID int             `json:"qualityProfileId"`
	RootFolderPath   string          `json:"rootFolderPath"`
	Artist           json.RawMessage `json:"artist"`
	Album            json.RawMessage `json:"album"`
	State            string          `json:"state"`
	Action           string          `json:"-"`
	Problem          string          `json:"problem"`
	CreatedAt        time.Time       `json:"createdAt"`
	UpdatedAt        time.Time       `json:"updatedAt"`
}

const musicRequestColumns = "id, owner_id, connection_id, arr_generation, target_id, artist_mbid, release_group_id, quality_profile_id, root_folder_path, artist, album, state, action, problem, created_at, updated_at, pending_tags"

func readMusicRequest(row requestRow) (MusicRequest, error) {
	var r MusicRequest
	var artist, album, pending string
	err := row.Scan(&r.ID, &r.OwnerID, &r.ConnectionID, &r.ArrGeneration, &r.TargetID, &r.ArtistMbid, &r.ReleaseGroupID, &r.QualityProfileID, &r.RootFolderPath, &artist, &album, &r.State, &r.Action, &r.Problem, &r.CreatedAt, &r.UpdatedAt, &pending)
	if err == nil {
		err = json.Unmarshal([]byte(pending), &r.PendingTags)
	}
	r.Artist = json.RawMessage(artist)
	r.Album = json.RawMessage(album)
	return r, err
}

// BeginMusicRequest saves intent or returns the existing owner/source/target request.
func (s *Store) BeginMusicRequest(ctx context.Context, r MusicRequest) (MusicRequest, error) {
	target := "artist:" + r.ArtistMbid
	if r.ReleaseGroupID != "" {
		target = "release:" + r.ReleaseGroupID
	}
	now := s.now().UTC()
	_, err := s.db.ExecContext(ctx, `INSERT INTO music_requests
 (id, owner_id, connection_id, arr_generation, target_id, artist_mbid, release_group_id, quality_profile_id, root_folder_path, artist, album, state, action, problem, created_at, updated_at)
 SELECT ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ? WHERE NOT EXISTS
 (SELECT 1 FROM music_requests WHERE owner_id = ? AND connection_id = ? AND arr_generation = ? AND target_id = ?)`,
		rand.Text(), r.OwnerID, r.ConnectionID, r.ArrGeneration, target, r.ArtistMbid, r.ReleaseGroupID, r.QualityProfileID, r.RootFolderPath, "null", "null", "requested", "", "", now, now,
		r.OwnerID, r.ConnectionID, r.ArrGeneration, target)
	if err != nil {
		return MusicRequest{}, err
	}
	return readMusicRequest(s.db.QueryRowContext(ctx, "SELECT "+musicRequestColumns+" FROM music_requests WHERE owner_id = ? AND connection_id = ? AND arr_generation = ? AND target_id = ?", r.OwnerID, r.ConnectionID, r.ArrGeneration, target))
}

// MusicRequest reads a request belonging to the given owner.
func (s *Store) MusicRequest(ctx context.Context, id, owner string) (MusicRequest, error) {
	return readMusicRequest(s.db.QueryRowContext(ctx, "SELECT "+musicRequestColumns+" FROM music_requests WHERE id = ? AND owner_id = ?", id, owner))
}

// SaveMusicRequest persists request settings and the Lidarr result.
func (s *Store) SaveMusicRequest(ctx context.Context, r MusicRequest) (MusicRequest, error) {
	pending, err := json.Marshal(append([]RequestTag{}, r.PendingTags...))
	if err != nil {
		return MusicRequest{}, err
	}
	_, err = s.db.ExecContext(ctx, `UPDATE music_requests SET pending_tags = ?, artist_mbid = ?, quality_profile_id = ?, root_folder_path = ?, artist = ?, album = ?, state = ?, action = ?, problem = ?, updated_at = ? WHERE id = ? AND owner_id = ?`,
		string(pending), r.ArtistMbid, r.QualityProfileID, r.RootFolderPath, string(r.Artist), string(r.Album), r.State, r.Action, r.Problem, s.now().UTC(), r.ID, r.OwnerID)
	if err != nil {
		return r, err
	}
	return s.MusicRequest(ctx, r.ID, r.OwnerID)
}

// RequestedArtist returns the Lidarr artist stored on the newest music request
// for a MusicBrainz artist ID, or nil when no request stored one.
func (s *Store) RequestedArtist(ctx context.Context, mbid string) (json.RawMessage, error) {
	var artist string
	err := s.db.QueryRowContext(ctx, `SELECT artist FROM music_requests WHERE lower(artist_mbid) = lower(?) AND artist <> 'null'
 AND (NOT EXISTS (SELECT 1 FROM feature_groups) OR EXISTS (
 SELECT 1 FROM connections c JOIN feature_groups g ON g.name='requests'
 WHERE g.enabled AND c.id=music_requests.connection_id AND c.use_requests AND NOT c.paused AND c.arr_generation=music_requests.arr_generation))
 ORDER BY updated_at DESC, id DESC LIMIT 1`, mbid).Scan(&artist)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return json.RawMessage(artist), err
}

// WaitingMusicRequests lists unfinished requests, including replaced connections.
func (s *Store) WaitingMusicRequests(ctx context.Context) ([]MusicRequest, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+musicRequestColumns+` FROM music_requests WHERE state='waiting' ORDER BY created_at, id`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	result := []MusicRequest{}
	for rows.Next() {
		record, err := readMusicRequest(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, record)
	}
	return result, rows.Err()
}
