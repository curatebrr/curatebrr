// SPDX-License-Identifier: GPL-2.0-or-later

package requests

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/rs/zerolog"

	"github.com/curatebrr/curatebrr/internal/arr"
	"github.com/curatebrr/curatebrr/internal/connections"
	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/plex"
	"github.com/curatebrr/curatebrr/internal/store"
)

func albumAllowed(sourceID, serverID string) func(store.Runtime) bool {
	return func(rt store.Runtime) bool {
		return rt.Resolution.AlbumConfirmation && rt.Allows(groups.Refreshes, sourceID) && rt.Allows(groups.Refreshes, serverID)
	}
}

// AlbumScope reads one imported release group's expected tracks with the same
// targeted Lidarr album call as the music request page. An album Lidarr no
// longer has returns an unknown scope.
func (s *Service) AlbumScope(ctx context.Context, c store.Connection, key string, check store.AlbumCheck) (store.AlbumScope, error) {
	transport := store.Guard(s.db, s.transport, albumAllowed(c.ID, check.ServerID))
	var albums []Album
	request := arr.Request{Method: http.MethodGet, Endpoint: "/api/v1/album", Query: url.Values{"foreignAlbumId": {check.ReleaseGroupID}}}
	if err := sendArr(ctx, transport, c, key, request, &albums); err != nil {
		return store.AlbumScope{}, albumReadFailure(err)
	}
	for _, album := range albums {
		if strings.EqualFold(album.ForeignAlbumID, check.ReleaseGroupID) {
			coverage := releaseCoverage(album)
			return store.AlbumScope{ReleaseIDs: coverage.Releases[0].ReleaseIDs, Tracks: coverage.Tracks, Title: album.Title}, nil
		}
	}
	return store.AlbumScope{}, nil
}

// AlbumTracks reads one imported album in a Plex server's selected music
// library covering the refreshed folder. It judges completeness exactly as
// music status does and reports the most identified tracks one edition shows.
func (s *Service) AlbumTracks(ctx context.Context, c store.Connection, credential string, check store.AlbumCheck, scope store.AlbumScope) (int, bool, store.AlbumMatch, error) {
	rt, err := s.db.Runtime(ctx)
	if err != nil {
		return 0, false, store.AlbumMatch{}, err
	}
	if !rt.Option(groups.Refreshes, groups.Mapping) {
		c.Mapping = store.PathMapping{}
	}
	s = s.guarded(albumAllowed(check.ConnectionID, c.ID))
	folder, eligible := connections.EligiblePath(c, check.Folder)
	if !eligible {
		return 0, false, store.AlbumMatch{}, &plex.Error{Kind: plex.ErrOutsideLibrary}
	}
	client, err := plex.New(c, credential, 15*time.Second, zerolog.Nop(), s.transport)
	if err != nil {
		return 0, false, store.AlbumMatch{}, err
	}
	library, err := client.MusicLibrary(ctx, folder)
	if err != nil {
		return 0, false, store.AlbumMatch{}, albumReadFailure(err)
	}
	c.SelectedLibraries = []string{library.ID}
	c.Libraries = []store.Library{library}
	title := check.Title
	if strings.TrimSpace(title) == "" {
		title = scope.Title
	}
	if strings.TrimSpace(title) == "" {
		return 0, false, store.AlbumMatch{}, errors.New("lidarr album title unavailable")
	}
	release := MusicReleaseScope{ID: check.ReleaseGroupID, Title: title, Tracks: scope.Tracks, ReleaseIDs: scope.ReleaseIDs}
	expected := MusicCoverage{Albums: 1, Tracks: scope.Tracks, Known: scope.Tracks > 0, Releases: []MusicReleaseScope{release}}
	reader := musicStatusReader{Service: s, albumBudget: &albumReadBudget{remaining: 2, releaseIDs: append([]string{release.ID}, release.ReleaseIDs...)}}
	match := store.AlbumMatch{LibraryID: library.ID, QueryRoute: "title"}
	// Readable answers advance one step each. Every two consecutive unavailable
	// answers detour one step further without being kept, so readable answers
	// alternate routes whatever the outage pattern.
	step := check.Attempts + check.UnavailableStreak/2
	if step%2 == 1 && strings.TrimSpace(check.ArtistName) != "" {
		match.QueryRoute = "artist"
	}
	server := reader.serverEvidence(ctx, c, credential, "requested release", expected, false, func(library store.Library, _ string) MusicLibraryEvidence {
		evidence, observed := reader.importedAlbum(ctx, c, credential, library, check.ArtistName, release, expected, step, match.QueryRoute)
		match.ReleaseID, match.GUID = observed.ReleaseID, observed.GUID
		return evidence
	})
	if reader.albumBudget.err != nil {
		return 0, false, store.AlbumMatch{}, albumReadFailure(reader.albumBudget.err)
	}
	err = nil
	if server.Status == musicUnknown {
		problems := make([]string, 0, 1+len(server.Libraries))
		problems = append(problems, server.Problem)
		for _, library := range server.Libraries {
			problems = append(problems, library.Problem)
		}
		if problem := strings.Join(slices.DeleteFunc(problems, func(p string) bool { return p == "" }), "; "); problem != "" {
			err = errors.New(problem)
		}
	}
	return server.read.releaseTracks(check.ReleaseGroupID), server.Status == musicInLibrary, match, err
}

func (s *musicStatusReader) importedAlbum(ctx context.Context, c store.Connection, credential string, library store.Library, artist string, release MusicReleaseScope, expected MusicCoverage, step int, route string) (MusicLibraryEvidence, store.AlbumMatch) {
	match := store.AlbumMatch{LibraryID: library.ID, QueryRoute: route}
	result := MusicLibraryEvidence{LibraryID: library.ID, Name: library.Name, Status: musicUnknown, MatchBasis: "unresolved", CoverageScope: "requested release", Releases: []MusicReleaseEvidence{}, read: musicReadEvidence{content: musicContent{}, known: musicEditionCoverage{}, unknown: true}}
	albums, err := s.importedAlbums(ctx, c, credential, library.ID, artist, release, route)
	if err != nil {
		result.Problem = err.Error()
		return result, match
	}
	listed := albums
	candidates := slices.DeleteFunc(slices.Clone(albums), func(album musicPlexMetadata) bool {
		match, basis, _ := matchMusicRelease([]musicPlexMetadata{album}, release, expected.Releases)
		return match == nil || basis != "musicbrainz"
	})
	if len(candidates) > 0 {
		slices.SortFunc(candidates, func(a, b musicPlexMetadata) int { return cmp.Compare(a.RatingKey, b.RatingKey) })
		albums = []musicPlexMetadata{candidates[(step/2)%len(candidates)]}
	}
	evidence := s.releaseEvidence(ctx, c, credential, library, "", albums, release.ID, release.Title, expected, result)
	if evidence.Status != musicInLibrary {
		return evidence, match
	}
	album, _, _ := matchMusicRelease(albums, release, expected.Releases)
	if album == nil {
		return evidence, match
	}
	match.GUID = matchedAlbumGUID(listed, album)
	for _, id := range album.musicBrainzIDs() {
		if slices.ContainsFunc(release.ReleaseIDs, func(alias string) bool { return strings.EqualFold(alias, id) }) {
			match.ReleaseID = id
			return evidence, match
		}
	}
	return evidence, match
}

func matchedAlbumGUID(albums []musicPlexMetadata, matched *musicPlexMetadata) string {
	if matched == nil || !strings.HasPrefix(matched.GUID, "plex://") {
		return ""
	}
	for _, album := range albums {
		if album.RatingKey != matched.RatingKey && album.GUID == matched.GUID {
			return ""
		}
	}
	return matched.GUID
}

func fallbackAlbumGUID(albums []musicPlexMetadata, matched *musicPlexMetadata, release MusicReleaseScope) string {
	guid := matchedAlbumGUID(albums, matched)
	if guid == "" {
		return ""
	}
	for _, album := range albums {
		candidate, _, _ := matchMusicRelease([]musicPlexMetadata{album}, release, []MusicReleaseScope{release})
		if candidate != nil && candidate.GUID != guid {
			return ""
		}
	}
	return guid
}

type unavailableAlbumRead struct{ error }

func (e unavailableAlbumRead) Unwrap() error     { return e.error }
func (e unavailableAlbumRead) Unavailable() bool { return true }

func albumReadFailure(err error) error {
	if errors.Is(err, plex.ErrUnreachable) {
		return unavailableAlbumRead{err}
	}
	if response, ok := errors.AsType[*plex.Error](err); ok && response.StatusCode >= 500 {
		return unavailableAlbumRead{err}
	}
	if response, ok := errors.AsType[*upstreamError](err); ok && (response.status == 0 || response.status >= 500) {
		return unavailableAlbumRead{err}
	}
	return err
}

func (s *musicStatusReader) importedAlbums(ctx context.Context, c store.Connection, credential, libraryID, artist string, release MusicReleaseScope, route string) ([]musicPlexMetadata, error) {
	query := url.Values{"type": {"9"}, "title": {release.Title}, "includeGuids": {"1"}}
	if route == "artist" && strings.TrimSpace(artist) != "" {
		query.Del("title")
		query.Set(plexEquals("artist.title"), artist)
	}
	albums, err := s.musicMetadata(ctx, c, credential, "/library/sections/"+url.PathEscape(libraryID)+"/all", query, "album")
	if err != nil {
		return nil, err
	}
	wanted := append([]string{release.ID}, release.ReleaseIDs...)
	albums = slices.DeleteFunc(albums, func(album musicPlexMetadata) bool {
		identified := slices.ContainsFunc(album.musicBrainzIDs(), func(id string) bool {
			return slices.ContainsFunc(wanted, func(want string) bool { return strings.EqualFold(want, id) })
		})
		return !identified && !strings.EqualFold(strings.TrimSpace(album.ParentTitle), strings.TrimSpace(artist))
	})
	return albums, nil
}
