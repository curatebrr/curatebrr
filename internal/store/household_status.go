// SPDX-License-Identifier: GPL-2.0-or-later

package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"
)

// HouseholdReceipt identifies the accepted request backing one or more approvals.
type HouseholdReceipt struct {
	ID, Kind, ConnectionID string
	Generation, ExternalID int64
}

// HouseholdEvidence holds the current files, refresh observations and accepted Sonarr scope.
type HouseholdEvidence struct {
	Files        []ArrFile
	Observations []*RefreshConfirmation
	Series       *SeriesRequest
}

// HouseholdEvidence batches one requester's accepted receipts with live titles and current refresh targets.
func (s *RequestSnapshot) HouseholdEvidence(ctx context.Context, requester string, ids []string) (map[HouseholdReceipt]*HouseholdEvidence, error) {
	result := make(map[HouseholdReceipt]*HouseholdEvidence)
	for chunk := range slices.Chunk(ids, 400) {
		args := make([]any, 0, len(chunk)+2)
		args = append(args, requester, requester)
		for _, id := range chunk {
			args = append(args, id)
		}
		err := groupRows(ctx, s.tx, `WITH receipts(id,kind,connection_id,generation,external_id,identity,seasons,all_seasons,progress) AS (
 SELECT id,'movie',connection_id,arr_generation,tmdb_id,'tmdb:' || tmdb_id,'[]',FALSE,'{}'
 FROM requests WHERE owner_id=? AND state='accepted' AND problem=''
 UNION ALL
 SELECT id,'tv',connection_id,arr_generation,tvdb_id,'tvdb:' || tvdb_id,seasons,all_seasons,progress
 FROM series_requests WHERE owner_id=? AND state='accepted' AND accepted=TRUE AND problem='')
 SELECT q.id,q.kind,q.connection_id,q.generation,q.external_id,q.seasons,q.all_seasons,q.progress,t.external_id,t.files,r.record,r.state
 FROM receipts q
 JOIN connections c ON c.id=q.connection_id AND c.arr_generation=q.generation
 JOIN arr_titles t ON t.connection_id=c.id AND t.arr_id=(
 SELECT MAX(arr_id) FROM arr_titles WHERE connection_id=c.id AND external_id=q.identity AND removed=FALSE)
 LEFT JOIN refresh_confirmations r ON r.connection_id=c.id AND r.title_id=t.arr_id
 AND EXISTS (SELECT 1 FROM connections server WHERE server.id=r.server_id AND server.revision=r.server_revision)
 AND (EXISTS (SELECT 1 FROM refresh_targets x WHERE x.connection_id=r.connection_id AND x.folder=r.folder AND x.title_id=r.title_id AND x.revision=r.target_revision)
 OR (r.target_revision='compare' AND NOT EXISTS (SELECT 1 FROM refresh_targets x WHERE x.connection_id=r.connection_id AND x.folder=r.folder AND x.title_id=r.title_id)))
 WHERE q.id IN (`+strings.Repeat("?,", len(chunk)-1)+`?) ORDER BY r.server_id,r.folder`, func(rows *sql.Rows) error {
			var key HouseholdReceipt
			var seasons, progress, files, record []byte
			var identity string
			var state *ConfirmationState
			var all bool
			if err := rows.Scan(&key.ID, &key.Kind, &key.ConnectionID, &key.Generation, &key.ExternalID, &seasons, &all, &progress, &identity, &files, &record, &state); err != nil {
				return err
			}
			evidence := result[key]
			if evidence == nil {
				evidence = &HouseholdEvidence{}
				if err := json.Unmarshal(files, &evidence.Files); err != nil {
					return err
				}
				if key.Kind == "tv" {
					series := &SeriesRequest{AllSeasons: all}
					if err := errors.Join(json.Unmarshal(seasons, &series.Seasons), json.Unmarshal(progress, &series.Progress)); err != nil {
						return err
					}
					evidence.Series = series
				}
				result[key] = evidence
			}
			if record != nil {
				var observation RefreshConfirmation
				if err := json.Unmarshal(record, &observation); err != nil {
					return err
				}
				if state != nil {
					observation.State = *state
				}
				if observation.Title.ExternalID == identity {
					evidence.Observations = append(evidence.Observations, &observation)
				}
			}
			return nil
		}, args...)
		if err != nil {
			return nil, err
		}
	}
	return result, nil
}
