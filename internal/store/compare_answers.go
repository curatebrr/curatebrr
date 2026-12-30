// SPDX-License-Identifier: GPL-2.0-or-later

package store

import (
	"context"
	"database/sql"
	"errors"
	"path"
	"slices"
	"time"

	"github.com/curatebrr/curatebrr/internal/evidence"
)

// CompareGap names an arr or a selected library whose list had no files, or
// a paused arr whose files an earlier comparison saw.
type CompareGap struct {
	ConnectionID string
	LibraryID    string // Empty for an arr.
	// ListedBefore reports that an earlier comparison saw files in this list.
	ListedBefore bool
	// Expected keeps the last results while files should still be listed.
	Expected bool
}

// CompareAnswers decides what one comparison's lists can prove. A list without
// files is missing evidence, so the files it should hold stay Unknown.
type CompareAnswers struct {
	server    Connection
	sources   []CompareSource
	unread    []CompareSource
	libraries map[string]bool
	files     map[CatalogPath]LibraryFile
	unreadIn  map[string]bool
	readIn    map[string]bool
	bare      map[CatalogTitle]bool
	// before holds what each library without files last listed.
	before map[CatalogPath]int64
}

// NewCompareAnswers indexes the lists read by one comparison.
func NewCompareAnswers(server Connection, sources []CompareSource, files []LibraryFile) CompareAnswers {
	a := CompareAnswers{server: server, sources: sources, libraries: map[string]bool{},
		files: make(map[CatalogPath]LibraryFile, len(files)), unreadIn: map[string]bool{}, readIn: map[string]bool{}, bare: map[CatalogTitle]bool{}}
	for _, file := range files {
		a.libraries[file.LibraryID] = true
		a.files[CatalogPath{LibraryID: file.LibraryID, Path: path.Clean(file.Path)}] = file
	}
	for _, source := range sources {
		unread := CompareSource{Connection: source.Connection, Titles: source.unread(), Inconclusive: source.Inconclusive}
		if len(unread.Titles) > 0 || len(unread.Inconclusive) > 0 {
			a.unread = append(a.unread, unread)
		}
		for _, title := range unread.Titles {
			a.unreadIn[server.Mapping.Apply(title.Path)] = true
		}
		listed := source.listed()
		for _, title := range source.Titles {
			switch {
			case title.Removed || title.FilesUnavailable:
			case listed:
				a.readIn[server.Mapping.Apply(title.Path)] = true
			default:
				a.unreadIn[server.Mapping.Apply(title.Path)] = true
				a.bare[CatalogTitle{source.Connection.ID, title.ID}] = true
			}
		}
	}
	// An arr without files may still own the folders of titles it no longer names.
	for _, source := range sources {
		if source.listed() {
			continue
		}
		for _, title := range source.Before {
			if folder := server.Mapping.Apply(title.Path); !inFolders(a.readIn, folder) {
				a.unreadIn[folder] = true
			}
		}
	}
	return a
}

// Listed reports whether a library named any file.
func (a CompareAnswers) Listed(library string) bool { return a.libraries[library] }

// Unknown reports whether the arrs' lists can prove that no arr has this file.
func (a CompareAnswers) Unknown(file LibraryFile) bool {
	if inFolders(a.unreadIn, file.Path) {
		return false
	}
	if inFolders(a.readIn, file.Path) {
		return true
	}
	kind := "radarr"
	if file.Series {
		kind = "sonarr"
	}
	connected, listed := false, false
	for _, source := range a.sources {
		if source.Connection.Kind != kind {
			continue
		}
		if source.emptied() {
			return false
		}
		connected, listed = true, listed || source.listed()
	}
	return listed || !connected
}

// undecided reports that these lists can neither renew nor retire r.
func (a CompareAnswers) undecided(r RefreshConfirmation) bool {
	if unavailableCompareTitle(a.unread, r.ConnectionID, r.TitleID, r.Folder) {
		return true
	}
	if r.ConnectionID == a.server.ID {
		if a.silent(r.LibraryID) {
			return true
		}
		return slices.ContainsFunc(r.Seen, func(f ArrFile) bool {
			file, listed := a.files[CatalogPath{LibraryID: r.LibraryID, Path: path.Clean(f.Path)}]
			return listed && !a.Unknown(file)
		})
	}
	silent := func(f ArrFile) bool { return a.silent(a.library(f)) }
	if !slices.ContainsFunc(r.Expected, silent) {
		return false
	}
	expected, known := map[string]bool{}, make(map[ArrFile]bool, len(r.Title.Files))
	for _, f := range r.Expected {
		expected[path.Clean(f.Path)] = true
	}
	for _, f := range r.Title.Files {
		known[f] = true
	}
	// The difference ends unless the arr still has its file, or a newer one that
	// the library did not list.
	return slices.ContainsFunc(currentFiles(a.sources, r), func(f ArrFile) bool {
		if !silent(f) {
			return false
		}
		if expected[path.Clean(f.Path)] {
			return true
		}
		if known[f] {
			return false
		}
		size, listed := a.before[CatalogPath{LibraryID: a.library(f), Path: path.Clean(a.server.Mapping.Apply(f.Path))}]
		result := evidence.Compare(f.Size, size, listed)
		return result == evidence.Missing || result == evidence.SizeDiffers
	})
}

// readBefore loads the files that each library without any last listed.
func (a *CompareAnswers) readBefore(ctx context.Context, tx *sql.Tx) error {
	a.before = map[CatalogPath]int64{}
	for _, library := range a.server.Libraries {
		if !a.silent(library.ID) {
			continue
		}
		rows, err := tx.QueryContext(ctx, `SELECT path,size FROM library_files WHERE server_id = ? AND library_id = ?`, a.server.ID, library.ID)
		if err != nil {
			return err
		}
		for rows.Next() {
			key := CatalogPath{LibraryID: library.ID}
			var size int64
			if err := rows.Scan(&key.Path, &size); err != nil {
				return errors.Join(err, rows.Close())
			}
			a.before[key] = size
		}
		if err := errors.Join(rows.Err(), rows.Close()); err != nil {
			return err
		}
	}
	return nil
}

func (a CompareAnswers) library(file ArrFile) string {
	return a.server.VideoLibrary(a.server.Mapping.Apply(file.Path))
}

func (a CompareAnswers) silent(library string) bool {
	return !a.libraries[library] && slices.ContainsFunc(a.server.Libraries, func(l Library) bool {
		return l.ID == library && a.server.SelectedVideoLibrary(l)
	})
}

// gaps lists every empty answer. A library that lost its files is expected to
// list them until no arr file and no open difference needs it.
func (a CompareAnswers) gaps(ctx context.Context, tx *sql.Tx, last *LibraryCompare, open map[string]bool) ([]CompareGap, error) {
	var gaps []CompareGap
	for _, source := range a.sources {
		if !source.listed() {
			gaps = append(gaps, CompareGap{ConnectionID: source.Connection.ID, ListedBefore: last.listedArr(source.Connection), Expected: source.emptied()})
		}
	}
	left, err := a.leftOut(ctx, tx, last)
	if err != nil {
		return nil, err
	}
	gaps = append(gaps, left...)
	for _, library := range a.server.Libraries {
		if !a.silent(library.ID) {
			continue
		}
		gap := CompareGap{ConnectionID: a.server.ID, LibraryID: library.ID}
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM library_files WHERE server_id = ? AND library_id = ?)`, a.server.ID, library.ID).Scan(&gap.ListedBefore); err != nil {
			return nil, err
		}
		if previous, silent := last.gap(a.server.ID, library.ID); silent && previous.ListedBefore {
			gap.ListedBefore = true
		}
		gap.Expected = gap.ListedBefore && (open[library.ID] || a.wanted(library.ID))
		gaps = append(gaps, gap)
	}
	return gaps, nil
}

// leftOut keeps the history of arrs that were compared before and are paused.
func (a CompareAnswers) leftOut(ctx context.Context, tx *sql.Tx, last *LibraryCompare) ([]CompareGap, error) {
	if last == nil {
		return nil, nil
	}
	known := map[string]bool{}
	for id := range last.Sources {
		known[id] = true
	}
	for _, gap := range last.Gaps {
		known[gap.ConnectionID] = gap.LibraryID == ""
	}
	for _, source := range a.sources {
		delete(known, source.Connection.ID)
	}
	var gaps []CompareGap
	for id, arr := range known {
		if !arr {
			continue
		}
		source := Connection{ID: id}
		err := tx.QueryRowContext(ctx, `SELECT arr_generation FROM connections WHERE id = ?`, id).Scan(&source.ArrGeneration)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
		if err == nil && last.listedArr(source) {
			gaps = append(gaps, CompareGap{ConnectionID: id, ListedBefore: true})
		}
	}
	return gaps, nil
}

func (a CompareAnswers) wanted(library string) bool {
	return slices.ContainsFunc(a.sources, func(source CompareSource) bool {
		return slices.ContainsFunc(slices.Concat(source.Titles, source.unread()), func(title ArrTitle) bool {
			return slices.ContainsFunc(title.Files, func(f ArrFile) bool { return a.library(f) == library })
		})
	})
}

// listed reports whether the arr named any file, readable or not.
func (s CompareSource) listed() bool {
	return slices.ContainsFunc(s.Titles, func(t ArrTitle) bool { return t.FilesUnavailable || !t.Removed && len(t.Files) > 0 })
}

// emptied reports an arr that names no file although its stored titles have
// some. Removals that the arr reported have already left the stored titles.
func (s CompareSource) emptied() bool {
	return !s.listed() && slices.ContainsFunc(s.Before, func(t ArrTitle) bool { return !t.Removed && len(t.Files) > 0 })
}

// unread returns the titles whose files this read could not supply, at each
// folder they may use.
func (s CompareSource) unread() []ArrTitle {
	emptied := s.emptied()
	ids := map[int64]bool{}
	var unread []ArrTitle
	for _, title := range s.Titles {
		if emptied || title.FilesUnavailable {
			title.FilesUnavailable, ids[title.ID] = true, true
			unread = append(unread, title)
		}
	}
	for _, before := range s.Before {
		if emptied || ids[before.ID] {
			before.FilesUnavailable = true
			unread = append(unread, before)
		}
	}
	return unread
}

func inFolders(folders map[string]bool, name string) bool {
	for name = path.Clean(name); ; name = path.Dir(name) {
		if folders[name] {
			return true
		}
		if name == path.Dir(name) {
			return false
		}
	}
}

// Answered reports whether the snapshot can judge an arr's files in a library.
func (c *LibraryCompare) Answered(connectionID, libraryID string) bool {
	return !slices.ContainsFunc(c.Gaps, func(g CompareGap) bool {
		if g.LibraryID == "" {
			return g.Expected && g.ConnectionID == connectionID
		}
		return g.LibraryID == libraryID
	})
}

func (c *LibraryCompare) gap(connectionID, libraryID string) (CompareGap, bool) {
	if c == nil {
		return CompareGap{}, false
	}
	i := slices.IndexFunc(c.Gaps, func(g CompareGap) bool { return g.ConnectionID == connectionID && g.LibraryID == libraryID })
	if i < 0 {
		return CompareGap{}, false
	}
	return c.Gaps[i], true
}

// listedArr reports whether the arr had named a file by the last comparison.
func (c *LibraryCompare) listedArr(arr Connection) bool {
	if c == nil {
		return false
	}
	generation, compared := c.Sources[arr.ID]
	if compared && generation != arr.ArrGeneration {
		return false
	}
	if gap, silent := c.gap(arr.ID, ""); silent {
		return gap.ListedBefore
	}
	return compared
}

// introduces tells which differences come from a list that never named a file
// until now. Like a first comparison, its first answer is recorded without
// refreshes.
func (c *LibraryCompare) introduces(server Connection, sources []CompareSource) func(RefreshConfirmation) bool {
	unused := func(connectionID, libraryID string) bool {
		gap, silent := c.gap(connectionID, libraryID)
		return silent && !gap.ListedBefore
	}
	// By arr kind, the title folders of unused arrs and whether any was in use.
	folders, used := map[string]map[string]bool{}, map[string]bool{}
	for _, source := range sources {
		kind := source.Connection.Kind
		if !unused(source.Connection.ID, "") {
			used[kind] = true
			continue
		}
		if folders[kind] == nil {
			folders[kind] = map[string]bool{}
		}
		for _, titles := range [][]ArrTitle{source.Before, source.Titles} {
			for _, title := range titles {
				folders[kind][server.Mapping.Apply(title.Path)] = true
			}
		}
	}
	return func(r RefreshConfirmation) bool {
		if unused(server.ID, r.LibraryID) {
			return true
		}
		if r.ConnectionID != server.ID {
			return unused(r.ConnectionID, "")
		}
		introduced, ok := folders[r.SourceKind]
		return ok && (!used[r.SourceKind] || slices.ContainsFunc(r.Seen, func(f ArrFile) bool { return inFolders(introduced, f.Path) }))
	}
}

func readCompareGaps(ctx context.Context, db rowsReader, serverID, completedAt string) ([]CompareGap, error) {
	rows, err := db.QueryContext(ctx, `SELECT connection_id,library_id,listed_before,expected FROM library_compare_gaps WHERE server_id = ? AND completed_at = ? ORDER BY connection_id,library_id`, serverID, completedAt)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var gaps []CompareGap
	for rows.Next() {
		var gap CompareGap
		if err := rows.Scan(&gap.ConnectionID, &gap.LibraryID, &gap.ListedBefore, &gap.Expected); err != nil {
			return nil, err
		}
		gaps = append(gaps, gap)
	}
	return gaps, rows.Err()
}

func saveCompareGaps(ctx context.Context, tx *sql.Tx, serverID string, at time.Time, gaps []CompareGap) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM library_compare_gaps WHERE server_id = ?`, serverID); err != nil {
		return err
	}
	for _, gap := range gaps {
		if _, err := tx.ExecContext(ctx, `INSERT INTO library_compare_gaps (server_id,connection_id,library_id,completed_at,listed_before,expected) VALUES (?,?,?,?,?,?)`,
			serverID, gap.ConnectionID, gap.LibraryID, at.UTC().Format(time.RFC3339Nano), gap.ListedBefore, gap.Expected); err != nil {
			return err
		}
	}
	return nil
}
