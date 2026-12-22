// SPDX-License-Identifier: GPL-2.0-or-later

package requests

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/curatebrr/curatebrr/internal/connections"
	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
)

type requestCatalog struct {
	runtime     store.Runtime
	now         time.Time
	videos      map[string]map[string]*store.RequestVideo
	watches     map[string]*store.RequestWatch
	connections map[string]store.Connection
	servers     []*requestCatalogServer
	fileServers []*requestCatalogServer
	err         error
}

type requestCatalogServer struct {
	connection store.Connection
	selected   []store.Library
	catalog    store.CatalogBatch
}

func (s *Service) submittedCatalog(ctx context.Context, owner string, rows ...store.SavedRequest) *requestCatalog {
	catalog := &requestCatalog{}
	err := s.db.ReadRequests(ctx, func(snapshot *store.RequestSnapshot) error {
		catalog = s.catalogFor(snapshot, groups.Requests)
		if len(rows) == 0 {
			return nil
		}
		var filter store.RequestFilter
		if len(rows) == 1 {
			filter.RequestID = rows[0].ID
		}
		return s.prepareSaved(ctx, snapshot, catalog, rows, owner, filter)
	})
	catalog.err = err
	return catalog
}

func (s *Service) catalogFor(snapshot *store.RequestSnapshot, group groups.Group) *requestCatalog {
	rt, all := snapshot.Runtime, snapshot.Connections
	index := &requestCatalog{runtime: rt, now: s.db.RequestTime(), connections: make(map[string]store.Connection, len(all))}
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

type videoLookup struct {
	source     string
	generation int64
	identity   string
	arrID      int64
	scope      *store.SeriesProgress
}

func savedVideos(rows []store.SavedRequest) []videoLookup {
	var videos []videoLookup
	for _, row := range rows {
		if row.DecodeErr != nil {
			continue
		}
		var saved struct {
			ID int64 `json:"id"`
		}
		if m := row.Movie; m != nil {
			if json.Unmarshal(m.Movie, &saved) == nil {
				videos = append(videos, videoLookup{m.ConnectionID, m.ArrGeneration, "tmdb:" + strconv.FormatInt(m.TMDBID, 10), saved.ID, nil})
			}
		}
		if v := row.Series; v != nil {
			if json.Unmarshal(v.Series, &saved) == nil {
				videos = append(videos, videoLookup{v.ConnectionID, v.ArrGeneration, "tvdb:" + strconv.FormatInt(v.TVDBID, 10), saved.ID, seriesScope(v)})
			}
		}
	}
	return videos
}

func seriesScope(v *store.SeriesRequest) *store.SeriesProgress {
	if !v.AllSeasons && len(v.Seasons) == 0 {
		return nil
	}
	return &v.Progress
}

type catalogReader interface {
	Catalog(context.Context, store.Connection, []store.CatalogPath, []store.CatalogIdentity) (store.CatalogBatch, error)
}

type videoReader interface {
	catalogReader
	Videos(context.Context, store.Connection, map[string]int64, bool) (map[string]*store.RequestVideo, error)
}

func (catalog *requestCatalog) loadVideos(ctx context.Context, snapshot videoReader, lookups []videoLookup) error {
	requested := map[string]map[string]int64{}
	for _, key := range lookups {
		source, ok := catalog.connections[key.source]
		movie := source.Kind == "radarr" && strings.HasPrefix(key.identity, "tmdb:")
		series := source.Kind == "sonarr" && strings.HasPrefix(key.identity, "tvdb:")
		if !ok || source.ArrGeneration != key.generation || !movie && !series {
			continue
		}
		if requested[key.source] == nil {
			requested[key.source] = map[string]int64{}
		}
		requested[key.source][key.identity] = key.arrID
	}
	catalog.videos = make(map[string]map[string]*store.RequestVideo)
	for id, ids := range requested {
		rows, err := snapshot.Videos(ctx, catalog.connections[id], ids, len(catalog.servers)+len(catalog.fileServers) > 0)
		if err != nil {
			return err
		}
		catalog.videos[id] = rows
	}
	var files []store.ArrFile
	keys := map[store.CatalogIdentity]bool{}
	for _, key := range lookups {
		item := catalog.videos[key.source][key.identity]
		if item == nil || item.DecodeErr != nil || key.generation != catalog.connections[key.source].ArrGeneration {
			continue
		}
		keys[store.CatalogIdentity{ExternalID: key.identity, Series: catalog.connections[key.source].Kind == "sonarr"}] = true
		if item.Title != nil {
			files = append(files, scopedFiles(item.Title.Files, key.scope)...)
		}
	}
	if len(keys) == 0 {
		return nil
	}
	return catalog.loadCatalogs(ctx, snapshot, files, slices.Collect(maps.Keys(keys)))
}

func (catalog *requestCatalog) loadCatalogs(ctx context.Context, snapshot catalogReader, files []store.ArrFile, identities []store.CatalogIdentity) error {
	for _, server := range catalog.servers {
		if err := server.load(ctx, snapshot, files, identities); err != nil {
			return err
		}
	}
	return nil
}

func (server *requestCatalogServer) load(ctx context.Context, snapshot catalogReader, files []store.ArrFile, identities []store.CatalogIdentity) error {
	paths := make(map[store.CatalogPath]bool, len(files))
	for _, file := range files {
		if key, ok := server.mappedFile(file, server.selected); ok {
			paths[key] = true
		}
	}
	result, err := snapshot.Catalog(ctx, server.connection, slices.Collect(maps.Keys(paths)), identities)
	if err != nil {
		return err
	}
	server.catalog = result
	return nil
}
