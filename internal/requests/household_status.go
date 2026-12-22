// SPDX-License-Identifier: GPL-2.0-or-later

package requests

import (
	"context"
	"slices"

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
	catalog := s.newRequestCatalog(ctx)
	if catalog.err != nil {
		return nil, catalog.err
	}
	if len(catalog.servers) == 0 && len(catalog.fileServers) == 0 {
		return statuses, nil
	}
	receipts, err := s.householdEvidence(ctx, requester, catalog)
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

func (s *Service) householdEvidence(ctx context.Context, requester string, catalog *requestCatalog) (map[store.HouseholdReceipt]*store.HouseholdEvidence, error) {
	if len(catalog.servers) == 0 {
		return s.db.HouseholdEvidence(ctx, requester)
	}
	times, err := s.db.RequestCompareTimes(ctx)
	if err != nil {
		return nil, err
	}
	catalog.compareTimes = times
	for {
		receipts, err := s.db.HouseholdEvidence(ctx, requester)
		if err != nil || len(receipts) == 0 {
			return receipts, err
		}
		var files []store.ArrFile
		for _, receipt := range receipts {
			files = append(files, receipt.Files...)
		}
		for _, server := range catalog.servers {
			if err := s.loadRequestCatalog(ctx, server, files, store.CatalogIdentity{}); err != nil {
				return nil, err
			}
		}
		times, err := s.db.RequestCompareTimes(ctx)
		if err != nil {
			return nil, err
		}
		if !catalog.comparisonsChanged(times) {
			return receipts, nil
		}
	}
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
