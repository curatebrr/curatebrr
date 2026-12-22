// SPDX-License-Identifier: GPL-2.0-or-later

// Package evidence judges mapped video files from a successful media server read.
package evidence

import (
	"path"
	"slices"
	"strings"
	"time"
)

// File identifies a path and its reported size in bytes. Nonpositive sizes are inconclusive.
type File struct {
	Path string `json:"path"`
	Size int64  `json:"size"`
}

// Result describes file evidence independently of the refresh queue.
type Result uint8

// Only Missing, SizeDiffers and StillPresent prove a difference.
const (
	Unknown Result = iota
	Match
	Missing
	SizeDiffers
	StillPresent
)

// Combine retains proven differences over incomplete evidence in either order.
func (r Result) Combine(other Result) Result {
	switch {
	case r == StillPresent || other == StillPresent:
		return StillPresent
	case r == SizeDiffers || other == SizeDiffers:
		return SizeDiffers
	case r == Missing || other == Missing:
		return Missing
	case r == Unknown || other == Unknown:
		return Unknown
	default:
		return Match
	}
}

// Compare distinguishes an absent path from a present file without a usable size.
func Compare(want, seen int64, present bool) Result {
	switch {
	case !present:
		return Missing
	case want <= 0 || seen <= 0:
		return Unknown
	case want != seen:
		return SizeDiffers
	default:
		return Match
	}
}

// Confirm accepts path presence on Silo even when comparison finds a size difference.
func Confirm(kind string, want, seen int64, present bool) Result {
	if kind == "silo" && present {
		return Match
	}
	return Compare(want, seen, present)
}

// Observation is one server read, scoped to a refresh or a catalog snapshot.
type Observation struct {
	Kind      string
	LibraryID string
	Revision  string
	Catalog   bool
	At        time.Time
	Files     []File
	// Older comparisons sometimes replaced Seen with only the differing files.
	Partial bool
}

// Eligible checks the saved server revision, selected library and source of proof.
func (o Observation) Eligible(revision string, selected []string) bool {
	if o.Revision != revision || len(selected) == 0 {
		return false
	}
	if o.Kind == "jellyfin" || o.Kind == "emby" {
		return !o.Catalog && o.LibraryID != "" && slices.Contains(selected, o.LibraryID)
	}
	return (o.Kind == "plex" || o.Kind == "silo") && (o.LibraryID == "" || slices.Contains(selected, o.LibraryID))
}

// CurrentCatalog checks the source generation and the Plex day in the configured time zone.
func (o Observation) CurrentCatalog(now time.Time, revision string, generation, current int64) bool {
	if !o.Catalog || o.Revision != revision || generation != current {
		return false
	}
	at := o.At.In(now.Location())
	return o.Kind == "silo" || o.Kind == "plex" && at.Year() == now.Year() && at.YearDay() == now.YearDay()
}

// File checks one mapped path. Restricted servers require the exact reported path.
func (o Observation) File(want File) Result {
	result := Missing
	for _, seen := range o.Files {
		name := seen.Path
		if o.Kind == "plex" || o.Kind == "silo" {
			name = path.Clean(name)
		}
		if name != want.Path {
			continue
		}
		var diff Result
		if o.Catalog {
			diff = Compare(want.Size, seen.Size, true)
		} else {
			diff = Confirm(o.Kind, want.Size, seen.Size, true)
		}
		if diff == Match {
			return Match
		}
		// For duplicate parts an exact match wins, then a positive difference.
		if result != SizeDiffers {
			result = diff
		}
	}
	return result
}

// Check requires every current path and the disappearance of old paths and their children.
// An independently proven difference remains actionable alongside an unknown size.
func (o Observation) Check(expected []File, absent []string) Result {
	if len(expected)+len(absent) == 0 {
		return Unknown
	}
	result := Match
	inconclusive := false
	for _, file := range expected {
		diff := o.File(file)
		inconclusive = inconclusive || diff == Unknown
		result = result.Combine(diff)
	}
	if o.Partial && inconclusive && result == Missing {
		result = Unknown
	}
	for _, old := range absent {
		for _, seen := range o.Files {
			name := path.Clean(seen.Path)
			if name == old || strings.HasPrefix(name, strings.TrimRight(old, "/")+"/") {
				return StillPresent
			}
		}
	}
	return result
}

// RecordedConflict checks whether a historical Plex mismatch had independent
// positive evidence. A changed mount prefix must not change the event log.
// This never establishes a current file match or authorizes a refresh.
func (o Observation) RecordedConflict(folder string, expected []File, absent []string) bool {
	root := "/" + path.Base(folder) + "/"
	archive := o
	archive.Files = nil
	for _, seen := range o.Files {
		name := path.Clean(seen.Path)
		if i := strings.LastIndex(name, root); i >= 0 {
			seen.Path = path.Join(folder, name[i+len(root):])
		}
		archive.Files = append(archive.Files, seen)
	}
	if archive.Check(nil, absent) == StillPresent {
		return true
	}
	for _, file := range expected {
		file.Path = path.Clean(file.Path)
		if archive.File(file) == SizeDiffers {
			return true
		}
	}
	return false
}
