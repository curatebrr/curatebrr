// SPDX-License-Identifier: GPL-2.0-or-later

package requests

import (
	"context"
	"maps"
	"time"

	"github.com/curatebrr/curatebrr/internal/connections"
	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
)

type requestCatalog struct {
	runtime       store.Runtime
	now           time.Time
	compareTimes  map[string]string
	watches       map[string]*store.RequestWatch
	watchesLoaded bool
	connections   map[string]store.Connection
	servers       []*requestCatalogServer
	fileServers   []*requestCatalogServer
	err           error
}

type requestCatalogServer struct {
	connection store.Connection
	selected   []store.Library
	catalog    store.RequestCatalog
}

func (s *Service) newRequestCatalog(ctx context.Context) *requestCatalog {
	return s.catalogFor(ctx, groups.Requests)
}

func (s *Service) catalogFor(ctx context.Context, group groups.Group) *requestCatalog {
	rt, err := s.db.Runtime(ctx)
	if err != nil {
		return &requestCatalog{err: err}
	}
	all, err := s.db.Connections(ctx)
	index := &requestCatalog{runtime: rt, now: s.db.RequestTime(), connections: make(map[string]store.Connection, len(all)), err: err}
	for _, c := range all {
		if !rt.Allows(group, c.ID) || group == groups.Refreshes && !rt.Option(group, groups.Confirmation) {
			continue
		}
		if !rt.Option(group, groups.Mapping) {
			c.Mapping = store.PathMapping{}
		}
		index.connections[c.ID] = c
		if !c.MediaServer() || len(c.SelectedLibraries) == 0 {
			continue
		}
		server := &requestCatalogServer{connection: c}
		if c.FileRefreshServer() {
			index.fileServers = append(index.fileServers, server)
			continue
		}
		for _, library := range c.Libraries {
			if connections.SelectedVideoLibrary(c, library) {
				server.selected = append(server.selected, library)
			}
		}
		index.servers = append(index.servers, server)
	}
	return index
}

func (catalog *requestCatalog) observationServer(row *store.RefreshConfirmation) (store.Connection, bool) {
	server := catalog.connections[row.ServerID]
	if server.FileRefreshServer() && server.Health != nil && server.Health.LastError != "" {
		return server, false
	}
	return server, row.Observation(server).Eligible(server.Revision, server.SelectedLibraries)
}

func (catalog *requestCatalog) comparisonsChanged(times map[string]string) bool {
	changed := !maps.Equal(catalog.compareTimes, times)
	catalog.compareTimes = times
	return changed
}

func (s *Service) loadRequestCatalog(ctx context.Context, server *requestCatalogServer, files []store.ArrFile, identity store.CatalogIdentity) error {
	paths := make([]store.CatalogPath, 0, len(files))
	seen := make(map[store.CatalogPath]bool, len(files))
	for _, file := range files {
		if key, ok := server.mappedFile(file, server.selected); ok && !seen[key] {
			paths = append(paths, key)
			seen[key] = true
		}
	}
	result, err := s.db.ReadRequestCatalog(ctx, server.connection, paths, identity)
	server.catalog = result
	return err
}
