// SPDX-License-Identifier: GPL-2.0-or-later

package requests

import (
	"context"
	"maps"
	"slices"

	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
)

func (s *Service) householdStatuses(ctx context.Context, requester string, approvals []store.Approval) (map[string]string, error) {
	statuses := make(map[string]string)
	var approved []store.Approval
	for _, a := range approvals {
		if requester == "" || a.RequesterID != requester {
			continue
		}
		switch a.State {
		case "declined", "superseded":
			statuses[a.ID] = "declined"
		case "approved":
			statuses[a.ID] = "approved"
			if a.RequestID != "" {
				approved = append(approved, a)
			}
		default:
			statuses[a.ID] = "pending"
		}
	}
	if len(approved) == 0 {
		return statuses, nil
	}
	var catalog *requestCatalog
	var receipts map[store.HouseholdReceipt]*store.HouseholdEvidence
	err := s.db.ReadRequests(ctx, func(snapshot *store.RequestSnapshot) error {
		catalog = s.catalogFor(snapshot, groups.Requests)
		if len(catalog.servers)+len(catalog.fileServers) == 0 {
			return nil
		}
		var err error
		ids := map[string]bool{}
		for _, a := range approved {
			source := catalog.connections[a.Destination.ConnectionID]
			if source.Kind == arrKind(a.Kind) && source.ArrGeneration == a.Destination.Generation {
				ids[a.RequestID] = true
			}
		}
		receipts, err = snapshot.HouseholdEvidence(ctx, requester, slices.Collect(maps.Keys(ids)))
		if err != nil || len(receipts) == 0 {
			return err
		}
		var files []store.ArrFile
		for _, receipt := range receipts {
			files = append(files, receipt.Files...)
		}
		return catalog.loadCatalogs(ctx, snapshot, files, nil)
	})
	if err != nil {
		return nil, err
	}
	for _, a := range approved {
		key := store.HouseholdReceipt{ID: a.RequestID, Kind: a.Kind, ConnectionID: a.Destination.ConnectionID, Generation: a.Destination.Generation, ExternalID: a.ExternalID}
		if receipt := receipts[key]; receipt != nil && catalog.householdAvailable(a, receipt) {
			statuses[a.ID] = "available"
		}
	}
	return statuses, nil
}

func (catalog *requestCatalog) householdAvailable(a store.Approval, receipt *store.HouseholdEvidence) bool {
	source := catalog.connections[a.Destination.ConnectionID]
	if source.Kind != arrKind(a.Kind) || source.ArrGeneration != a.Destination.Generation || !validApprovalScope(a.Kind, a.Scope) {
		return false
	}
	evidence := videoEvidence{source: source}
	for _, row := range receipt.Observations {
		if _, ok := catalog.observationServer(row); ok {
			evidence.observations = append(evidence.observations, row)
		}
	}
	info := requestInfo{ProgressStatus: "searching"}
	if series := receipt.Series; series != nil {
		if a.Scope.AllSeasons && !series.AllSeasons || len(series.Progress.Episodes) != series.Progress.Total {
			return false
		}
		for _, season := range a.Scope.Seasons {
			if !slices.Contains(series.Seasons, season) {
				return false
			}
		}
		requested := store.SeriesRequest{Seasons: a.Scope.Seasons, AllSeasons: a.Scope.AllSeasons}
		var scope store.SeriesProgress
		for _, episode := range series.Progress.Episodes {
			if inScope(requested, episode.Season) {
				scope.Episodes = append(scope.Episodes, episode)
			}
		}
		scope.Total = len(scope.Episodes)
		info.ProgressCounts = &progressCounts{Total: scope.Total}
		info.tvProgress(&scope, evidence.coverage(scopedFiles(receipt.Files, &scope), catalog), catalog)
	} else {
		info.confirm(receipt.Files, evidence.coverage(receipt.Files, catalog), catalog)
	}
	return info.ProgressStatus == "confirmed"
}
