// SPDX-License-Identifier: GPL-2.0-or-later

package watch

import (
	"context"
	"time"

	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/plex"
	"github.com/curatebrr/curatebrr/internal/store"
)

const plexTitleCacheLimit = 512
const plexTitleCacheTTL = 3 * time.Hour

type plexTitleEntry struct {
	Play      store.Play
	ExpiresAt time.Time
}
type plexServerState struct {
	LastFailureAt                    time.Time
	ID, Revision, CredentialRevision string
	CheckedAt, PolledAt              time.Time
	Epoch                            uint64
	Failed, Polled                   bool
	Playback                         int64
	Live                             []Stream
}

// WithPlexPollInterval uses the configured cadence when classifying first-seen offsets.
func WithPlexPollInterval(interval time.Duration) func(*Service) {
	return func(s *Service) { s.plexInterval = interval }
}

// WithTautulliRequestInterval replaces tautulli.RequestInterval for imports.
func WithTautulliRequestInterval(interval time.Duration) func(*Service) {
	return func(s *Service) { s.tautulliInterval = interval }
}

// WithSiloReadInterval replaces silo.CompareReadInterval for history syncs. Zero leaves them unpaced.
func WithSiloReadInterval(interval time.Duration) func(*Service) {
	return func(s *Service) { s.siloInterval = interval }
}

func (s *Service) plexIdentity(ctx context.Context, c store.Connection, client *plex.Client) (string, bool, error) {
	s.cacheMu.Lock()
	state := s.plexServers[c.ID]
	epoch := s.plexEpoch + s.plexEpochs[c.ID]
	s.cacheMu.Unlock()
	afterFailure := state.Failed || !state.Polled
	if state.ID != "" && state.Revision == c.Revision && state.CredentialRevision == c.CredentialRevision && state.Epoch == epoch && s.now().Sub(state.CheckedAt) < time.Hour {
		return state.ID, afterFailure, nil
	}
	id, err := client.Identity(ctx)
	if err != nil {
		return "", afterFailure, err
	}
	state.ID, state.Revision, state.CredentialRevision = id, c.Revision, c.CredentialRevision
	state.CheckedAt, state.Epoch = s.now(), epoch
	if !state.Polled && state.LastFailureAt.IsZero() {
		state.LastFailureAt = s.now()
	}
	s.cacheMu.Lock()
	s.plexServers[c.ID] = state
	s.cacheMu.Unlock()
	return id, afterFailure, nil
}

func (s *Service) livePlexOwner(rt store.Runtime, id, serverID string) bool {
	s.cacheMu.Lock()
	defer s.cacheMu.Unlock()
	for other, state := range s.plexServers {
		if state.ID == serverID && other < id && rt.Allows(groups.Playback, other) && state.Playback == rt.Revisions[groups.Playback] {
			return false
		}
	}
	return true
}

func (s *Service) plexPollFinished(id string, err error, revision int64, live []Stream) {
	s.cacheMu.Lock()
	defer s.cacheMu.Unlock()
	state := s.plexServers[id]
	if live != nil {
		for other, duplicate := range s.plexServers {
			if other > id && duplicate.ID == state.ID {
				duplicate.Live = nil
				s.plexServers[other] = duplicate
			}
		}
	}
	state.Playback, state.Live = revision, live
	state.Failed = err != nil
	if err != nil {
		state.ID = ""
		state.LastFailureAt = s.now()
	} else {
		state.Polled, state.PolledAt = true, s.now()
	}
	s.plexServers[id] = state
}

func (s *Service) plexTitle(ctx context.Context, client *plex.Client, serverID, key string, fallback plex.WatchItem) store.Play {
	cacheKey := serverID + "\x00" + key
	now := s.now()
	s.cacheMu.Lock()
	cached, ok := s.plexTitles[cacheKey]
	s.cacheMu.Unlock()
	if ok && now.Before(cached.ExpiresAt) {
		return cached.Play
	}
	item, err := client.WatchMetadata(ctx, key)
	if err != nil {
		s.log.Warn().Err(err).Str("ratingKey", key).Msg("Plex title metadata unavailable")
		return plexIdentity(fallback, plex.WatchItem{})
	}
	if item.Type == "" {
		item.Type = fallback.Type
	}
	if item.RatingKey == "" {
		item.RatingKey = key
	}
	var series plex.WatchItem
	complete := true
	if item.Type == "episode" && item.GrandparentRatingKey != "" {
		series, err = client.WatchMetadata(ctx, item.GrandparentRatingKey)
		if err != nil {
			complete = false
			s.log.Warn().Err(err).Str("ratingKey", item.GrandparentRatingKey).Msg("Plex series identity unavailable")
		}
	}
	p := plexIdentity(item, series)
	if complete {
		s.cacheMu.Lock()
		for k, v := range s.plexTitles {
			if !now.Before(v.ExpiresAt) {
				delete(s.plexTitles, k)
			}
		}
		if len(s.plexTitles) >= plexTitleCacheLimit {
			oldest := ""
			var expires time.Time
			for k, v := range s.plexTitles {
				if oldest == "" || v.ExpiresAt.Before(expires) {
					oldest, expires = k, v.ExpiresAt
				}
			}
			delete(s.plexTitles, oldest)
		}
		s.plexTitles[cacheKey] = plexTitleEntry{Play: p, ExpiresAt: now.Add(plexTitleCacheTTL)}
		s.cacheMu.Unlock()
	}
	return p
}

func applyPlexTitle(p *store.Play, identity store.Play) {
	p.MediaType, p.TMDBID, p.TVDBID = identity.MediaType, identity.TMDBID, identity.TVDBID
	p.SeasonNumber, p.EpisodeNumber = identity.SeasonNumber, identity.EpisodeNumber
	p.MusicBrainzID, p.PlexGUID, p.NativeItemID = identity.MusicBrainzID, identity.PlexGUID, identity.NativeItemID
	p.Title, p.SeriesTitle = identity.Title, identity.SeriesTitle
}
