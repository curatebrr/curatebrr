// SPDX-License-Identifier: GPL-2.0-or-later

package requests

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
)

const (
	// artistIDsTTL bounds how often History and Watching read each Lidarr library.
	artistIDsTTL = 10 * time.Minute
	// artistIDsRetry waits less after a failed read, so links return soon after Lidarr does.
	artistIDsRetry = time.Minute
	// artistIDsTimeout caps one read so a slow Lidarr cannot hold History.
	artistIDsTimeout = 10 * time.Second
)

type artistIDCache struct {
	mu       sync.Mutex
	revision int64
	ids      map[string]string
	err      error
	read     time.Time
}

// ArtistIDs maps each lower-cased Lidarr artist name to its MusicBrainz artist ID,
// so a track play, which names its artist only by name, can link to the artist page.
// A name that two artists share maps to neither, so a track never links to the wrong page.
// The map is shared and must not be changed.
func (s *Service) ArtistIDs(ctx context.Context) (map[string]string, error) {
	s.artistIDs.mu.Lock()
	defer s.artistIDs.mu.Unlock()
	rt, err := s.db.Runtime(ctx)
	if err != nil {
		return nil, err
	}
	if !rt.Ready(groups.Requests) {
		return nil, nil
	}
	revision := rt.Revisions[groups.Requests]
	now := s.clock.Now()
	wait := artistIDsTTL
	if s.artistIDs.err != nil {
		wait = artistIDsRetry
	}
	if s.artistIDs.revision == revision && !s.artistIDs.read.IsZero() && now.Sub(s.artistIDs.read) < wait {
		return s.artistIDs.ids, s.artistIDs.err
	}
	// One caller reads for all; a caller that leaves must not fail the shared read.
	read, cancel := context.WithTimeout(context.WithoutCancel(ctx), artistIDsTimeout)
	defer cancel()
	s.artistIDs.revision = revision
	ids, err := s.readArtistIDs(read, rt)
	if err != nil {
		s.log.Warn().Err(err).Msg("Lidarr artists unavailable")
	}
	s.artistIDs.ids, s.artistIDs.err, s.artistIDs.read = ids, err, now
	return ids, err
}

func (s *Service) readArtistIDs(ctx context.Context, rt store.Runtime) (map[string]string, error) {
	connections, err := s.db.Connections(ctx)
	if err != nil {
		return nil, err
	}
	ids := map[string]string{}
	shared := map[string]bool{}
	var failures error
	for _, c := range connections {
		if c.Kind != "lidarr" || !rt.Allows(groups.Requests, c.ID) {
			continue
		}
		// The key goes only to the address stored with it, even if the connection moved meanwhile.
		c, key, err := s.db.ConnectionWithCredential(ctx, c.ID)
		if err != nil {
			failures = errors.Join(failures, err)
			continue
		}
		var artists []Artist
		if err := s.exchange(ctx, c, key, "GET", "/api/v1/artist", nil, nil, &artists); err != nil {
			failures = errors.Join(failures, err)
			continue
		}
		for _, artist := range artists {
			name, id := strings.ToLower(artist.ArtistName), strings.ToLower(artist.ForeignArtistID)
			if name == "" || id == "" {
				continue
			}
			if known, ok := ids[name]; ok && known != id {
				shared[name] = true
			}
			ids[name] = id
		}
	}
	// A library that did not answer may share any name, so no name is known to be unique.
	if failures != nil {
		return nil, failures
	}
	for name := range shared {
		delete(ids, name)
	}
	return ids, nil
}
