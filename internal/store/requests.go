// SPDX-License-Identifier: GPL-2.0-or-later

package store

import (
	"cmp"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/curatebrr/curatebrr/internal/groups"
)

// RequestTarget is where an arr adds a title: one quality profile and root folder.
type RequestTarget struct {
	QualityProfileID int    `json:"qualityProfileId"`
	RootFolderPath   string `json:"rootFolderPath"`
}

// RequestDefaults are one arr connection's saved request defaults.
type RequestDefaults struct {
	RequestTarget
	MinimumAvailability string         `json:"minimumAvailability,omitempty"`
	Anime               *RequestTarget `json:"anime,omitempty"`
}

// Target resolves anime fields independently against the standard target.
func (d RequestDefaults) Target(seriesType string) RequestTarget {
	if seriesType == "anime" && d.Anime != nil {
		return RequestTarget{QualityProfileID: cmp.Or(d.Anime.QualityProfileID, d.QualityProfileID), RootFolderPath: cmp.Or(d.Anime.RootFolderPath, d.RootFolderPath)}
	}
	return d.RequestTarget
}

// Availability uses In cinemas when this connection has no saved minimum.
func (d RequestDefaults) Availability() string {
	return cmp.Or(d.MinimumAvailability, "inCinemas")
}

// MovieDefaults reads the Radarr connection's saved request defaults.
func (s *Store) MovieDefaults(ctx context.Context, connection string) (RequestDefaults, error) {
	return s.requestDefaults(ctx, "radarr", connection)
}

func (s *Store) requestDefaults(ctx context.Context, kind, connection string) (RequestDefaults, error) {
	var value string
	var defaults RequestDefaults
	err := s.db.QueryRowContext(ctx, "SELECT value FROM settings WHERE key = ?", "requests."+kind+"."+connection).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return defaults, nil
	}
	if err != nil {
		return defaults, err
	}
	err = json.Unmarshal([]byte(value), &defaults)
	return defaults, err
}

// SaveMovieDefaults replaces the Radarr connection's request defaults.
func (s *Store) SaveMovieDefaults(ctx context.Context, connection string, defaults RequestDefaults) error {
	return s.saveRequestDefaults(ctx, "radarr", connection, defaults)
}

func (s *Store) saveRequestDefaults(ctx context.Context, kind, connection string, defaults RequestDefaults) (err error) {
	value, err := json.Marshal(defaults)
	if err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() {
		if rollbackErr := tx.Rollback(); rollbackErr != nil && !errors.Is(rollbackErr, sql.ErrTxDone) {
			err = errors.Join(err, rollbackErr)
		}
	}()
	rt, err := s.runtime(ctx, tx)
	if err != nil {
		return err
	}
	if !rt.Allows(groups.Requests, connection) {
		return ErrPaused
	}
	key := "requests." + kind + "." + connection
	result, err := tx.ExecContext(ctx, "UPDATE settings SET value = ? WHERE key = ?", string(value), key)
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if count == 0 {
		if _, err := tx.ExecContext(ctx, "INSERT INTO settings (key, value) VALUES (?, ?)", key, string(value)); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// MovieRequest retains owner intent and the Radarr action receipt.
type MovieRequest struct {
	ID               string          `json:"id"`
	OwnerID          string          `json:"ownerId"`
	ConnectionID     string          `json:"connectionId"`
	ArrGeneration    int64           `json:"-"`
	TMDBID           int64           `json:"tmdbId"`
	QualityProfileID int             `json:"qualityProfileId"`
	RootFolderPath   string          `json:"rootFolderPath"`
	Movie            json.RawMessage `json:"movie"`
	State            string          `json:"state"`
	Action           string          `json:"-"`
	Problem          string          `json:"problem"`
	CreatedAt        time.Time       `json:"createdAt"`
	UpdatedAt        time.Time       `json:"updatedAt"`
}

// OwnerID reads the local owner's identity.
func (s *Store) OwnerID(ctx context.Context) (string, error) {
	var id string
	err := s.db.QueryRowContext(ctx, "SELECT id FROM users WHERE role = ?", RoleOwner).Scan(&id)
	return id, err
}

// BeginMovieRequest saves intent for the owner, connection generation and TMDB identity.
// Connection identity is retained even after that connection is deleted, so an
// old request never silently moves to a replacement Radarr installation.
func (s *Store) BeginMovieRequest(ctx context.Context, r MovieRequest) (MovieRequest, bool, error) {
	now := s.now().UTC()
	result, err := s.db.ExecContext(ctx, `INSERT INTO requests
		(id, owner_id, connection_id, arr_generation, tmdb_id, quality_profile_id, root_folder_path, movie, state, action, problem, created_at, updated_at)
		SELECT ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ? WHERE NOT EXISTS
		(SELECT 1 FROM requests WHERE owner_id = ? AND connection_id = ? AND arr_generation = ? AND tmdb_id = ?)`,
		rand.Text(), r.OwnerID, r.ConnectionID, r.ArrGeneration, r.TMDBID, r.QualityProfileID, r.RootFolderPath, "null", "requested", "", "", now, now,
		r.OwnerID, r.ConnectionID, r.ArrGeneration, r.TMDBID)
	if err != nil {
		return MovieRequest{}, false, err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return MovieRequest{}, false, err
	}
	row, err := readMovieRequest(s.db.QueryRowContext(ctx, `SELECT `+requestColumns+` FROM requests WHERE owner_id = ? AND connection_id = ? AND arr_generation = ? AND tmdb_id = ?`, r.OwnerID, r.ConnectionID, r.ArrGeneration, r.TMDBID))
	return row, count > 0, err
}

const requestColumns = `id, owner_id, connection_id, arr_generation, tmdb_id, quality_profile_id, root_folder_path, movie, state, action, problem, created_at, updated_at`

func readMovieRequest(row requestRow) (MovieRequest, error) {
	var r MovieRequest
	var movie string
	err := row.Scan(&r.ID, &r.OwnerID, &r.ConnectionID, &r.ArrGeneration, &r.TMDBID, &r.QualityProfileID, &r.RootFolderPath, &movie, &r.State, &r.Action, &r.Problem, &r.CreatedAt, &r.UpdatedAt)
	r.Movie = json.RawMessage(movie)
	return r, err
}

// MovieRequest reads a request belonging to the given owner.
func (s *Store) MovieRequest(ctx context.Context, id, owner string) (MovieRequest, error) {
	return readMovieRequest(s.db.QueryRowContext(ctx, `SELECT `+requestColumns+` FROM requests WHERE id = ? AND owner_id = ?`, id, owner))
}

// MovieRequestForTitle reads saved intent without creating a request.
func (s *Store) MovieRequestForTitle(ctx context.Context, owner, connection string, generation, tmdbID int64) (MovieRequest, error) {
	return readMovieRequest(s.db.QueryRowContext(ctx, `SELECT `+requestColumns+` FROM requests WHERE owner_id = ? AND connection_id = ? AND arr_generation = ? AND tmdb_id = ?`, owner, connection, generation, tmdbID))
}

// SaveMovieRequest persists request settings and the Radarr result.
func (s *Store) SaveMovieRequest(ctx context.Context, r MovieRequest) (MovieRequest, error) {
	return s.saveMovieRequest(ctx, s.db, r)
}

func (s *Store) saveMovieRequest(ctx context.Context, db requestQueryer, r MovieRequest) (MovieRequest, error) {
	return readMovieRequest(db.QueryRowContext(ctx, `UPDATE requests SET movie = ?, state = ?, action = ?, problem = ?, quality_profile_id = ?, root_folder_path = ?, updated_at = ? WHERE id = ? AND owner_id = ? RETURNING `+requestColumns,
		string(r.Movie), r.State, r.Action, r.Problem, r.QualityProfileID, r.RootFolderPath, s.now().UTC(), r.ID, r.OwnerID))
}
