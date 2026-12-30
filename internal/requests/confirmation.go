// SPDX-License-Identifier: GPL-2.0-or-later

package requests

import (
	"slices"
	"time"

	"github.com/curatebrr/curatebrr/internal/connections"
	"github.com/curatebrr/curatebrr/internal/evidence"
	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
)

type serverFile struct {
	serverID string
	file     store.ArrFile
}

type fileCoverage map[store.ArrFile]fileMatches

type fileMatches struct {
	servers  []string
	problems []string
}

type selectedFile struct {
	server *requestCatalogServer
	key    store.CatalogPath
}

func (catalog *requestCatalog) selectedFiles(file store.ArrFile, observations map[serverFile]*store.RefreshConfirmation) []selectedFile {
	var selected []selectedFile
	for _, kind := range []string{"silo", "plex"} {
		for _, server := range catalog.servers {
			if server.connection.Kind != kind {
				continue
			}
			if key, ok := server.mappedFile(file, server.selected); ok {
				selected = append(selected, selectedFile{server, key})
			}
		}
		if kind == "silo" && len(selected) > 0 {
			return selected
		}
	}
	for _, server := range catalog.fileServers {
		row := observations[serverFile{server.connection.ID, file}]
		if row == nil {
			continue
		}
		if mapped, ok := connections.RefreshPath(server.connection, file.Path); ok {
			selected = append(selected, selectedFile{server, store.CatalogPath{LibraryID: row.LibraryID, Path: mapped}})
		}
	}
	return selected
}

func (e videoEvidence) coverage(files []store.ArrFile, catalog *requestCatalog) fileCoverage {
	if len(files) == 0 {
		return nil
	}
	observations := make(map[serverFile]*store.RefreshConfirmation)
	for _, row := range e.observations {
		server := catalog.connections[row.ServerID]
		if len(row.Expected) > 1 && row.Observation(server).Partial && connections.CheckFiles(server, *row) == evidence.Unknown {
			view := *row
			view.State = "unknown"
			row = &view
		}
		for _, file := range row.Expected {
			key := serverFile{row.ServerID, file}
			previous := observations[key]
			if previous == nil || row.FirstSentAt.After(previous.FirstSentAt) || (row.FirstSentAt.Equal(previous.FirstSentAt) && row.FinishedAt.After(previous.FinishedAt)) {
				observations[key] = row
			}
		}
	}
	coverage := make(fileCoverage, len(files))
	for _, file := range files {
		var matches fileMatches
		selected := catalog.selectedFiles(file, observations)
		if len(selected) == 0 {
			problem := "Check library selection. No selected library covers the current file"
			if catalog.runtime.Option(groups.Requests, groups.Mapping) {
				problem = "Check library selection and path mappings. No selected library covers the current file"
			}
			matches.problems = []string{problem}
		}
		for _, candidate := range selected {
			id := candidate.server.connection.ID
			row := observations[serverFile{id, file}]
			if problem := candidate.fileProblem(e.source, file, row, catalog); problem != "" {
				if candidate.server.connection.Kind == "silo" {
					problem += ". A selected Silo library covers this file, so Plex, Jellyfin and Emby cannot confirm it"
				}
				matches.problems = append(matches.problems, problem)
			} else {
				matches.servers = append(matches.servers, id)
			}
		}
		coverage[file] = matches
	}
	return coverage
}

func (entry *requestCatalogServer) hasCurrentCatalog(source store.Connection, library string, now time.Time) bool {
	snapshot := entry.catalog.LibraryCompare
	if snapshot == nil {
		return false
	}
	generation, ok := snapshot.Sources[source.ID]
	observation := evidence.Observation{Kind: entry.connection.Kind, Catalog: true, At: snapshot.CompletedAt, Revision: snapshot.ServerRevision}
	return ok && snapshot.Answered(source.ID, library) && observation.CurrentCatalog(now, entry.connection.Revision, generation, source.ArrGeneration)
}

func (entry *requestCatalogServer) catalogResult(key store.CatalogPath, file store.ArrFile) evidence.Result {
	if !entry.catalog.Answered("", key.LibraryID) {
		return evidence.Unknown
	}
	size, exists := entry.catalog.Sizes[key]
	return evidence.Confirm(entry.connection.Kind, file.Size, size, exists)
}

func (candidate selectedFile) fileProblem(source store.Connection, file store.ArrFile, row *store.RefreshConfirmation, catalog *requestCatalog) string {
	entry, key := candidate.server, candidate.key
	server := entry.connection
	if server.Health != nil && (server.Health.Unhealthy || server.Health.Failures > 0) {
		if server.Kind != "plex" {
			return server.Name + " is currently unreadable"
		}
		return server.Name + " is currently unreadable. Check the Plex connection"
	}
	if server.Kind == "plex" && file.Size <= 0 {
		return "Waiting for " + source.Name + " to report a positive file size for Plex"
	}
	rt := catalog.runtime
	refresh := rt.Allows(groups.Refreshes, source.ID) && rt.Allows(groups.Refreshes, server.ID)
	retry := ""
	if refresh && rt.Option(groups.Refreshes, groups.Retries) {
		retry = ". Refresh the title"
	}
	current := entry.hasCurrentCatalog(source, key.LibraryID, catalog.now)
	if row != nil && (row.LibraryID == "" || row.LibraryID == key.LibraryID) {
		observation := row.Observation(server)
		newer := current && entry.catalog.CompletedAt.After(observation.At)
		switch row.State {
		case store.ConfirmationConfirmed:
			if observation.Catalog || newer {
				break
			}
			if observation.File(store.ArrFile{Path: key.Path, Size: file.Size}) == evidence.Match {
				return ""
			}
			return "Current file on " + server.Name + " is unknown"
		case "unknown", store.ConfirmationMismatch:
			diff := observation.File(store.ArrFile{Path: key.Path, Size: file.Size})
			if server.Kind == "silo" && observation.Catalog && current {
				break
			}
			if row.State == "unknown" || diff == evidence.Unknown {
				if newer {
					break
				}
				return "Current file on " + server.Name + " is unknown"
			}
			fallthrough
		case store.ConfirmationDeleted:
			return server.Name + " reports a current-file mismatch" + retry
		default:
			if refresh && rt.Option(groups.Refreshes, groups.Confirmation) {
				return "Waiting for " + server.Name + " to finish refreshing the title"
			}
			return "Current file on " + server.Name + " is unknown"
		}
	}
	if !current {
		if !refresh || !rt.Option(groups.Refreshes, groups.Comparison) || server.FileRefreshServer() {
			return "Current file on " + server.Name + " is unknown"
		}
		return "Awaiting a current library comparison on " + server.Name + ". Use Check now to compare sooner"
	}
	switch entry.catalogResult(key, file) {
	case evidence.Missing:
		return "Awaiting " + server.Name + " current-file agreement"
	case evidence.SizeDiffers:
		return server.Name + " did not report the current file size" + retry
	case evidence.Match:
		return ""
	default:
		return "Current file on " + server.Name + " is unknown"
	}
}

func (info *requestInfo) confirm(required []store.ArrFile, coverage fileCoverage, catalog *requestCatalog) {
	if len(required) == 0 || !catalog.runtime.Option(groups.Requests, groups.Availability) {
		return
	}
	counts := map[string]int{}
	for _, file := range required {
		matches := coverage[file]
		if len(matches.servers) == 0 {
			for _, problem := range matches.problems {
				if !slices.Contains(info.ProgressProblems, problem) {
					info.ProgressProblems = append(info.ProgressProblems, problem)
				}
			}
		}
		for _, id := range matches.servers {
			counts[id]++
			if counts[id] == len(required) && len(info.ProgressProblems) == 0 {
				info.ProgressStatus = "confirmed"
				info.ConfirmedBy = catalog.connections[id].Name
				return
			}
		}
	}
	if len(info.ProgressProblems) == 0 {
		info.ProgressProblems = append(info.ProgressProblems, "Files are split across servers. One server must confirm all requested files")
	}
}
