// SPDX-License-Identifier: GPL-2.0-or-later

package requests

import (
	"context"
	"errors"
	"net/url"
	"slices"
	"time"

	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/plex"
	"github.com/curatebrr/curatebrr/internal/silo"
	"github.com/curatebrr/curatebrr/internal/store"
)

func (s *Service) videoLinks(ctx context.Context, identity string, info *requestInfo, catalog *requestCatalog) {
	for i := range info.MediaServers {
		evidence := &info.MediaServers[i]
		server := catalog.connections[evidence.ConnectionID]
		if server.FileRefreshServer() || !slices.ContainsFunc(server.Libraries, func(library store.Library) bool {
			return library.ID == evidence.LibraryID && (library.Type == "movie" || library.Type == "movies" || library.Type == "show" || library.Type == "series" || library.Type == "mixed")
		}) {
			continue
		}
		reader := s.guarded(func(rt store.Runtime) bool { return rt.Allows(groups.Requests, server.ID) })
		link, err := reader.videoLink(ctx, server, evidence.LibraryID, identity, info.Kind == "series")
		if err != nil {
			s.log.Debug().Err(err).Str("connectionId", server.ID).Str("libraryId", evidence.LibraryID).Str("identity", identity).Msg("Native title link omitted")
		}
		evidence.NativeURL = link
	}
}

func (s *Service) videoLink(ctx context.Context, server store.Connection, libraryID, identity string, series bool) (string, error) {
	current, credential, err := s.db.ConnectionWithCredential(ctx, server.ID)
	if err != nil {
		return "", err
	}
	if current.Revision != server.Revision || current.CredentialRevision != server.CredentialRevision {
		return "", errors.New("connection changed during read")
	}
	switch server.Kind {
	case "plex":
		client, err := plex.New(current, credential, 15*time.Second, s.log, s.transport)
		if err != nil {
			return "", err
		}
		guid, err := s.db.PlexGUID(ctx, server.ID, libraryID, identity)
		if err != nil {
			return "", err
		}
		kind := "1"
		if series {
			kind = "2"
		}
		ratingKey := ""
		if guid != "" {
			ratingKey, err = client.KeyByGUID(ctx, libraryID, kind, guid, identity)
		}
		if guid == "" || err != nil {
			if err != nil {
				s.log.Debug().Err(err).Str("connectionId", server.ID).Msg("Plex GUID lookup failed; using title lookup")
			}
			var observedGUID string
			ratingKey, observedGUID, err = client.VideoKey(ctx, libraryID, identity, series)
			if err == nil || errors.Is(err, plex.ErrNotFound) {
				writeErr := s.db.RecordPlexGUIDs(ctx, server.ID, []store.PlexGUID{{LibraryID: libraryID, Identity: identity, GUID: observedGUID}}, s.clock.Now())
				if writeErr != nil {
					s.log.Debug().Err(writeErr).Str("connectionId", server.ID).Msg("Plex GUID self-heal failed")
				}
			}
		}
		if err != nil {
			return "", err
		}
		reader := musicStatusReader{Service: s}
		machine, err := reader.serverIdentity(ctx, current, credential)
		if err != nil {
			return "", err
		}
		return musicNativeURL(current.URL, machine, ratingKey), nil
	case "silo":
		client, err := silo.New(current, credential, 15*time.Second, s.log, s.transport)
		if err != nil {
			return "", err
		}
		id, err := client.VideoID(ctx, libraryID, identity, series)
		if err != nil {
			return "", err
		}
		base, err := url.Parse(publicURL(current.URL))
		if err != nil {
			return "", err
		}
		return base.JoinPath("item", id).String(), nil
	}
	return "", nil
}
