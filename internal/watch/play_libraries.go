// SPDX-License-Identifier: GPL-2.0-or-later

package watch

import (
	"cmp"
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/plex"
	"github.com/curatebrr/curatebrr/internal/silo"
	"github.com/curatebrr/curatebrr/internal/store"
)

type libraryPass struct {
	revision, serverID string
	gone               map[string]int64
}

// plexLibraryBatch keeps each Plex metadata read inside the 15-second request timeout. Plex took
// about 23 seconds to answer 500 keys and under 5 seconds for 100.
const plexLibraryBatch = 50

func playItemKey(g store.PlayLibraryGap) string {
	if g.NativeItemID != nil && *g.NativeItemID != "" {
		return *g.NativeItemID
	}
	if g.Source != "recorder" {
		return ""
	}
	sessionAndKey, _, _ := strings.CutLast(g.NativeID, ":")
	_, key, _ := strings.CutLast(sessionAndKey, ":")
	return key
}

type libraryServer interface {
	Identity(context.Context) (string, error)
	Libraries(context.Context) ([]store.Library, error)
}

func (s *Service) fillPlayLibraries(ctx context.Context, id string, pass *libraryPass) error {
	c, key, err := s.db.ConnectionWithCredential(ctx, id)
	if err != nil {
		return err
	}
	if c.Kind != "plex" && c.Kind != "silo" {
		return nil
	}
	rt, err := s.db.Runtime(ctx)
	if err != nil || !rt.Allows(groups.Playback, id) || !rt.Option(groups.Playback, groups.Recording) {
		return err
	}
	ctx = rt.PlaybackContext(ctx)
	hasPlays, err := s.db.HasPlays(ctx, c.Kind)
	if err != nil || !hasPlays {
		return err
	}
	var client libraryServer
	if c.Kind == "plex" {
		client, err = plex.New(c, key, 15*time.Second, s.log, s.playbackTransport(rt, id))
	} else {
		client, err = silo.New(c, key, 15*time.Second, s.log, s.playbackTransport(rt, id), silo.WithRequestInterval(s.siloInterval), silo.WithRateLimitRetry())
	}
	if err != nil {
		return err
	}
	serverID, err := client.Identity(ctx)
	if err != nil {
		return err
	}
	if pass.revision != c.CredentialRevision || pass.serverID != serverID {
		*pass = libraryPass{revision: c.CredentialRevision, serverID: serverID, gone: map[string]int64{}}
	}
	libraries, err := client.Libraries(ctx)
	if err != nil {
		return err
	}
	if err := s.db.SaveWatchLibraries(ctx, c, serverID, libraries, nil); err != nil {
		return err
	}
	names := map[string]string{}
	for _, lib := range libraries {
		names[lib.ID] = lib.Name
	}
	gaps, err := s.db.PlayLibraryGaps(ctx, c.Kind, serverID)
	if err != nil {
		return err
	}
	items := map[string][]store.PlayLibraryGap{}
	for _, gap := range gaps {
		item := playItemKey(gap)
		if item == "" || item == "." || item == ".." || (c.Kind == "plex" && strings.ContainsAny(item, "/,")) {
			continue
		}
		items[item] = append(items[item], gap)
	}
	for item, group := range items {
		if pass.gone[item] >= newestPlay(group) {
			delete(items, item)
		}
	}
	keys := slices.Sorted(maps.Keys(items))
	batchSize := 1
	if c.Kind == "plex" {
		batchSize = plexLibraryBatch
	}
	for batch := range slices.Chunk(keys, batchSize) {
		found, err := itemLibraries(ctx, client, batch)
		if failure, ok := errors.AsType[*silo.Error](err); ok && errors.Is(err, silo.ErrResponse) && failure.StatusCode >= 400 && failure.StatusCode < 500 {
			s.log.Warn().Err(err).Str("connectionId", id).Str("item", batch[0]).Msg("Silo catalog item unavailable")
			pass.gone[batch[0]] = newestPlay(items[batch[0]])
			continue
		}
		if err != nil {
			return err
		}
		var fills []store.PlayLibraryFill
		for _, item := range batch {
			lib, ok := found[item]
			if !ok {
				pass.gone[item] = newestPlay(items[item])
				continue
			}
			lib.Name = cmp.Or(names[lib.ID], lib.Name)
			if lib.ID == "" || lib.Name == "" {
				pass.gone[item] = newestPlay(items[item])
				continue
			}
			for _, gap := range items[item] {
				fills = append(fills, store.PlayLibraryFill{PlayLibraryGap: gap, Library: lib})
			}
		}
		if len(fills) > 0 {
			if err := s.db.SaveWatchLibraries(ctx, c, serverID, nil, fills); err != nil {
				return err
			}
		}
	}
	return nil
}

func newestPlay(plays []store.PlayLibraryGap) int64 {
	var id int64
	for _, play := range plays {
		id = max(id, play.ID)
	}
	return id
}

func itemLibraries(ctx context.Context, client libraryServer, keys []string) (map[string]store.Library, error) {
	found := map[string]store.Library{}
	switch client := client.(type) {
	case *silo.Client:
		lib, err := client.ItemLibrary(ctx, keys[0])
		if errors.Is(err, silo.ErrNotFound) {
			return found, nil
		}
		if err != nil {
			return nil, err
		}
		found[keys[0]] = lib
	case *plex.Client:
		items, err := client.ImportItems(ctx, keys)
		if errors.Is(err, plex.ErrNotFound) {
			if len(keys) == 1 {
				return found, nil
			}
			for half := range slices.Chunk(keys, (len(keys)+1)/2) {
				part, err := itemLibraries(ctx, client, half)
				if err != nil {
					return nil, err
				}
				maps.Copy(found, part)
			}
			return found, nil
		}
		if err != nil {
			return nil, err
		}
		for key, item := range items {
			found[key] = store.Library{ID: item.LibraryID(), Name: item.LibrarySectionTitle}
		}
	}
	return found, nil
}
