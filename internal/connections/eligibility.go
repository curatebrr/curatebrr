// SPDX-License-Identifier: GPL-2.0-or-later

// Package connections owns the connection registry and its outbound test calls.
package connections

import (
	"path"
	"slices"
	"strings"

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
