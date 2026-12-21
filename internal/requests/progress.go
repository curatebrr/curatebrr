// SPDX-License-Identifier: GPL-2.0-or-later

package requests

import (
	"context"
	"encoding/json"
	"slices"
	"time"

	"github.com/curatebrr/curatebrr/internal/store"
)

type progressEvent struct {
	Status string    `json:"status"`
	At     time.Time `json:"at"`
}

type progressCounts struct {
	Total       int `json:"total"`
	Aired       int `json:"aired"`
	Unaired     int `json:"unaired"`
	Unknown     int `json:"unknown"`
	Imported    int `json:"imported"`
	Confirmed   int `json:"confirmed"`
	Downloading int `json:"downloading"`
}

type videoEvidence struct {
	source       store.Connection
	title        *store.ArrTitle
	observations []*store.RefreshConfirmation
}

func (s *Service) videoProgress(ctx context.Context, evidence videoEvidence, state, problem string, arrID int64, created time.Time, series *store.SeriesRequest, info *requestInfo, catalog *requestCatalog) error {
	var scope *store.SeriesProgress
	if series != nil {
		scope = &series.Progress
		info.ProgressCounts = &progressCounts{Total: scope.Total, Downloading: scope.Downloading}
		info.Ongoing = series.AllSeasons
	}
	info.ProgressStatus = "requested"
	info.ProgressHistory = []progressEvent{{Status: "requested", At: created}}
	if problem != "" {
		info.ProgressProblems = append(info.ProgressProblems, problem)
	}
	if evidence.source.ID == "" {
		info.ProgressProblems = append(info.ProgressProblems, "Request source is unavailable or has changed")
		return nil
	}
	if state == "accepted" {
		info.ProgressStatus = "searching"
	}
	if evidence.title != nil {
		arrID = evidence.title.ID
	}
	events, err := s.db.ArrEvents(ctx, evidence.source.ID)
	if err != nil {
		return err
	}
	if err := info.videoHistory(events, arrID, created, scope); err != nil {
		return err
	}
	var files []store.ArrFile
	if evidence.title != nil && !evidence.title.Removed {
		files = scopedFiles(evidence.title.Files, scope)
	}
	coverage := evidence.coverage(files, catalog)
	switch {
	case series != nil:
		info.tvProgress(scope, coverage, catalog)
	case len(files) > 0:
		info.ProgressStatus = "imported"
		info.confirm(files, coverage, catalog)
	case evidence.title != nil && evidence.title.Removed:
		info.ProgressStatus = "searching"
		info.ProgressProblems = append(info.ProgressProblems, "Radarr removed this movie")
	}
	return nil
}

func (info *requestInfo) videoHistory(events []store.ArrEvent, arrID int64, created time.Time, scope *store.SeriesProgress) error {
	for _, event := range events {
		if event.TitleID != arrID || event.Date.Before(created) {
			continue
		}
		if scope != nil && event.Type == "episodeFileDeleted" {
			var payload struct {
				EpisodeID int64 `json:"episodeId"`
				Data      struct {
					DroppedPath string `json:"droppedPath"`
					Path        string `json:"path"`
				} `json:"data"`
			}
			if err := json.Unmarshal(event.Payload, &payload); err != nil {
				return err
			}
			if !slices.ContainsFunc(scope.Episodes, func(episode store.RequestEpisode) bool {
				if payload.EpisodeID != 0 {
					return episode.ID == payload.EpisodeID
				}
				return episode.File != nil && (episode.File.Path == payload.Data.DroppedPath || episode.File.Path == payload.Data.Path)
			}) {
				continue
			}
		}
		status := ""
		switch event.Type {
		case "grabbed":
			status = "downloading"
		case "downloadFolderImported", "movieFolderImported", "seriesFolderImported":
			status = "imported"
		case "movieFileDeleted", "episodeFileDeleted":
			status = "removed"
		case "downloadFailed":
			status = "searching"
		}
		if status != "" {
			info.ProgressHistory = append(info.ProgressHistory, progressEvent{Status: status, At: event.Date})
			info.ProgressStatus = status
			if status == "removed" {
				info.ProgressStatus = "searching"
			}
		}
	}
	return nil
}

func (info *requestInfo) tvProgress(scope *store.SeriesProgress, coverage fileCoverage, catalog *requestCatalog) {
	counts := info.ProgressCounts
	if info.ProgressStatus == "requested" {
		return
	}
	var required []store.ArrFile
	for _, episode := range scope.Episodes {
		air, err := time.Parse(time.RFC3339, episode.AirDateUTC)
		aired := err == nil && !air.After(catalog.now)
		switch {
		case err != nil:
			counts.Unknown++
		case aired:
			counts.Aired++
		default:
			counts.Unaired++
		}
		if episode.File == nil {
			continue
		}
		matches, current := coverage[*episode.File]
		if !current {
			continue
		}
		counts.Imported++
		if len(matches.servers) > 0 {
			counts.Confirmed++
		}
		if aired {
			required = append(required, *episode.File)
		}
	}
	if len(scope.Episodes) != counts.Total {
		counts.Unknown = counts.Total
	}
	info.Ongoing = info.Ongoing || counts.Unaired > 0
	info.ProgressStatus = "searching"
	if counts.Downloading > 0 {
		info.ProgressStatus = "downloading"
	}
	if counts.Imported > 0 {
		info.ProgressStatus = "imported"
	}
	switch {
	case counts.Unknown > 0 || counts.Total == 0:
		info.ProgressProblems = append(info.ProgressProblems, "Waiting for Sonarr to report all requested episodes and air dates")
	case counts.Aired == 0:
		info.ProgressProblems = append(info.ProgressProblems, "Waiting for the first requested episode to air")
	case len(required) < counts.Aired:
		info.ProgressProblems = append(info.ProgressProblems, "Waiting for Sonarr to import all requested aired episodes")
	}
	info.confirm(required, coverage, catalog)
}

func scopedFiles(files []store.ArrFile, scope *store.SeriesProgress) []store.ArrFile {
	if scope == nil {
		return files
	}
	return slices.DeleteFunc(slices.Clone(files), func(file store.ArrFile) bool {
		return !slices.ContainsFunc(scope.Episodes, func(episode store.RequestEpisode) bool {
			return episode.File != nil && *episode.File == file
		})
	})
}
