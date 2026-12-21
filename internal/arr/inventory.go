// SPDX-License-Identifier: GPL-2.0-or-later

package arr

import (
	"context"
	"errors"
	"path"

	"github.com/curatebrr/curatebrr/internal/store"
)

// CurrentTitles reads the whole live catalog, including files whose history
// has not changed. It sends no refreshes and writes no state. The caller ensures
// the initial import is complete and commits this snapshot with its comparison results.
func (s *Service) CurrentTitles(ctx context.Context, source store.Connection) ([]store.ArrTitle, error) {
	if err := s.lockPoll(ctx, source.ID); err != nil {
		return nil, err
	}
	defer s.unlockPoll(source.ID)
	current, credential, err := s.db.ConnectionWithCredential(ctx, source.ID)
	if err != nil {
		return nil, err
	}
	if !sameInventorySource(source, current) {
		return nil, store.ErrArrPollStale
	}
	if source.Kind != "radarr" && source.Kind != "sonarr" {
		return nil, errors.New("current files require Radarr or Sonarr")
	}
	c := client{connection: current, credential: credential, transport: s.transport, log: s.log, requestTimeout: s.requestTimeout}
	titles, err := c.currentTitles(ctx)
	if err != nil {
		return nil, err
	}
	current, err = s.db.Connection(ctx, source.ID)
	if err != nil {
		return nil, err
	}
	if !sameInventorySource(source, current) {
		return nil, store.ErrArrPollStale
	}
	return titles, nil
}

func sameInventorySource(a, b store.Connection) bool {
	return a.Revision == b.Revision && a.CredentialRevision == b.CredentialRevision && a.ArrGeneration == b.ArrGeneration && a.ArrRemovalRevision == b.ArrRemovalRevision
}

func (c client) currentTitles(ctx context.Context) ([]store.ArrTitle, error) {
	endpoint := "/api/v3/movie"
	if c.connection.Kind == "sonarr" {
		endpoint = "/api/v3/series"
	}
	var resources []titleResource
	if err := c.read(ctx, endpoint, nil, &resources); err != nil {
		return nil, err
	}
	if resources == nil {
		return nil, &Error{Kind: ErrResponse}
	}
	titles := make([]store.ArrTitle, 0, len(resources))
	seen := make(map[int64]bool)
	for _, resource := range resources {
		if resource.ID <= 0 || seen[resource.ID] || !path.IsAbs(resource.Path) ||
			(c.connection.Kind == "radarr" && resource.HasFile && resource.MovieFile == nil) {
			return nil, &Error{Kind: ErrResponse}
		}
		seen[resource.ID] = true
		title, err := c.files(ctx, resource)
		if err != nil {
			return nil, err
		}
		titles = append(titles, title)
	}
	return titles, nil
}
