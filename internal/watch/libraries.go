// SPDX-License-Identifier: GPL-2.0-or-later

package watch

import (
	"context"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/curatebrr/curatebrr/internal/plex"
	"github.com/curatebrr/curatebrr/internal/silo"
	"github.com/curatebrr/curatebrr/internal/store"
)

type libraryCacheKey struct{ id, revision string }

// LibraryCounts is one server's selected libraries at the time of the last successful read.
type LibraryCounts struct {
	CountedAt time.Time      `json:"countedAt"`
	Items     []LibraryCount `json:"items"`
}

// LibraryCount includes only applicable media types. A nil total means unknown.
type LibraryCount struct {
	ID     string            `json:"id"`
	Name   string            `json:"name"`
	Counts map[string]*int64 `json:"counts"`
}

// LibraryCounts shares one successful read per server revision for five minutes.
func (s *Service) LibraryCounts(ctx context.Context, id string) (LibraryCounts, error) {
	if err := s.lock(ctx, "libraries:"+id); err != nil {
		return LibraryCounts{}, err
	}
	defer s.unlock("libraries:" + id)
	c, key, err := s.db.ConnectionWithCredential(ctx, id)
	if err != nil {
		return LibraryCounts{}, err
	}
	if c.Kind != "plex" && c.Kind != "silo" {
		return LibraryCounts{}, store.ErrConnectionNotFound
	}
	rt, err := s.db.Runtime(ctx)
	if err != nil {
		return LibraryCounts{}, err
	}
	if !rt.Active(id) {
		return LibraryCounts{}, store.ErrConnectionNotFound
	}
	transport := store.Guard(s.db, s.transport, func(current store.Runtime) bool { return current.Active(id) })
	cacheKey := libraryCacheKey{id, c.CredentialRevision}
	now := s.now()
	s.cacheMu.Lock()
	maps.DeleteFunc(s.countsCache, func(_ libraryCacheKey, v LibraryCounts) bool { return now.Sub(v.CountedAt) >= 5*time.Minute })
	cached, ok := s.countsCache[cacheKey]
	s.cacheMu.Unlock()
	if ok {
		return cached, nil
	}
	var total func(context.Context, string, string) (*int64, error)
	if c.Kind == "plex" {
		client, err := plex.New(c, key, 15*time.Second, s.log, transport)
		if err != nil {
			return LibraryCounts{}, err
		}
		c.Libraries, err = client.LibrariesWithTypes(ctx)
		if err != nil {
			return LibraryCounts{}, err
		}
		total = client.LibraryTotal
	} else {
		client, err := silo.New(c, key, 15*time.Second, s.log, transport)
		if err != nil {
			return LibraryCounts{}, err
		}
		total = client.LibraryTotal
	}
	items := make([]LibraryCount, 0, len(c.SelectedLibraries))
	var wg sync.WaitGroup
	var mu sync.Mutex
	var readErr error
	for _, lib := range c.Libraries {
		if !slices.Contains(c.SelectedLibraries, lib.ID) {
			continue
		}
		counts := make(map[string]*int64)
		items = append(items, LibraryCount{ID: lib.ID, Name: lib.Name, Counts: counts})
		for _, kind := range countTypes(lib.Type) {
			wg.Go(func() {
				value, err := total(ctx, lib.ID, kind)
				mu.Lock()
				defer mu.Unlock()
				if err != nil {
					readErr = err
					return
				}
				counts[kind] = value
			})
		}
	}
	wg.Wait()
	if readErr != nil {
		s.log.Warn().Err(readErr).Str("server", c.Kind).Str("connection", id).Msg("Library counts unavailable")
		return LibraryCounts{}, readErr
	}
	result := LibraryCounts{CountedAt: s.now().UTC(), Items: items}
	s.cacheMu.Lock()
	s.countsCache[cacheKey] = result
	s.cacheMu.Unlock()
	return result, nil
}

func countTypes(library string) []string {
	switch library {
	case "movie", "movies":
		return []string{"movie"}
	case "series", "show":
		return []string{"series", "season", "episode"}
	case "music", "artist":
		return []string{"artist", "album", "track"}
	case "mixed", "":
		return []string{"movie", "series", "season", "episode"}
	}
	return nil
}
