// SPDX-License-Identifier: GPL-2.0-or-later

package requests

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"strconv"
	"strings"

	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
)

// ErrArtistNotFound reports that no Lidarr connection knows the artist.
var ErrArtistNotFound = errors.New("artist not found")

// ArtistTracks is what Lidarr knows of one artist for its title page: the
// name its track plays carry, and the album of each track it manages.
type ArtistTracks struct {
	Name   string
	Tracks []ArtistTrack
}

// ArtistTrack is one Lidarr track with its MusicBrainz identities and album.
type ArtistTrack struct {
	TrackID, RecordingID, Title, Album string
	release                            *Album
}

type lidarrTrack struct {
	AlbumID            int64  `json:"albumId"`
	ForeignTrackID     string `json:"foreignTrackId"`
	ForeignRecordingID string `json:"foreignRecordingId"`
	Title              string `json:"title"`
}

// Album names the album a track play belongs to: by its MusicBrainz track ID,
// by a recording ID only one album holds, otherwise by a title only one album
// holds. Nil when unknown.
func (a ArtistTracks) Album(mbid, title *string) *string {
	if track := a.match(mbid, title); track != nil {
		return &track.Album
	}
	return nil
}

func (a ArtistTracks) match(mbid, title *string) *ArtistTrack {
	if mbid != nil && *mbid != "" {
		if track, found := a.only(func(track ArtistTrack) bool { return strings.EqualFold(track.TrackID, *mbid) }); found {
			return track
		}
		if track, found := a.only(func(track ArtistTrack) bool { return strings.EqualFold(track.RecordingID, *mbid) }); found {
			return track
		}
	}
	if title == nil || strings.TrimSpace(*title) == "" {
		return nil
	}
	track, _ := a.only(func(track ArtistTrack) bool {
		return strings.EqualFold(strings.TrimSpace(track.Title), strings.TrimSpace(*title))
	})
	return track
}

func (a ArtistTracks) only(match func(ArtistTrack) bool) (*ArtistTrack, bool) {
	var found *ArtistTrack
	for i := range a.Tracks {
		track := &a.Tracks[i]
		if !match(*track) {
			continue
		}
		if found != nil && found.Album != track.Album {
			return nil, true
		}
		if found != nil && found.release != track.release {
			// A single and an album can share a title without sharing a cover.
			found = &ArtistTrack{Album: track.Album}
			continue
		}
		found = track
	}
	return found, found != nil
}

// ArtistTracks resolves a MusicBrainz artist ID from Lidarr's own library,
// then from the name a request stored, so a managed or requested artist never
// waits on Lidarr's metadata service. Only an artist Lidarr answered for but
// neither manages nor any request names is looked up. Tracks are read only for
// a managed artist; when Lidarr cannot list them, plays keep an unknown album
// rather than failing the read.
func (s *Service) ArtistTracks(ctx context.Context, mbid string) (ArtistTracks, error) {
	rt, err := s.db.Runtime(ctx)
	if err != nil {
		return ArtistTracks{}, err
	}
	if !rt.Ready(groups.Requests) {
		return ArtistTracks{}, ErrArtistNotFound
	}
	connections, err := s.db.Connections(ctx)
	if err != nil {
		return ArtistTracks{}, err
	}
	var failures error
	var answered []lidarrCredential
	for _, listed := range connections {
		if listed.Kind != "lidarr" || !rt.Allows(groups.Requests, listed.ID) {
			continue
		}
		// The endpoint and key come from one read, so an edit between reads cannot pair them wrongly.
		c, key, err := s.db.ConnectionWithCredential(ctx, listed.ID)
		if err != nil {
			failures = errors.Join(failures, err)
			continue
		}
		if c.Kind != "lidarr" {
			continue
		}
		artist, _, err := s.managedArtist(ctx, c, key, mbid)
		if err != nil {
			failures = errors.Join(failures, err)
			continue
		}
		if artist.ID == 0 || artist.ArtistName == "" {
			answered = append(answered, lidarrCredential{c, key})
			continue
		}
		result := ArtistTracks{Name: artist.ArtistName}
		if result.Tracks, err = s.artistTracks(ctx, c, key, artist.ID); err != nil {
			s.log.Warn().Err(err).Str("connectionId", c.ID).Msg("Lidarr tracks unavailable for title page")
		}
		return result, nil
	}
	stored, err := s.db.RequestedArtist(ctx, mbid)
	if err != nil {
		return ArtistTracks{}, err
	}
	var requested Artist
	if stored != nil && json.Unmarshal(stored, &requested) == nil && requested.ArtistName != "" {
		return ArtistTracks{Name: requested.ArtistName}, nil
	}
	for _, lidarr := range answered {
		artists, err := s.lookupArtists(ctx, lidarr.connection, lidarr.key, "lidarr:"+mbid)
		if err != nil {
			failures = errors.Join(failures, err)
			continue
		}
		for _, artist := range artists {
			if strings.EqualFold(artist.ForeignArtistID, mbid) && artist.ArtistName != "" {
				return ArtistTracks{Name: artist.ArtistName}, nil
			}
		}
	}
	if failures != nil {
		return ArtistTracks{}, failures
	}
	return ArtistTracks{}, ErrArtistNotFound
}

type lidarrCredential struct {
	connection store.Connection
	key        string
}

func (s *Service) artistTracks(ctx context.Context, c store.Connection, key string, artistID int64) ([]ArtistTrack, error) {
	query := url.Values{"artistId": {strconv.FormatInt(artistID, 10)}}
	var albums []Album
	if err := s.exchange(ctx, c, key, "GET", "/api/v1/album", query, nil, &albums); err != nil {
		return nil, err
	}
	var tracks []lidarrTrack
	if err := s.exchange(ctx, c, key, "GET", "/api/v1/track", query, nil, &tracks); err != nil {
		return nil, err
	}
	releases := make(map[int64]*Album, len(albums))
	for i := range albums {
		releases[albums[i].ID] = &albums[i]
	}
	result := make([]ArtistTrack, 0, len(tracks))
	for _, track := range tracks {
		if album := releases[track.AlbumID]; album != nil && album.Title != "" {
			result = append(result, ArtistTrack{TrackID: track.ForeignTrackID, RecordingID: track.ForeignRecordingID, Title: track.Title, Album: album.Title, release: album})
		}
	}
	return result, nil
}
