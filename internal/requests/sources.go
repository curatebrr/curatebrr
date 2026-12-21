// SPDX-License-Identifier: GPL-2.0-or-later

package requests

import (
	"context"
	"net/http"

	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/tmdb"
)

func (s *Service) sources(ctx context.Context) groups.SourceAccess {
	access, err := s.db.OutsideSources(ctx)
	if err != nil {
		s.log.Error().Err(err).Msg("Outside source settings unavailable")
	}
	return access
}

func (s *Service) responseSources(ctx context.Context, w http.ResponseWriter, household bool) groups.SourceAccess {
	access := s.sources(ctx)
	if value := access.BrowserSources(household); value != "" {
		w.Header().Set("Curatebrr-Sources", value)
	}
	return access
}

func (s *Service) videoClient(ctx context.Context) *tmdb.Client {
	if !s.sources(ctx).Enabled(groups.TMDBAPI) {
		return nil
	}
	key, err := s.db.TMDBKey(ctx)
	if err != nil || key == "" {
		return nil
	}
	return tmdb.New(key, s.transport, s.sources)
}
