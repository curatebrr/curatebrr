// SPDX-License-Identifier: GPL-2.0-or-later

package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"time"
)

// SeriesRequest retains owner intent and accepted Sonarr monitoring scope.
type SeriesRequest struct {
	ID               string          `json:"id"`
	OwnerID          string          `json:"ownerId"`
	ConnectionID     string          `json:"connectionId"`
	ArrGeneration    int64           `json:"-"`
	TVDBID           int64           `json:"tvdbId"`
	QualityProfileID int             `json:"qualityProfileId"`
	RootFolderPath   string          `json:"rootFolderPath"`
	Series           json.RawMessage `json:"series"`
	Seasons          []int           `json:"seasons"`
	AllSeasons       bool            `json:"allSeasons"`
	Progress         SeriesProgress  `json:"progress"`
	Accepted         bool            `json:"-"`
	ActionSeasons    []int           `json:"-"`
	State            string          `json:"state"`
	Action           string          `json:"-"`
	Problem          string          `json:"problem"`
	CreatedAt        time.Time       `json:"createdAt"`
	UpdatedAt        time.Time       `json:"updatedAt"`
}

// SeriesProgress retains the requested episode evidence from the latest Sonarr poll.
type SeriesProgress struct {
	Episodes    []RequestEpisode `json:"episodes,omitempty"`
	Total       int              `json:"total"`
	Current     int              `json:"current"`
	Downloading int              `json:"downloading"`
}

// RequestEpisode identifies requested scope and its current Sonarr file evidence.
type RequestEpisode struct {
	ID         int64    `json:"id"`
	Season     int      `json:"season"`
	AirDateUTC string   `json:"airDateUtc"`
	File       *ArrFile `json:"file,omitempty"`
}

// BeginSeriesRequest saves intent or returns the existing owner/source/TVDB request.
func (s *Store) BeginSeriesRequest(ctx context.Context, r SeriesRequest) (SeriesRequest, error) {
	now := s.now().UTC()
	_, err := s.db.ExecContext(ctx, `INSERT INTO series_requests
 (id,owner_id,connection_id,arr_generation,tvdb_id,quality_profile_id,root_folder_path,series,seasons,all_seasons,progress,accepted,action_seasons,state,action,problem,created_at,updated_at)
 SELECT ?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,? WHERE NOT EXISTS
 (SELECT 1 FROM series_requests WHERE owner_id=? AND connection_id=? AND arr_generation=? AND tvdb_id=?)`,
		rand.Text(), r.OwnerID, r.ConnectionID, r.ArrGeneration, r.TVDBID, r.QualityProfileID, r.RootFolderPath, "null", "[]", false, `{"total":0,"current":0,"downloading":0}`, false, "[]", "requested", "", "", now, now,
		r.OwnerID, r.ConnectionID, r.ArrGeneration, r.TVDBID)
	if err != nil {
		return r, err
	}
	return readSeriesRequest(s.db.QueryRowContext(ctx, `SELECT `+seriesRequestColumns+` FROM series_requests WHERE owner_id=? AND connection_id=? AND arr_generation=? AND tvdb_id=?`, r.OwnerID, r.ConnectionID, r.ArrGeneration, r.TVDBID))
}

const seriesRequestColumns = `id,owner_id,connection_id,arr_generation,tvdb_id,quality_profile_id,root_folder_path,series,seasons,all_seasons,progress,accepted,action_seasons,state,action,problem,created_at,updated_at`

type requestRow interface{ Scan(...any) error }

func readSeriesRequest(row requestRow) (SeriesRequest, error) {
	var r SeriesRequest
	var series, seasons, progress, actionSeasons string
	err := row.Scan(&r.ID, &r.OwnerID, &r.ConnectionID, &r.ArrGeneration, &r.TVDBID, &r.QualityProfileID, &r.RootFolderPath, &series, &seasons, &r.AllSeasons, &progress, &r.Accepted, &actionSeasons, &r.State, &r.Action, &r.Problem, &r.CreatedAt, &r.UpdatedAt)
	if err != nil {
		return r, err
	}
	r.Series = json.RawMessage(series)
	if err = json.Unmarshal([]byte(seasons), &r.Seasons); err != nil {
		return r, err
	}
	if err = json.Unmarshal([]byte(actionSeasons), &r.ActionSeasons); err != nil {
		return r, err
	}
	err = json.Unmarshal([]byte(progress), &r.Progress)
	return r, err
}

// SeriesRequest reads a saved request belonging to the given owner.
func (s *Store) SeriesRequest(ctx context.Context, id, owner string) (SeriesRequest, error) {
	return readSeriesRequest(s.db.QueryRowContext(ctx, `SELECT `+seriesRequestColumns+` FROM series_requests WHERE id=? AND owner_id=?`, id, owner))
}

type requestQueryer interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

// SaveSeriesRequest persists the current intent, receipt and episode evidence.
func (s *Store) SaveSeriesRequest(ctx context.Context, r SeriesRequest) (SeriesRequest, error) {
	return s.saveSeriesRequest(ctx, s.db, r)
}

func (s *Store) saveSeriesRequest(ctx context.Context, db requestQueryer, r SeriesRequest) (SeriesRequest, error) {
	seasons, err := json.Marshal(r.Seasons)
	if err != nil {
		return r, err
	}
	progress, err := json.Marshal(r.Progress)
	if err != nil {
		return r, err
	}
	actionSeasons, err := json.Marshal(r.ActionSeasons)
	if err != nil {
		return r, err
	}
	return readSeriesRequest(db.QueryRowContext(ctx, `UPDATE series_requests SET series=?,seasons=?,all_seasons=?,progress=?,accepted=?,action_seasons=?,state=?,action=?,problem=?,quality_profile_id=?,root_folder_path=?,updated_at=? WHERE id=? AND owner_id=? RETURNING `+seriesRequestColumns, string(r.Series), string(seasons), r.AllSeasons, string(progress), r.Accepted, string(actionSeasons), r.State, r.Action, r.Problem, r.QualityProfileID, r.RootFolderPath, s.now().UTC(), r.ID, r.OwnerID))
}

// AcceptedSeriesRequests lists accepted scope for the source's current generation.
func (s *Store) AcceptedSeriesRequests(ctx context.Context, c Connection) ([]SeriesRequest, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+seriesRequestColumns+` FROM series_requests WHERE connection_id=? AND arr_generation=? AND accepted=?`, c.ID, c.ArrGeneration, true)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	result := []SeriesRequest{}
	for rows.Next() {
		r, err := readSeriesRequest(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, r)
	}
	return result, rows.Err()
}

// SeriesDefaults reads request defaults for one Sonarr connection.
func (s *Store) SeriesDefaults(ctx context.Context, connection string) (RequestDefaults, error) {
	return s.requestDefaults(ctx, "sonarr", connection)
}

// SaveSeriesDefaults saves request defaults for one Sonarr connection.
func (s *Store) SaveSeriesDefaults(ctx context.Context, connection string, defaults RequestDefaults) error {
	return s.saveRequestDefaults(ctx, "sonarr", connection, defaults)
}

// SaveSeriesAction saves an in-flight action without overwriting accepted scope.
func (s *Store) SaveSeriesAction(ctx context.Context, r SeriesRequest) error {
	if !r.Accepted {
		_, err := s.SaveSeriesRequest(ctx, r)
		return err
	}
	seasons, err := json.Marshal(r.ActionSeasons)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `UPDATE series_requests SET action=?,action_seasons=?,updated_at=? WHERE id=? AND owner_id=?`, r.Action, string(seasons), s.now().UTC(), r.ID, r.OwnerID)
	return err
}
