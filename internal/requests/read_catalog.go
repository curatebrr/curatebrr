// SPDX-License-Identifier: GPL-2.0-or-later

package requests

import (
	"context"
	"maps"
	"path"
	"slices"
	"time"

	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
)

type catalogFileKey struct{ library, path string }

type catalogIdentityKey struct {
	identity string
	series   bool
}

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
	connection  store.Connection
	selected    []store.Library
	loaded      bool
	snapshot    *store.LibraryCompare
	snapshotErr error
	files       map[catalogFileKey]int64
	identities  map[catalogIdentityKey][]string
	filesErr    error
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
			if selectedVideoLibrary(c, library) {
				server.selected = append(server.selected, library)
			}
		}
		index.servers = append(index.servers, server)
	}
	return index
}

func (catalog *requestCatalog) observationServer(row *store.RefreshConfirmation) (store.Connection, bool) {
	server := catalog.connections[row.ServerID]
	if !server.MediaServer() || server.Revision != row.ServerRevision || len(server.SelectedLibraries) == 0 {
		return server, false
	}
	if server.FileRefreshServer() && server.Health != nil && server.Health.LastError != "" {
		return server, false
	}
	if server.FileRefreshServer() && (row.LibraryID == "" || row.Origin != "" || row.TargetRevision == "compare") {
		return server, false
	}
	return server, row.LibraryID == "" || slices.Contains(server.SelectedLibraries, row.LibraryID)
}

func (catalog *requestCatalog) invalidateChangedComparisons(times map[string]string) bool {
	if maps.Equal(catalog.compareTimes, times) {
		return false
	}
	for _, server := range catalog.servers {
		id := server.connection.ID
		if catalog.compareTimes[id] != times[id] {
			*server = requestCatalogServer{connection: server.connection, selected: server.selected}
		}
	}
	catalog.compareTimes = times
	return true
}

func (s *Service) loadRequestCatalog(ctx context.Context, server *requestCatalogServer) {
	if server.loaded {
		return
	}
	server.loaded = true
	server.snapshot, server.snapshotErr = s.db.LibraryCompare(ctx, server.connection.ID)
	if server.snapshotErr != nil || server.snapshot == nil || server.snapshot.ServerRevision != server.connection.Revision {
		return
	}
	files, err := s.db.LibraryFiles(ctx, server.connection.ID)
	server.filesErr = err
	if err != nil {
		return
	}
	server.files = make(map[catalogFileKey]int64, len(files))
	server.identities = map[catalogIdentityKey][]string{}
	for _, file := range files {
		server.files[catalogFileKey{file.LibraryID, path.Clean(file.Path)}] = file.Size
		for _, identity := range file.Identities {
			key := catalogIdentityKey{identity, file.Series}
			if !slices.Contains(server.identities[key], file.LibraryID) {
				server.identities[key] = append(server.identities[key], file.LibraryID)
			}
		}
	}
}
