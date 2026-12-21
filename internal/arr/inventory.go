// SPDX-License-Identifier: GPL-2.0-or-later

package arr

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/rs/zerolog"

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

// RefreshStillDue checks paused work against current files before sending a scan.
func RefreshStillDue(ctx context.Context, source store.Connection, key string, target store.RefreshConfirmation, transport http.RoundTripper, log zerolog.Logger) (bool, error) {
	c := client{connection: source, credential: key, transport: transport, log: log, requestTimeout: requestTimeout}
	endpoint := "/api/v3/movie/"
	if source.Kind == "sonarr" {
		endpoint = "/api/v3/series/"
	}
	var resource titleResource
	err := c.read(ctx, endpoint+strconv.FormatInt(target.TitleID, 10), nil, &resource)
	if errors.Is(err, ErrNotFound) {
		return target.Removal, nil
	}
	if err != nil {
		return false, err
	}
	if resource.ID != target.TitleID {
		return false, ErrResponse
	}
	current, err := c.files(ctx, resource)
	if err != nil {
		return false, err
	}
	if current.FilesUnavailable {
		return false, ErrResponse
	}
	if target.Title.ExternalID != "" && current.ExternalID != target.Title.ExternalID {
		return false, nil
	}
	if target.Title.Removed {
		return false, nil
	}
	for _, absent := range target.Absent {
		if slices.ContainsFunc(current.Files, func(f store.ArrFile) bool { return f.Path == absent }) {
			return false, nil
		}
	}
	if target.Removal || len(target.Absent) > 0 {
		return true, nil
	}
	for _, f := range target.PausedFiles {
		if path.Dir(f.Path) == target.Folder && slices.Contains(current.Files, f) {
			return true, nil
		}
	}
	return len(target.PausedFiles) == 0 && current.Path == target.Folder, nil
}

// MusicStillDue rechecks an identified release or artist in Lidarr. A rename
// can still require a scan of the old path after the move.
func MusicStillDue(ctx context.Context, source store.Connection, key string, event store.LidarrActivity, transport http.RoundTripper, log zerolog.Logger) (bool, error) {
	c := client{connection: source, credential: key, transport: transport, log: log, requestTimeout: requestTimeout}
	removal := event.Kind == "AlbumDelete" || event.Kind == "ArtistDelete"
	if event.Album != "" {
		var albums []struct {
			ForeignAlbumID string `json:"foreignAlbumId"`
		}
		if err := c.read(ctx, "/api/v1/album", url.Values{"foreignAlbumId": {event.Album}}, &albums); err != nil {
			return false, err
		}
		if albums == nil {
			return false, ErrResponse
		}
		for _, album := range albums {
			if strings.EqualFold(album.ForeignAlbumID, event.Album) {
				return !removal, nil
			}
		}
		return removal, nil
	}
	if event.Artist != "" {
		var artists []struct {
			ForeignArtistID string `json:"foreignArtistId"`
		}
		if err := c.read(ctx, "/api/v1/artist", url.Values{"mbId": {event.Artist}}, &artists); err != nil {
			return false, err
		}
		if artists == nil {
			return false, ErrResponse
		}
		for _, artist := range artists {
			if strings.EqualFold(artist.ForeignArtistID, event.Artist) {
				return event.Kind != "ArtistDelete", nil
			}
		}
		return removal, nil
	}
	// A path-only webhook has no lookup key. Preserve the original folder intent.
	return true, nil
}
