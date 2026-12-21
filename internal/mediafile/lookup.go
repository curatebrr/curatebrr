// SPDX-License-Identifier: GPL-2.0-or-later

package mediafile

import (
	"context"
	"net/url"
	"strconv"
	"strings"
)

// Catalog binds a fresh set of selection IDs and their native view IDs to one server.
type Catalog struct {
	ServerID string
	Views    map[string]string
	ValidID  func(string) bool
	Invalid  error
	Items    string
	Read     func(context.Context, string, url.Values, any) error
}

type item struct {
	ID, ServerID, ParentID, Type, Path string
	IsFolder                           *bool
	MediaSources                       []struct {
		Path string
		Size int64
	}
}

type folder struct{ id, path string }

type search struct {
	Catalog
	paths   []string
	matches map[string]Match
	seen    map[string]bool
}

// Lookup returns only covered paths, in input order. Any incomplete or ambiguous
// listing invalidates the whole lookup, including possible misses.
func (c Catalog) Lookup(ctx context.Context, selected, paths []string) ([]Match, error) {
	s := search{Catalog: c, matches: make(map[string]Match), seen: make(map[string]bool)}
	requested := make(map[string]bool, len(paths))
	for _, name := range paths {
		if !validPath(name) {
			return nil, c.Invalid
		}
		if !requested[name] {
			requested[name] = true
			s.paths = append(s.paths, name)
		}
	}
	for _, library := range selected {
		view := c.Views[library]
		if view == "" || s.seen[view] {
			return nil, c.Invalid
		}
		s.seen[view] = true
		if err := s.lookupView(ctx, library, view); err != nil {
			return nil, err
		}
	}
	result := make([]Match, 0, len(s.matches))
	for _, name := range s.paths {
		if match, ok := s.matches[name]; ok {
			result = append(result, match)
		}
	}
	return result, nil
}

func (s *search) lookupView(ctx context.Context, library, view string) error {
	queue := []folder{{id: view}}
	childrenByParent := make(map[string][]string)
	for len(queue) > 0 {
		parent := queue[0]
		queue = queue[1:]
		err := s.children(ctx, parent, func(child item) error {
			if parent.id == view && child.ParentID != view && child.ParentID != "" {
				childrenByParent[child.ParentID] = append(childrenByParent[child.ParentID], child.Path)
			}
			if !*child.IsFolder {
				return s.leaf(ctx, library, child)
			}
			descend, err := s.cover(library, child.Path)
			if descend {
				queue = append(queue, folder{id: child.ID, path: child.Path})
			}
			return err
		})
		if err != nil {
			return err
		}
	}
	// A Movies view may list /movies/Title/Title.mkv directly under the
	// physical /movies item. Only its authenticated detail proves the root.
	for _, name := range s.paths {
		if s.matches[name].LibraryID != library {
			return s.coverParents(ctx, library, childrenByParent)
		}
	}
	return nil
}

func (s *search) coverParents(ctx context.Context, library string, childrenByParent map[string][]string) error {
	for id, children := range childrenByParent {
		parent, err := s.detail(ctx, id)
		if err != nil {
			return err
		}
		if parent.Type != "Folder" || !*parent.IsFolder {
			return s.Invalid
		}
		for _, child := range children {
			if !strings.HasPrefix(child, parent.Path+"/") {
				return s.Invalid
			}
		}
		if _, err := s.cover(library, parent.Path); err != nil {
			return err
		}
	}
	return nil
}

func (s *search) cover(library, dir string) (bool, error) {
	covered := false
	for _, name := range s.paths {
		if name == dir {
			return false, s.Invalid
		}
		if !strings.HasPrefix(name, dir+"/") {
			continue
		}
		covered = true
		if match, ok := s.matches[name]; ok {
			if match.LibraryID != library {
				return false, s.Invalid
			}
			continue
		}
		s.matches[name] = Match{LibraryID: library, Path: name}
	}
	return covered, nil
}

func (s *search) children(ctx context.Context, parent folder, visit func(item) error) error {
	query := url.Values{
		"ParentId": {parent.id}, "Recursive": {"false"},
		"Fields": {"Path,ParentId,MediaSources"}, "Limit": {"100"},
	}
	total := -1
	for start := 0; ; {
		query.Set("StartIndex", strconv.Itoa(start))
		var page struct {
			Items                        []item
			TotalRecordCount, StartIndex *int
		}
		if err := s.Read(ctx, s.Items, query, &page); err != nil {
			return err
		}
		if page.Items == nil || page.TotalRecordCount == nil ||
			(page.StartIndex != nil && *page.StartIndex != start) ||
			(total >= 0 && *page.TotalRecordCount != total) {
			return s.Invalid
		}
		total = *page.TotalRecordCount
		if total < start || len(page.Items) > total-start || (len(page.Items) == 0 && start != total) {
			return s.Invalid
		}
		for _, child := range page.Items {
			if !s.valid(child) || s.seen[child.ID] || (parent.path != "" &&
				(child.ParentID != parent.id || !strings.HasPrefix(child.Path, parent.path+"/"))) {
				return s.Invalid
			}
			s.seen[child.ID] = true
			if err := visit(child); err != nil {
				return err
			}
		}
		start += len(page.Items)
		if start == total {
			return nil
		}
	}
}

func (s *search) valid(i item) bool {
	return s.ValidID(i.ID) && strings.EqualFold(i.ServerID, s.ServerID) &&
		i.IsFolder != nil && validPath(i.Path) && i.Type != "CollectionFolder" &&
		(i.Type != "Folder" || *i.IsFolder)
}

func (s *search) detail(ctx context.Context, id string) (item, error) {
	if !s.ValidID(id) {
		return item{}, s.Invalid
	}
	var detail item
	if err := s.Read(ctx, s.Items+"/"+id, nil, &detail); err != nil {
		return item{}, err
	}
	if !s.valid(detail) || !strings.EqualFold(detail.ID, id) {
		return item{}, s.Invalid
	}
	return detail, nil
}

func (s *search) claimed(library, name string) bool {
	match, exists := s.matches[name]
	return exists && (match.LibraryID != library || match.ItemID != "")
}

func (s *search) leaf(ctx context.Context, library string, child item) error {
	listed, ok := child.sources()
	if !ok && len(child.MediaSources) > 0 {
		return s.Invalid
	}
	matched := false
	for _, name := range s.paths {
		if _, found := listed[name]; found || child.Path == name {
			if s.claimed(library, name) {
				return s.Invalid
			}
			matched = true
		}
	}
	if !matched {
		return nil
	}
	detail, err := s.detail(ctx, child.ID)
	if err != nil {
		return err
	}
	if *detail.IsFolder || detail.Path != child.Path || (detail.ParentID != "" && detail.ParentID != child.ParentID) {
		return s.Invalid
	}
	sources, ok := detail.sources()
	if !ok {
		return s.Invalid
	}
	for _, name := range s.paths {
		size, found := sources[name]
		if !found {
			if _, expected := listed[name]; expected {
				return s.Invalid
			}
			continue
		}
		if s.claimed(library, name) {
			return s.Invalid
		}
		s.matches[name] = Match{LibraryID: library, Path: name, ItemID: child.ID, Size: size}
	}
	return nil
}

func (i item) sources() (map[string]int64, bool) {
	paths := make(map[string]int64, len(i.MediaSources))
	for _, source := range i.MediaSources {
		if _, duplicate := paths[source.Path]; duplicate || !validPath(source.Path) || source.Size < 0 {
			return nil, false
		}
		paths[source.Path] = source.Size
	}
	_, ok := paths[i.Path]
	return paths, ok
}
