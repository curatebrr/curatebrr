// SPDX-License-Identifier: GPL-2.0-or-later

package store

import (
	"context"
	"database/sql"
	"path"
	"slices"
	"time"
)

// CompareGap names an arr or a selected library whose list had no files.
type CompareGap struct {
	ConnectionID string
	LibraryID    string // Empty for an arr.
	// ListedBefore separates a list that lost its files from one never in use.
	ListedBefore bool
	// Expected keeps the last results while files should still be listed.
	Expected bool
	// AnsweredAt is the last comparison whose list had files, if its results
	// still apply.
	AnsweredAt time.Time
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
	return slices.ContainsFunc(r.Expected, silent) && slices.ContainsFunc(a.replacements(r), silent)
}

// replacements returns the files its arr now lists for r, also after a move.
func (a CompareAnswers) replacements(r RefreshConfirmation) []ArrFile {
	for _, source := range a.sources {
		if source.Connection.ID != r.ConnectionID {
			continue
		}
		for _, title := range source.Titles {
			if title.ID != r.TitleID || title.Removed {
				continue
			}
			moved := !withinFolder(r.Folder, title.Path)
			return slices.DeleteFunc(slices.Clone(title.Files), func(f ArrFile) bool { return !moved && !withinFolder(f.Path, r.Folder) })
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
			emptied := source.emptied()
			gap := CompareGap{ConnectionID: source.Connection.ID, ListedBefore: emptied || last.listedArr(source.Connection), Expected: emptied}
			if emptied && last.listedArr(source.Connection) {
				gap.AnsweredAt = last.answered(a.server, gap)
			}
			gaps = append(gaps, gap)
		}
	}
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
		if gap.Expected {
			gap.AnsweredAt = last.answered(a.server, gap)
		}
		gaps = append(gaps, gap)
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

// AnsweredAt dates the newest results for an arr's files in these libraries. It
// is zero when an empty list left none.
func (c *LibraryCompare) AnsweredAt(connectionID string, libraries []string) time.Time {
	at := c.CompletedAt
	for _, g := range c.Gaps {
		if (g.LibraryID == "" && g.ConnectionID == connectionID && g.Expected || g.LibraryID != "" && slices.Contains(libraries, g.LibraryID)) && g.AnsweredAt.Before(at) {
			at = g.AnsweredAt
		}
	}
	return at
}

// answered returns when this comparison's results for a now empty list were read.
func (c *LibraryCompare) answered(server Connection, now CompareGap) time.Time {
	if c == nil || c.ServerRevision != server.Revision {
		return time.Time{}
	}
	if before, silent := c.gap(now.ConnectionID, now.LibraryID); silent {
		return before.AnsweredAt
	}
	return c.CompletedAt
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
	if generation, compared := c.Sources[arr.ID]; !compared || generation != arr.ArrGeneration {
		return false
	}
	gap, silent := c.gap(arr.ID, "")
	return !silent || gap.ListedBefore
}

// introduces reports that r comes from a list that never named a file until
// now. Like a first comparison, its first answer is recorded without refreshes.
func (c *LibraryCompare) introduces(server Connection, sources []CompareSource, r RefreshConfirmation) bool {
	unused := func(connectionID, libraryID string) bool {
		gap, silent := c.gap(connectionID, libraryID)
		return silent && !gap.ListedBefore
	}
	if unused(server.ID, r.LibraryID) {
		return true
	}
	if r.ConnectionID != server.ID {
		return unused(r.ConnectionID, "")
	}
	introduced, used := false, false
	for _, source := range sources {
		if source.Connection.Kind != r.SourceKind {
			continue
		}
		if !unused(source.Connection.ID, "") {
			used = true
			continue
		}
		introduced = true
		if slices.ContainsFunc(slices.Concat(source.Before, source.Titles), func(title ArrTitle) bool {
			folder := server.Mapping.Apply(title.Path)
			return slices.ContainsFunc(r.Seen, func(f ArrFile) bool { return withinFolder(f.Path, folder) })
		}) {
			return true
		}
	}
	return introduced && !used
}

func readCompareGaps(ctx context.Context, db rowsReader, serverID, completedAt string) ([]CompareGap, error) {
	rows, err := db.QueryContext(ctx, `SELECT connection_id,library_id,listed_before,expected,answered_at FROM library_compare_gaps WHERE server_id = ? AND completed_at = ? ORDER BY connection_id,library_id`, serverID, completedAt)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var gaps []CompareGap
	for rows.Next() {
		var gap CompareGap
		var answered string
		if err := rows.Scan(&gap.ConnectionID, &gap.LibraryID, &gap.ListedBefore, &gap.Expected, &answered); err != nil {
			return nil, err
		}
		if answered != "" {
			if gap.AnsweredAt, err = time.Parse(time.RFC3339Nano, answered); err != nil {
				return nil, err
			}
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
		var answered string
		if !gap.AnsweredAt.IsZero() {
			answered = gap.AnsweredAt.UTC().Format(time.RFC3339Nano)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO library_compare_gaps (server_id,connection_id,library_id,completed_at,listed_before,expected,answered_at) VALUES (?,?,?,?,?,?,?)`,
			serverID, gap.ConnectionID, gap.LibraryID, at.UTC().Format(time.RFC3339Nano), gap.ListedBefore, gap.Expected, answered); err != nil {
			return err
		}
	}
	return nil
}
