// SPDX-License-Identifier: GPL-2.0-or-later

// Package connections owns the connection registry and its outbound test calls.
package connections

import (
	"path"
	"slices"
	"strings"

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
