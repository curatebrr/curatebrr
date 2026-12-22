// SPDX-License-Identifier: GPL-2.0-or-later

package requests

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/rs/zerolog"

	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
)

// MusicLookup shares music reads across Playback, artwork and Refreshes.
type MusicLookup struct {
	requestReads
	now       func() time.Time
	artistIDs artistIDCache
}

// NewMusicLookup creates an artist cache and readers without starting request work.
func NewMusicLookup(db *store.Store, log zerolog.Logger, transport http.RoundTripper, now func() time.Time) *MusicLookup {
	return &MusicLookup{requestReads: requestReads{db: db, log: log, transport: transport}, now: now}
}

func releaseByID(albums []Album, id string) *Album {
	for i := range albums {
		if strings.EqualFold(albums[i].ForeignAlbumID, id) {
			return &albums[i]
		}
	}
	return nil
}

func lidarrRelease(ctx context.Context, transport http.RoundTripper, c store.Connection, key, id string) (*Album, error) {
	var albums []Album
	if err := getArr(ctx, transport, c, key, "/api/v1/album", url.Values{"foreignAlbumId": {id}}, &albums); err != nil {
		return nil, err
	}
	return releaseByID(albums, id), nil
}

func (s *requestReads) lookupArtists(ctx context.Context, c store.Connection, key, term string) ([]Artist, error) {
	artists := []Artist{}
	err := s.readArr(ctx, c, key, "/api/v1/artist/lookup", url.Values{"term": {term}}, &artists)
	if err == nil && artists == nil {
		err = errors.New("invalid Lidarr artist lookup response")
	}
	return artists, err
}

func (s *requestReads) lookupAlbums(ctx context.Context, c store.Connection, key, term string) ([]Album, error) {
	albums := []Album{}
	err := s.readArr(ctx, c, key, "/api/v1/album/lookup", url.Values{"term": {term}}, &albums)
	if err == nil && albums == nil {
		err = errors.New("invalid Lidarr album lookup response")
	}
	for i := range albums {
		albums[i].Source = "lidarr"
		if len(albums[i].ReleaseDate) >= 4 {
			albums[i].Year, _ = strconv.Atoi(albums[i].ReleaseDate[:4])
		}
	}
	return albums, err
}

func releaseCoverage(album Album) MusicCoverage {
	tracks := album.Statistics.TotalTrackCount
	if tracks <= 0 {
		for _, release := range album.Releases {
			if release.Monitored && release.TrackCount > 0 {
				tracks = release.TrackCount
				break
			}
		}
	}
	scope := MusicReleaseScope{ID: album.ForeignAlbumID, Title: album.Title, Tracks: tracks}
	for _, release := range album.Releases {
		if release.ForeignReleaseID != "" {
			scope.ReleaseIDs = append(scope.ReleaseIDs, release.ForeignReleaseID)
		}
	}
	return MusicCoverage{Albums: 1, Tracks: tracks, Known: tracks > 0, Releases: []MusicReleaseScope{scope}}
}

func (s *requestReads) artistCoverage(ctx context.Context, c store.Connection, key string, artist Artist) (MusicCoverage, error) {
	rt, err := s.db.Runtime(ctx)
	if err != nil || !rt.Option(groups.Requests, groups.Availability) {
		return MusicCoverage{}, err
	}
	if artist.ID <= 0 {
		return MusicCoverage{}, nil
	}
	var albums []Album
	if err := s.readArr(ctx, c, key, "/api/v1/album", url.Values{"artistId": {strconv.FormatInt(artist.ID, 10)}}, &albums); err != nil {
		return MusicCoverage{}, err
	}
	if len(albums) == 0 {
		return MusicCoverage{}, nil
	}
	coverage := MusicCoverage{Known: true, Albums: len(albums)}
	for _, album := range albums {
		scope := releaseCoverage(album)
		if !scope.Known || album.ForeignAlbumID == "" {
			coverage.Known = false
		}
		coverage.Tracks += scope.Tracks
		coverage.Releases = append(coverage.Releases, scope.Releases...)
	}
	return coverage, nil
}

func (s *requestReads) managedArtist(ctx context.Context, c store.Connection, key, id string) (Artist, json.RawMessage, error) {
	if id == "" {
		return Artist{}, json.RawMessage("null"), nil
	}
	var resources []json.RawMessage
	if err := s.readArr(ctx, c, key, "/api/v1/artist", url.Values{"mbId": {id}}, &resources); err != nil {
		return Artist{}, nil, err
	}
	if resources == nil {
		return Artist{}, nil, errors.New("invalid Lidarr artist response")
	}
	for _, raw := range resources {
		var artist Artist
		if err := json.Unmarshal(raw, &artist); err != nil {
			return artist, nil, errors.New("invalid Lidarr artist response")
		}
		if artist.ID > 0 && strings.EqualFold(artist.ForeignArtistID, id) {
			return artist, raw, nil
		}
	}
	if len(resources) > 0 {
		return Artist{}, nil, errors.New("lidarr returned a different artist identity")
	}
	return Artist{}, json.RawMessage("null"), nil
}
