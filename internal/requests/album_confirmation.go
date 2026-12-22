// SPDX-License-Identifier: GPL-2.0-or-later

package requests

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"
	"time"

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
func (s *MusicLookup) AlbumScope(ctx context.Context, c store.Connection, key string, check store.AlbumCheck) (store.AlbumScope, error) {
	transport := store.Guard(s.db, s.transport, albumAllowed(c.ID, check.ServerID))
	album, err := lidarrRelease(ctx, transport, c, key, check.ReleaseGroupID)
	if err != nil {
		return store.AlbumScope{}, albumReadFailure(err)
	}
	if album == nil {
		return store.AlbumScope{}, nil
	}
	coverage := releaseCoverage(*album)
	return store.AlbumScope{ReleaseIDs: coverage.Releases[0].ReleaseIDs, Tracks: coverage.Tracks, Title: album.Title}, nil
}

// AlbumTracks reads one imported album in a Plex server's selected music
// library covering the refreshed folder. It judges completeness exactly as
// music status does and reports the most identified tracks one edition shows.
func (s *MusicLookup) AlbumTracks(ctx context.Context, c store.Connection, credential string, check store.AlbumCheck, scope store.AlbumScope) (int, bool, store.AlbumMatch, error) {
	rt, err := s.db.Runtime(ctx)
	if err != nil {
		return 0, false, store.AlbumMatch{}, err
	}
	if !rt.Option(groups.Refreshes, groups.Mapping) {
		c.Mapping = store.PathMapping{}
	}
	transport := store.Guard(s.db, s.transport, albumAllowed(check.ConnectionID, c.ID))
	folder, eligible := connections.EligiblePath(c, check.Folder)
	if !eligible {
		return 0, false, store.AlbumMatch{}, &plex.Error{Kind: plex.ErrOutsideLibrary}
	}
	client, err := plex.New(c, credential, 15*time.Second, s.log, transport)
	if err != nil {
		return 0, false, store.AlbumMatch{}, err
	}
	library, err := client.MusicLibrary(ctx, folder)
	if err != nil {
		return 0, false, store.AlbumMatch{}, albumReadFailure(err)
	}
	title := check.Title
	if strings.TrimSpace(title) == "" {
		title = scope.Title
	}
	if strings.TrimSpace(title) == "" {
		return 0, false, store.AlbumMatch{}, errors.New("lidarr album title unavailable")
	}
	release := MusicReleaseScope{ID: check.ReleaseGroupID, Title: title, Tracks: scope.Tracks, ReleaseIDs: scope.ReleaseIDs}
	expected := MusicCoverage{Albums: 1, Tracks: scope.Tracks, Known: scope.Tracks > 0, Releases: []MusicReleaseScope{release}}
	reader := musicServerReader{client: client, connection: c, albumBudget: plex.NewAlbumBudget(2, release.ID, release.ReleaseIDs)}
	route := "title"
	step := check.Attempts + check.UnavailableStreak/2
	if step%2 == 1 && strings.TrimSpace(check.ArtistName) != "" {
		route = "artist"
	}
	evidence, match := reader.importedAlbum(ctx, library, check.ArtistName, release, expected, step, route)
	if evidence.readErr != nil {
		return 0, false, store.AlbumMatch{}, albumReadFailure(evidence.readErr)
	}
	if evidence.Status == musicUnknown && evidence.Problem != "" {
		err = errors.New(evidence.Problem)
	}
	return evidence.read.releaseTracks(check.ReleaseGroupID), evidence.Status == musicInLibrary, match, err
}

func (s *musicServerReader) importedAlbum(ctx context.Context, library store.Library, artist string, release MusicReleaseScope, expected MusicCoverage, step int, route string) (MusicLibraryEvidence, store.AlbumMatch) {
	match := store.AlbumMatch{LibraryID: library.ID, QueryRoute: route}
	result := MusicLibraryEvidence{LibraryID: library.ID, Name: library.Name, Status: musicUnknown, MatchBasis: "unresolved", CoverageScope: "requested release", Releases: []MusicReleaseEvidence{}, read: musicReadEvidence{content: musicContent{}, known: musicEditionCoverage{}, unknown: true}}
	albums, err := s.importedAlbums(ctx, library.ID, artist, release, route)
	if err != nil {
		result.readErr = err
		return result, match
	}
	listed := albums
	candidates := slices.DeleteFunc(slices.Clone(albums), func(album plex.MusicItem) bool {
		match, basis, _ := matchMusicRelease([]plex.MusicItem{album}, release, expected.Releases)
		return match == nil || basis != "musicbrainz"
	})
	if len(candidates) > 0 {
		slices.SortFunc(candidates, func(a, b plex.MusicItem) int { return cmp.Compare(a.RatingKey, b.RatingKey) })
		albums = []plex.MusicItem{candidates[(step/2)%len(candidates)]}
	}
	evidence := s.releaseEvidence(ctx, library, "", albums, release.ID, release.Title, expected, result)
	if evidence.Status != musicInLibrary {
		return evidence, match
	}
	album, _, _ := matchMusicRelease(albums, release, expected.Releases)
	if album == nil {
		return evidence, match
	}
	match.GUID = matchedAlbumGUID(listed, album)
	for _, id := range album.MusicBrainzIDs() {
		if slices.ContainsFunc(release.ReleaseIDs, func(alias string) bool { return strings.EqualFold(alias, id) }) {
			match.ReleaseID = id
			return evidence, match
		}
	}
	return evidence, match
}

func matchedAlbumGUID(albums []plex.MusicItem, matched *plex.MusicItem) string {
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

func fallbackAlbumGUID(albums []plex.MusicItem, matched *plex.MusicItem, release MusicReleaseScope) string {
	guid := matchedAlbumGUID(albums, matched)
	if guid == "" {
		return ""
	}
	for _, album := range albums {
		candidate, _, _ := matchMusicRelease([]plex.MusicItem{album}, release, []MusicReleaseScope{release})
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

func (s *musicServerReader) importedAlbums(ctx context.Context, libraryID, artist string, release MusicReleaseScope, route string) ([]plex.MusicItem, error) {
	filter := ""
	if route == "artist" && strings.TrimSpace(artist) != "" {
		filter = artist
	}
	albums, err := s.client.MusicAlbums(ctx, libraryID, release.Title, filter, s.albumBudget)
	if err != nil {
		return nil, err
	}
	albums = slices.DeleteFunc(albums, func(album plex.MusicItem) bool {
		return !s.albumBudget.Matches(album) && !strings.EqualFold(strings.TrimSpace(album.ParentTitle), strings.TrimSpace(artist))
	})
	return albums, nil
}
