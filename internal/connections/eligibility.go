// SPDX-License-Identifier: GPL-2.0-or-later

// Package connections owns the connection registry and its outbound test calls.
package connections

import (
	"context"
	"maps"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/curatebrr/curatebrr/internal/evidence"
	"github.com/curatebrr/curatebrr/internal/store"
)

// MappedPath translates an arr path into the configured server namespace.
func MappedPath(mapping store.PathMapping, name string) string {
	name = path.Clean(name)
	if mapping.From == "" || mapping.To == "" {
		return name
	}
	from := path.Clean(mapping.From)
	if name == from {
		return path.Clean(mapping.To)
	}
	if strings.HasPrefix(name, strings.TrimRight(from, "/")+"/") {
		return path.Join(mapping.To, strings.TrimPrefix(name, strings.TrimRight(from, "/")))
	}
	return name
}

// EligiblePath is the selection gate for future dispatch and comparison callers.
// Roots come from the media server API. A library root itself is excluded so a
// future caller cannot turn eligibility into a full-library refresh.
func EligiblePath(c store.Connection, arrPath string) (string, bool) {
	mapped := MappedPath(c.Mapping, arrPath)
	if c.Kind != "plex" && c.Kind != "silo" {
		return mapped, false
	}
	if !path.IsAbs(mapped) {
		return mapped, false
	}
	for _, library := range c.Libraries {
		if !slices.Contains(c.SelectedLibraries, library.ID) {
			continue
		}
		for _, root := range library.Paths {
			if root != "" && path.IsAbs(root) && mapped != path.Clean(root) && strings.HasPrefix(mapped, strings.TrimRight(path.Clean(root), "/")+"/") {
				return mapped, true
			}
		}
	}
	return mapped, false
}

// VideoLibrary returns the most specific covering library only if selected for video.
func VideoLibrary(server store.Connection, name string) string {
	name = path.Clean(name)
	var best store.Library
	match := 0
	for _, library := range server.Libraries {
		for _, root := range library.Paths {
			root = path.Clean(root)
			if path.IsAbs(root) && strings.HasPrefix(name, strings.TrimRight(root, "/")+"/") && len(root) > match {
				best, match = library, len(root)
			}
		}
	}
	if !SelectedVideoLibrary(server, best) {
		return ""
	}
	return best.ID
}

// SelectedVideoLibrary accepts video and mixed libraries selected on this server.
func SelectedVideoLibrary(server store.Connection, library store.Library) bool {
	switch library.Type {
	case "", "movie", "show", "movies", "series", "mixed":
		return slices.Contains(server.SelectedLibraries, library.ID)
	}
	return false
}

// RefreshPath maps an arr path. Jellyfin and Emby verify collection coverage through their APIs.
func RefreshPath(c store.Connection, name string) (string, bool) {
	if !c.FileRefreshServer() {
		return EligiblePath(c, name)
	}
	mapped := MappedPath(c.Mapping, name)
	return mapped, len(c.SelectedLibraries) > 0 && path.IsAbs(mapped)
}

// CheckFiles maps the receipt without modifying its original arr paths.
func CheckFiles(server store.Connection, r store.RefreshConfirmation) evidence.Result {
	observation := r.Observation(server)
	if !observation.Eligible(server.Revision, server.SelectedLibraries) {
		return evidence.Unknown
	}
	expected := slices.Clone(r.Expected)
	absent := slices.Clone(r.Absent)
	for i, file := range expected {
		name, ok := RefreshPath(server, file.Path)
		if !ok {
			return evidence.Unknown
		}
		expected[i].Path = name
	}
	for i, old := range absent {
		name, ok := RefreshPath(server, old)
		if !ok {
			return evidence.Unknown
		}
		absent[i] = name
	}
	return observation.Check(expected, absent)
}

// DisplayState reinterprets historical evidence without changing a delivery receipt.
func DisplayState(server store.Connection, r store.RefreshConfirmation) store.ConfirmationState {
	if server.Kind == "silo" && r.State == store.ConfirmationConfirmed {
		return r.State
	}
	if len(r.Expected) > 0 && (r.State == store.ConfirmationConfirmed || r.State == store.ConfirmationMismatch) {
		result := CheckFiles(server, r)
		if result == evidence.Unknown || r.State == store.ConfirmationConfirmed && result != evidence.Match {
			return "unknown"
		}
	}
	return r.State
}

// RecordedState reports an archived pass that was checked against its own mapping and selected library.
// Today's settings cannot invalidate it. A zero size still cannot prove a match.
func RecordedState(server store.Connection, r store.RefreshConfirmation) store.ConfirmationState {
	if server.Kind != "plex" || len(r.Expected) == 0 {
		return r.State
	}
	nonpositive := func(f store.ArrFile) bool { return f.Size <= 0 }
	switch r.State {
	case store.ConfirmationConfirmed:
		// The old mapping is unavailable. Keep the recorded path verdict and
		// check only that positive measurements supported it.
		sizes := map[int64]bool{}
		for _, seen := range r.Seen {
			sizes[seen.Size] = true
		}
		for _, file := range r.Expected {
			if file.Size <= 0 || !sizes[file.Size] {
				return "unknown"
			}
		}
	case store.ConfirmationMismatch:
		if r.Difference == store.ProvenMissing || len(r.Seen) == 0 {
			return r.State
		}
		if slices.ContainsFunc(r.Seen, nonpositive) || slices.ContainsFunc(r.Expected, nonpositive) {
			// Old records lack the mapping. Only use the recorded folder
			// suffix to explain a past difference, never for current proof.
			if r.Observation(server).RecordedConflict(r.Folder, r.Expected, r.Absent) {
				return r.State
			}
			return "unknown"
		}
	}
	return r.State
}

// CatalogReader supplies a batched, local view of selected files.
type CatalogReader interface {
	RequestTime() time.Time
	ReadConfirmationCatalog(context.Context, string, []store.CatalogPath, []store.CatalogTitle) (store.ConfirmationCatalog, error)
}

// CurrentConfirmations updates display copies only. A newer catalog can answer
// an inconclusive Plex read, but cannot erase a difference proven by a pass.
func CurrentConfirmations(ctx context.Context, db CatalogReader, byID map[string]store.Connection, rows []store.RefreshConfirmation) error {
	type candidate struct {
		index int
		title store.CatalogTitle
		paths []store.CatalogPath
	}
	batches := map[string][]candidate{}
	for i, r := range rows {
		server := byID[r.ServerID]
		if server.Kind != "plex" || r.Origin != "" || r.State != "unknown" || len(r.Expected) == 0 ||
			!r.Observation(server).Eligible(server.Revision, server.SelectedLibraries) {
			continue
		}
		c := candidate{index: i, title: store.CatalogTitle{SourceID: r.ConnectionID, ID: r.TitleID}}
		add := func(name string, old bool) bool {
			mapped := MappedPath(server.Mapping, name)
			library := VideoLibrary(server, mapped)
			if library == "" || r.LibraryID != "" && r.LibraryID != library {
				return false
			}
			c.paths = append(c.paths, store.CatalogPath{LibraryID: library, Path: mapped, CheckChildren: old})
			return true
		}
		for _, file := range r.Expected {
			if !add(file.Path, false) {
				break
			}
		}
		for _, old := range r.Absent {
			if !add(old, true) {
				break
			}
		}
		if len(c.paths) == len(r.Expected)+len(r.Absent) {
			batches[server.ID] = append(batches[server.ID], c)
		}
	}
	for id, batch := range batches {
		titles := map[store.CatalogTitle]bool{}
		paths := map[store.CatalogPath]bool{}
		for _, c := range batch {
			titles[c.title] = true
			for _, key := range c.paths {
				paths[key] = true
			}
		}
		snapshot, err := db.ReadConfirmationCatalog(ctx, id, slices.Collect(maps.Keys(paths)), slices.Collect(maps.Keys(titles)))
		if err != nil {
			return err
		}
		if snapshot.LibraryCompare == nil {
			continue
		}
		now := db.RequestTime()
		observation := evidence.Observation{Kind: "plex", Revision: snapshot.ServerRevision, Catalog: true, At: snapshot.CompletedAt}
		for _, c := range batch {
			row := &rows[c.index]
			source := byID[row.ConnectionID]
			generation, ok := snapshot.Sources[row.ConnectionID]
			if !ok || source.ID == "" || !observation.At.After(row.FinishedAt) || !observation.CurrentCatalog(now, byID[id].Revision, generation, source.ArrGeneration) {
				continue
			}
			applyCatalog(row, c.paths, snapshot.Current[c.title], snapshot)
		}
	}
	return nil
}

func applyCatalog(row *store.RefreshConfirmation, paths []store.CatalogPath, current map[string]int64, snapshot store.ConfirmationCatalog) {
	expected := slices.Clone(row.Expected)
	var seen []store.ArrFile
	result := evidence.Match
	for i, key := range paths[:len(expected)] {
		file := &expected[i]
		wanted, ok := current[path.Clean(file.Path)]
		if !ok || file.Size > 0 && file.Size != wanted {
			return
		}
		// A historical pair of zeros needs fresh sizes on both sides.
		file.Size = wanted
		size, exists := snapshot.Sizes[key]
		if exists {
			seen = append(seen, store.ArrFile{Path: key.Path, Size: size})
		}
		result = result.Combine(evidence.Compare(file.Size, size, exists))
	}
	for i, key := range paths[len(expected):] {
		if _, adopted := current[path.Clean(row.Absent[i])]; adopted {
			return
		}
		child := snapshot.Children[key]
		key.CheckChildren = false
		if size, ok := snapshot.Sizes[key]; ok {
			seen = append(seen, store.ArrFile{Path: key.Path, Size: size})
			result = evidence.StillPresent
		} else if child != "" {
			seen = append(seen, store.ArrFile{Path: child})
			result = evidence.StillPresent
		}
	}
	switch result {
	case evidence.StillPresent:
		row.State, row.Difference = store.ConfirmationMismatch, "old path still present"
	case evidence.Match:
		row.State = store.ConfirmationConfirmed
	case evidence.Missing:
		row.State, row.Difference = store.ConfirmationMismatch, store.ProvenMissing
	case evidence.SizeDiffers:
		row.State, row.Difference = store.ConfirmationMismatch, "size differs"
	default:
		return
	}
	row.Expected, row.Seen, row.FinishedAt, row.Origin = expected, seen, snapshot.CompletedAt, "compare"
}
