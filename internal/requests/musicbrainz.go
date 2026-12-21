// SPDX-License-Identifier: GPL-2.0-or-later

package requests

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/curatebrr/curatebrr/internal/buildinfo"
	"github.com/curatebrr/curatebrr/internal/groups"
)

var mbidPattern = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

// A single gate covers all connections and Service instances in this process.
// MusicBrainz requires at most one request per second, including direct lookups.
var musicBrainzGate = make(chan struct{}, 1)
var musicBrainzLastStart time.Time

func musicIdentity(term, defaultKind string) (kind, id string, direct bool, err error) {
	term = strings.TrimSpace(term)
	if mbidPattern.MatchString(term) {
		return defaultKind, strings.ToLower(term), true, nil
	}
	if strings.HasPrefix(strings.ToLower(term), "mbid:") || strings.HasPrefix(strings.ToLower(term), "lidarr:") {
		_, term, _ = strings.Cut(term, ":")
		if !mbidPattern.MatchString(term) {
			return "", "", true, errors.New("invalid MusicBrainz ID")
		}
		return defaultKind, strings.ToLower(term), true, nil
	}
	if strings.Contains(term, "://") {
		u, parseErr := url.Parse(term)
		if parseErr != nil || (u.Scheme != "https" && u.Scheme != "http") || (u.Hostname() != "musicbrainz.org" && u.Hostname() != "www.musicbrainz.org") || u.User != nil {
			return "", "", true, errors.New("use a MusicBrainz artist, release-group or release URL")
		}
		parts := strings.Split(strings.Trim(u.Path, "/"), "/")
		if len(parts) != 2 || !mbidPattern.MatchString(parts[1]) || (parts[0] != "artist" && parts[0] != "release-group" && parts[0] != "release") {
			return "", "", true, errors.New("use a MusicBrainz artist, release-group or release URL")
		}
		return parts[0], strings.ToLower(parts[1]), true, nil
	}
	return "", "", false, nil
}

func (s *Service) musicBrainz(ctx context.Context, endpoint string, query url.Values, target any) error {
	if !s.sources(ctx).Enabled(groups.MusicBrainz) {
		return errors.New("MusicBrainz is turned off")
	}
	select {
	case musicBrainzGate <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	defer func() { <-musicBrainzGate }()
	if delay := musicBrainzLastStart.Add(time.Second).Sub(s.clock.Now()); delay > 0 {
		select {
		case <-s.clock.After(delay):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	// Use the same per-exchange timeout as the arr requests.
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	u := url.URL{Scheme: "https", Host: "musicbrainz.org", Path: "/ws/2/" + endpoint}
	if query == nil {
		query = url.Values{}
	}
	query.Set("fmt", "json")
	u.RawQuery = query.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "curatebrr/"+buildinfo.Version+" ( https://github.com/curatebrr/curatebrr )")
	if !s.sources(ctx).Enabled(groups.MusicBrainz) {
		return errors.New("MusicBrainz is turned off")
	}
	musicBrainzLastStart = s.clock.Now()
	response, err := s.transport.RoundTrip(req)
	if err != nil {
		return errors.New("MusicBrainz request failed")
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return fmt.Errorf("MusicBrainz returned HTTP %d", response.StatusCode)
	}
	if err := json.NewDecoder(response.Body).Decode(target); err != nil {
		return errors.New("invalid MusicBrainz response")
	}
	return nil
}

type mbCredit struct {
	Artist struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	} `json:"artist"`
}
type mbGroup struct {
	ID        string     `json:"id"`
	Title     string     `json:"title"`
	Primary   string     `json:"primary-type"`
	Secondary []string   `json:"secondary-types"`
	Date      string     `json:"first-release-date"`
	Credits   []mbCredit `json:"artist-credit"`
}

func (group mbGroup) album() (Album, error) {
	if !mbidPattern.MatchString(group.ID) || group.Title == "" || len(group.Credits) == 0 || !mbidPattern.MatchString(group.Credits[0].Artist.ID) {
		return Album{}, errors.New("MusicBrainz release group has no resolvable artist identity")
	}
	year := 0
	if len(group.Date) >= 4 {
		year, _ = strconv.Atoi(group.Date[:4])
	}
	return Album{ForeignAlbumID: strings.ToLower(group.ID), Title: group.Title, AlbumType: group.Primary, SecondaryTypes: group.Secondary, ReleaseDate: group.Date, Year: year, Source: "musicbrainz", Artist: Artist{ForeignArtistID: strings.ToLower(group.Credits[0].Artist.ID), ArtistName: group.Credits[0].Artist.Name}}, nil
}
func (s *Service) mbRelease(ctx context.Context, kind, id string) (Album, error) {
	var group mbGroup
	if kind == "release" {
		var release struct {
			ID      string     `json:"id"`
			Group   mbGroup    `json:"release-group"`
			Credits []mbCredit `json:"artist-credit"`
		}
		if err := s.musicBrainz(ctx, "release/"+id, url.Values{"inc": {"release-groups+artist-credits"}}, &release); err != nil {
			return Album{}, err
		}
		if !strings.EqualFold(release.ID, id) {
			return Album{}, errors.New("MusicBrainz returned a different release identity")
		}
		group = release.Group
		if len(group.Credits) == 0 {
			group.Credits = release.Credits
		}
	} else {
		if err := s.musicBrainz(ctx, "release-group/"+id, url.Values{"inc": {"artist-credits"}}, &group); err != nil {
			return Album{}, err
		}
	}
	if kind != "release" && group.ID != id {
		return Album{}, errors.New("MusicBrainz returned a different release group")
	}
	return group.album()
}
func (s *Service) mbSearch(ctx context.Context, term string) ([]Album, error) {
	var result struct {
		Groups []mbGroup `json:"release-groups"`
	}
	// A literal title query prevents punctuation in user input changing the query.
	escaped := strings.NewReplacer("\\", "\\\\", "\"", "\\\"").Replace(term)
	if err := s.musicBrainz(ctx, "release-group", url.Values{"query": {"releasegroup:\"" + escaped + "\""}}, &result); err != nil {
		return nil, err
	}
	if result.Groups == nil {
		return nil, errors.New("invalid MusicBrainz search response")
	}
	albums := make([]Album, 0, len(result.Groups))
	for _, group := range result.Groups {
		if len(group.Credits) == 0 {
			continue
		}
		album, err := group.album()
		if err != nil {
			return nil, err
		}
		albums = append(albums, album)
	}
	return albums, nil
}
