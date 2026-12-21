// SPDX-License-Identifier: GPL-2.0-or-later

package dispatch

import (
	"context"
	"errors"
	"net/http"
	"path"
	"slices"
	"time"

	"github.com/curatebrr/curatebrr/internal/connections"
	"github.com/curatebrr/curatebrr/internal/emby"
	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/jellyfin"
	"github.com/curatebrr/curatebrr/internal/mediafile"
	"github.com/curatebrr/curatebrr/internal/store"
)

type fileClient interface {
	Lookup(context.Context, []string, []string) ([]mediafile.Match, error)
	Modified(context.Context, []string) error
}

func fileClientFor(c store.Connection, credential string, transport http.RoundTripper) (fileClient, error) {
	if c.Kind == "jellyfin" {
		return jellyfin.New(c, credential, 15*time.Second, transport)
	}
	return emby.New(c, credential, 15*time.Second, transport)
}

func refreshPath(c store.Connection, name string) (string, bool) {
	if !c.FileRefreshServer() {
		return connections.EligiblePath(c, name)
	}
	mapped := connections.MappedPath(c.Mapping, name)
	return mapped, len(c.SelectedLibraries) > 0 && path.IsAbs(mapped)
}

func fileRateLimited(err error) bool {
	j, jok := errors.AsType[*jellyfin.Error](err)
	e, eok := errors.AsType[*emby.Error](err)
	return jok && j.StatusCode == http.StatusTooManyRequests || eok && e.StatusCode == http.StatusTooManyRequests
}

func (s *delivery) refreshFiles(ctx context.Context, c store.Connection, credential string, targets []store.RefreshConfirmation, guard func(context.Context) error) ([]store.RefreshConfirmation, error) {
	client, err := fileClientFor(c, credential, s.transportFor(c, ""))
	if err != nil {
		return nil, err
	}
	byPath := make(map[string][]store.FileChange)
	var paths []string
	for _, r := range targets {
		for _, change := range r.Changes {
			name := connections.MappedPath(c.Mapping, change.Path)
			if _, ok := byPath[name]; !ok {
				paths = append(paths, name)
			}
			byPath[name] = append(byPath[name], change)
		}
	}
	if len(paths) == 0 {
		return nil, nil
	}
	for _, r := range targets {
		for _, f := range r.Expected {
			name := connections.MappedPath(c.Mapping, f.Path)
			if _, exists := byPath[name]; !exists {
				byPath[name] = nil
				paths = append(paths, name)
			}
		}
	}
	matches, err := client.Lookup(ctx, c.SelectedLibraries, paths)
	if err != nil {
		return nil, err
	}
	// Restricted Jellyfin uses the file monitor for both hits and misses.
	// Emby supports leaf refresh. A denial never changes the chosen method.
	embyClient, useItemRefresh := client.(*emby.Client)
	covered := make(map[string]string)
	var modified []string
	ids := make(map[string][]store.FileChange)
	var order []string
	var notices []store.FileChange
	for _, m := range matches {
		covered[m.Path] = m.LibraryID
		changes := byPath[m.Path]
		if !slices.ContainsFunc(changes, func(f store.FileChange) bool { return !f.Sent }) {
			continue
		}
		if !useItemRefresh || m.ItemID == "" {
			modified = append(modified, m.Path)
			notices = append(notices, changes...)
		} else {
			if _, ok := ids[m.ItemID]; !ok {
				order = append(order, m.ItemID)
			}
			ids[m.ItemID] = append(ids[m.ItemID], changes...)
		}
	}
	records := targets[:0]
	for _, r := range targets {
		r.Changes = slices.DeleteFunc(r.Changes, func(f store.FileChange) bool { return covered[connections.MappedPath(c.Mapping, f.Path)] == "" })
		if len(r.Changes) == 0 {
			continue
		}
		for _, f := range r.Changes {
			library := covered[connections.MappedPath(c.Mapping, f.Path)]
			if r.LibraryID != "" && r.LibraryID != library {
				return nil, errors.New("file changes span multiple selected libraries")
			}
			r.LibraryID = library
		}
		r.Expected = slices.DeleteFunc(r.Expected, func(f store.ArrFile) bool { return covered[connections.MappedPath(c.Mapping, f.Path)] != r.LibraryID })
		r.Absent = slices.DeleteFunc(r.Absent, func(name string) bool { return covered[connections.MappedPath(c.Mapping, name)] != r.LibraryID })
		r.Removal = len(r.Absent) > 0 && len(r.Expected) == 0
		records = append(records, r)
	}
	record := func(changes []store.FileChange) error {
		if err := s.db.RecordFileDelivery(ctx, c, changes); err != nil {
			return errors.Join(errRefreshDeferred, err)
		}
		return nil
	}
	for _, id := range order {
		if err := guard(ctx); err != nil {
			return nil, err
		}
		if err := embyClient.RefreshItem(ctx, id); err != nil {
			return nil, err
		}
		if err := record(ids[id]); err != nil {
			return nil, err
		}
	}
	if len(modified) > 0 {
		if err := guard(ctx); err != nil {
			return nil, err
		}
		if err := client.Modified(ctx, modified); err != nil {
			return nil, err
		}
		if err := record(notices); err != nil {
			return nil, err
		}
	}
	return records, nil
}

func (s *Service) fileEvidence(ctx context.Context, c store.Connection, credential string, r store.RefreshConfirmation) ([]store.ArrFile, error) {
	client, err := fileClientFor(c, credential, s.refreshTransport(c, groups.Confirmation))
	if err != nil {
		return nil, err
	}
	names := make(map[string]bool)
	var paths []string
	for _, f := range r.Expected {
		names[connections.MappedPath(c.Mapping, f.Path)] = true
	}
	for _, f := range r.Absent {
		names[connections.MappedPath(c.Mapping, f)] = true
	}
	for name := range names {
		paths = append(paths, name)
	}
	matches, err := client.Lookup(ctx, []string{r.LibraryID}, paths)
	if observer, ok := s.gate.(interface {
		Observe(context.Context, store.Connection, error) error
	}); ok {
		err = errors.Join(err, observer.Observe(ctx, c, err))
	}
	if err != nil {
		return nil, err
	}
	var files []store.ArrFile
	for _, m := range matches {
		if m.LibraryID != r.LibraryID || !names[m.Path] {
			return nil, errors.New("invalid file evidence")
		}
		delete(names, m.Path)
		if m.ItemID != "" {
			files = append(files, store.ArrFile{Path: m.Path, Size: m.Size})
		}
	}
	if len(names) != 0 {
		return nil, errors.New("selected library coverage unavailable")
	}
	return files, nil
}
