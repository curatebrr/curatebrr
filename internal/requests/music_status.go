// SPDX-License-Identifier: GPL-2.0-or-later

package requests

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/rs/zerolog"

	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/plex"
	"github.com/curatebrr/curatebrr/internal/store"
)

const (
	musicInLibrary = "In library"
	musicPartial   = "Partially in library"
	musicAbsent    = "Not in library"
	musicUnknown   = "Unknown"
)

// MusicCoverage describes independently known Lidarr metadata. Plex leafCount
// describes the local catalog and must never supply an expected track total.
type MusicCoverage struct {
	Albums   int
	Tracks   int
	Known    bool
	Releases []MusicReleaseScope
}

// MusicReleaseScope identifies a release group and its expected track total.
// ReleaseIDs are edition aliases used to match Plex albums to that group.
type MusicReleaseScope struct {
	ReleaseIDs []string
	ID         string
	Title      string
	Tracks     int
}

// MusicLibraryStatus reports combined coverage across selected Plex libraries
// and servers.
type MusicLibraryStatus struct {
	Status            string              `json:"status"`
	CoverageScope     string              `json:"coverageScope"`
	CompletenessKnown bool                `json:"completenessKnown"`
	ObservedAlbums    int                 `json:"observedAlbums"`
	ObservedTracks    int                 `json:"observedTracks"`
	Servers           []MusicServerStatus `json:"servers"`
	Problem           string              `json:"problem,omitempty"`
}

// MusicServerStatus reports coverage across a Plex connection's selected libraries.
type MusicServerStatus struct {
	read              musicReadEvidence
	ConnectionID      string                 `json:"connectionId"`
	Name              string                 `json:"name"`
	Status            string                 `json:"status"`
	CoverageScope     string                 `json:"coverageScope"`
	CompletenessKnown bool                   `json:"completenessKnown"`
	ObservedAlbums    int                    `json:"observedAlbums"`
	ObservedTracks    int                    `json:"observedTracks"`
	Libraries         []MusicLibraryEvidence `json:"libraries"`
	Problem           string                 `json:"problem,omitempty"`
}

// MusicLibraryEvidence separates a library's observed catalog counts from its
// known release coverage.
type MusicLibraryEvidence struct {
	read              musicReadEvidence
	LibraryID         string                 `json:"libraryId"`
	Name              string                 `json:"name"`
	Status            string                 `json:"status"`
	MatchBasis        string                 `json:"matchBasis"`
	CoverageScope     string                 `json:"coverageScope"`
	CompletenessKnown bool                   `json:"completenessKnown"`
	ObservedAlbums    int                    `json:"observedAlbums"`
	ObservedTracks    int                    `json:"observedTracks"`
	NativeURL         string                 `json:"nativeUrl,omitempty"`
	Releases          []MusicReleaseEvidence `json:"releases"`
	Problem           string                 `json:"problem,omitempty"`
}

// MusicReleaseEvidence reports an expected release group's coverage in one library.
type MusicReleaseEvidence struct {
	ReleaseGroupID string `json:"releaseGroupId"`
	Title          string `json:"title"`
	Status         string `json:"status"`
	MatchBasis     string `json:"matchBasis"`
	ObservedTracks int    `json:"observedTracks"`
	ExpectedTracks int    `json:"expectedTracks"`
	NativeURL      string `json:"nativeUrl,omitempty"`
}

type musicTrackSet map[string]bool
type musicContent map[string]musicTrackSet
type musicEditionCoverage map[string]musicContent

// Only identified release/track evidence contributes to known coverage. Catalog
// counts remain separate so unresolved content never fills an expected gap.
type musicReadEvidence struct {
	content musicContent
	known   musicEditionCoverage
	unknown bool
}

type musicStatusReader struct {
	*Service
	artists     map[musicLibraryKey]musicArtistCatalog
	identities  map[string]musicServerIdentity
	albumBudget *albumReadBudget
}

type musicServerIdentity struct {
	machineID string
	err       error
}

func (s *musicStatusReader) serverIdentity(ctx context.Context, c store.Connection, credential string) (string, error) {
	if identity, ok := s.identities[c.ID]; ok {
		return identity.machineID, identity.err
	}
	var response struct {
		Container *struct {
			MachineID string `json:"machineIdentifier"`
		} `json:"MediaContainer"`
	}
	identity := musicServerIdentity{}
	identity.err = s.musicPlexRead(ctx, c, credential, "/identity", nil, &response)
	if identity.err == nil {
		if response.Container == nil || response.Container.MachineID == "" {
			identity.err = &plex.Error{Kind: plex.ErrResponse}
		} else {
			identity.machineID = response.Container.MachineID
		}
	}
	if s.identities == nil {
		s.identities = map[string]musicServerIdentity{}
	}
	s.identities[c.ID] = identity
	return identity.machineID, identity.err
}

type musicLibraryKey struct {
	connection, library string
}

type musicArtistCatalog struct {
	items []musicPlexMetadata
	err   error
}

func (s *musicStatusReader) libraryArtists(ctx context.Context, c store.Connection, credential string, library store.Library) ([]musicPlexMetadata, error) {
	key := musicLibraryKey{connection: c.ID, library: library.ID}
	if catalog, ok := s.artists[key]; ok {
		return catalog.items, catalog.err
	}
	if s.artists == nil {
		s.artists = map[musicLibraryKey]musicArtistCatalog{}
	}
	items, err := s.musicMetadata(ctx, c, credential, "/library/sections/"+url.PathEscape(library.ID)+"/all", url.Values{"type": {"8"}, "includeGuids": {"1"}}, "artist")
	s.artists[key] = musicArtistCatalog{items: items, err: err}
	return items, err
}

func mergeMusicContent(target, source musicContent) {
	for album, tracks := range source {
		if target[album] == nil {
			target[album] = musicTrackSet{}
		}
		for track := range tracks {
			target[album][track] = true
		}
	}
}

func (e *musicReadEvidence) merge(other musicReadEvidence) {
	if e.content == nil {
		e.content, e.known = musicContent{}, musicEditionCoverage{}
	}
	mergeMusicContent(e.content, other.content)
	for group, editions := range other.known {
		if e.known[group] == nil {
			e.known[group] = musicContent{}
		}
		mergeMusicContent(e.known[group], editions)
	}
	e.unknown = e.unknown || other.unknown
}

func (e musicReadEvidence) status(expected MusicCoverage) string {
	if expected.Known {
		full, present := len(expected.Releases) > 0, false
		for _, release := range expected.Releases {
			count := e.releaseTracks(release.ID)
			full = full && count >= release.Tracks
			present = present || count > 0
		}
		if full {
			return musicInLibrary
		}
		if e.unknown {
			return musicUnknown
		}
		if present {
			return musicPartial
		}
		return musicAbsent
	}
	if e.unknown || len(e.content) > 0 {
		return musicUnknown
	}
	return musicAbsent
}

// releaseTracks is the most identified tracks any one edition of a release
// group shows, the count completeness compares with the expected total.
func (e musicReadEvidence) releaseTracks(group string) int {
	count := 0
	for _, tracks := range e.known[strings.ToLower(group)] {
		count = max(count, len(tracks))
	}
	return count
}

func (e musicReadEvidence) counts() (int, int) {
	tracks := 0
	for _, observed := range e.content {
		tracks += len(observed)
	}
	return len(e.content), tracks
}

// musicStatus performs catalog reads only. Native Plex keys live for this read;
// acquisition and persisted request identity remain MusicBrainz IDs.
func (s *musicStatusReader) musicStatus(ctx context.Context, artistID, artistName, releaseID, releaseName string, expected MusicCoverage) MusicLibraryStatus {
	if expected.Known {
		tracks, ids := 0, map[string]bool{}
		for _, release := range expected.Releases {
			if release.ID == "" || release.Tracks <= 0 || ids[release.ID] {
				expected.Known = false
			}
			ids[release.ID] = true
			tracks += release.Tracks
		}
		expected.Known = expected.Known && len(expected.Releases) > 0 && (expected.Albums <= 0 || expected.Albums == len(expected.Releases)) && (expected.Tracks <= 0 || expected.Tracks == tracks)
	}
	scope := "artist"
	if releaseID != "" {
		scope = "requested release"
	} else if expected.Known {
		scope = "known Lidarr albums"
	}
	result := MusicLibraryStatus{Status: musicUnknown, CoverageScope: scope, Servers: []MusicServerStatus{}}
	rt, err := s.db.Runtime(ctx)
	if err != nil || !rt.Option(groups.Requests, groups.Availability) {
		return result
	}
	connections, err := s.db.Connections(ctx)
	if err != nil {
		result.Problem = "Plex connections unavailable"
		return result
	}
	read := musicReadEvidence{}
	for _, saved := range connections {
		if saved.Kind != "plex" || !rt.Allows(groups.Requests, saved.ID) {
			continue
		}
		server := MusicServerStatus{ConnectionID: saved.ID, Name: saved.Name, Status: musicUnknown, CoverageScope: scope, Libraries: []MusicLibraryEvidence{}}
		connection, credential, err := s.db.ConnectionWithCredential(ctx, saved.ID)
		if err != nil {
			server.Problem = "Plex connection unavailable"
			server.read.unknown = true
		} else {
			reader := *s
			reader.Service = s.guarded(func(rt store.Runtime) bool { return rt.Allows(groups.Requests, connection.ID) })
			server = reader.musicServerStatus(ctx, connection, credential, artistID, artistName, releaseID, releaseName, scope, expected)
			s.artists, s.identities = reader.artists, reader.identities
		}
		result.Servers = append(result.Servers, server)
		read.merge(server.read)
	}
	read.unknown = read.unknown || len(result.Servers) == 0
	result.Status = read.status(expected)
	result.ObservedAlbums, result.ObservedTracks = read.counts()
	result.CompletenessKnown = expected.Known && result.Status != musicUnknown
	return result
}

func (s *musicStatusReader) musicServerStatus(ctx context.Context, c store.Connection, credential, artistID, artistName, releaseID, releaseName, scope string, expected MusicCoverage) MusicServerStatus {
	return s.serverEvidence(ctx, c, credential, scope, expected, true, func(library store.Library, machineID string) MusicLibraryEvidence {
		return s.musicLibraryStatus(ctx, c, credential, library, machineID, artistID, artistName, releaseID, releaseName, scope, expected)
	})
}

// serverEvidence merges each selected music library's evidence. Without links
// it skips the identity read that native URLs need.
func (s *musicStatusReader) serverEvidence(ctx context.Context, c store.Connection, credential, scope string, expected MusicCoverage, links bool, libraryStatus func(store.Library, string) MusicLibraryEvidence) MusicServerStatus {
	server := MusicServerStatus{ConnectionID: c.ID, Name: c.Name, Status: musicUnknown, CoverageScope: scope, Libraries: []MusicLibraryEvidence{}, read: musicReadEvidence{unknown: true}}
	libraries := c.Libraries
	if slices.ContainsFunc(c.SelectedLibraries, func(selected string) bool {
		return !slices.ContainsFunc(libraries, func(library store.Library) bool { return library.ID == selected && library.Type != "" })
	}) {
		client, err := plex.New(c, credential, 15*time.Second, zerolog.Nop(), s.transport)
		if err != nil {
			server.Problem = "Plex library metadata unavailable"
			return server
		}
		libraries, err = client.Libraries(ctx)
		if err != nil {
			server.Problem = err.Error()
			return server
		}
	}
	for _, selected := range c.SelectedLibraries {
		if !slices.ContainsFunc(libraries, func(library store.Library) bool { return library.ID == selected }) {
			libraries = append(libraries, store.Library{ID: selected})
		}
	}
	machineID := ""
	if links {
		var err error
		if machineID, err = s.serverIdentity(ctx, c, credential); err != nil {
			server.Problem = err.Error()
		}
	}
	server.read.unknown = false
	for _, library := range libraries {
		if !slices.Contains(c.SelectedLibraries, library.ID) || (library.Type != "artist" && library.Type != "") {
			continue
		}
		evidence := MusicLibraryEvidence{LibraryID: library.ID, Name: library.Name, Status: musicUnknown, MatchBasis: "unresolved", CoverageScope: scope, Releases: []MusicReleaseEvidence{}}
		if library.Type == "" {
			evidence.Problem = "Plex library type unavailable"
			evidence.read.unknown = true
		} else {
			evidence = libraryStatus(library, machineID)
		}
		server.Libraries = append(server.Libraries, evidence)
		server.read.merge(evidence.read)
	}
	server.read.unknown = server.read.unknown || len(server.Libraries) == 0
	server.Status = server.read.status(expected)
	server.ObservedAlbums, server.ObservedTracks = server.read.counts()
	server.CompletenessKnown = expected.Known && server.Status != musicUnknown
	return server
}

func (s *musicStatusReader) musicLibraryStatus(ctx context.Context, c store.Connection, credential string, library store.Library, machineID, artistID, artistName, releaseID, releaseName, scope string, expected MusicCoverage) MusicLibraryEvidence {
	result := MusicLibraryEvidence{LibraryID: library.ID, Name: library.Name, Status: musicUnknown, MatchBasis: "unresolved", CoverageScope: scope, Releases: []MusicReleaseEvidence{}, read: musicReadEvidence{content: musicContent{}, known: musicEditionCoverage{}, unknown: true}}
	artists, err := s.libraryArtists(ctx, c, credential, library)
	if err != nil {
		result.Problem = err.Error()
		return result
	}
	artist, basis, unresolved := matchMusicMetadata(artists, artistID, artistName)
	result.MatchBasis = basis
	if unresolved {
		result.Problem = "Plex artist identity unresolved"
		return result
	}
	if artist == nil {
		result.read.unknown = false
		result.Status, result.CompletenessKnown = musicAbsent, expected.Known
		return result
	}
	result.NativeURL = musicNativeURL(c.URL, machineID, artist.RatingKey)
	albums, err := s.musicMetadata(ctx, c, credential, "/library/metadata/"+url.PathEscape(artist.RatingKey)+"/children", url.Values{"includeGuids": {"1"}}, "album")
	if err != nil {
		result.Problem = err.Error()
		return result
	}
	return s.releaseEvidence(ctx, c, credential, library, machineID, albums, releaseID, releaseName, expected, result)
}

// releaseEvidence reads tracks for the candidate albums and judges them
// against the expected release coverage.
func (s *musicStatusReader) releaseEvidence(ctx context.Context, c store.Connection, credential string, library store.Library, machineID string, albums []musicPlexMetadata, releaseID, releaseName string, expected MusicCoverage, result MusicLibraryEvidence) MusicLibraryEvidence {
	if releaseID != "" {
		wanted := MusicReleaseScope{ID: releaseID, Title: releaseName}
		for _, candidate := range expected.Releases {
			if strings.EqualFold(candidate.ID, releaseID) {
				wanted = candidate
				break
			}
		}
		album, _, unresolved := matchMusicRelease(albums, wanted, expected.Releases)
		if unresolved {
			result.Problem = "Plex release identity unresolved"
			result.NativeURL = ""
			return result
		}
		if album == nil {
			result.read.unknown = false
			result.Status, result.CompletenessKnown, result.NativeURL = musicAbsent, expected.Known, ""
			return result
		}
		albums = []musicPlexMetadata{*album}
		result.NativeURL = musicNativeURL(c.URL, machineID, album.RatingKey)
	}
	tracksByAlbum := map[string]musicTrackSet{}
	trackIdentityKnown := map[string]bool{}
	type releaseMatch struct {
		album      *musicPlexMetadata
		basis      string
		unresolved bool
	}
	matches := make([]releaseMatch, len(expected.Releases))
	for i, wanted := range expected.Releases {
		album, basis, unresolved := matchMusicRelease(albums, wanted, expected.Releases)
		matches[i] = releaseMatch{album: album, basis: basis, unresolved: unresolved}
	}
	result.read.unknown = !expected.Known
	for _, album := range albums {
		if _, seen := tracksByAlbum[album.RatingKey]; seen {
			continue
		}
		// Equal names do not establish equal albums. Keep catalog observations
		// local unless Plex exposes a reliable external identity.
		albumID := "plex:" + c.ID + "\x00" + library.ID + "\x00" + album.RatingKey
		if ids := album.musicBrainzIDs(); len(ids) == 1 {
			albumID = ids[0]
		}
		// Lidarr maps Plex edition GUIDs to their release group, so each
		// identified edition contributes to the same observed album.
		for _, wanted := range expected.Releases {
			if match, basis, _ := matchMusicRelease([]musicPlexMetadata{album}, wanted, expected.Releases); match != nil && basis == "musicbrainz" {
				albumID = strings.ToLower(wanted.ID)
				break
			}
		}
		if !expected.Known && releaseID == "" {
			// An unscoped artist hit needs only album catalog evidence. Track
			// counts report tracks actually read, never Plex's leafCount.
			mergeMusicContent(result.read.content, musicContent{albumID: {}})
			continue
		}
		tracks, err := s.musicMetadata(ctx, c, credential, "/library/metadata/"+url.PathEscape(album.RatingKey)+"/children", url.Values{"includeGuids": {"1"}}, "track")
		if err != nil {
			result.Problem = err.Error()
			result.read.unknown = true
			continue
		}
		observed, identified := identifyMusicTracks(tracks, c.ID+"\x00"+library.ID+"\x00"+album.RatingKey)
		tracksByAlbum[album.RatingKey], trackIdentityKnown[album.RatingKey] = observed, identified
		mergeMusicContent(result.read.content, musicContent{albumID: observed})
	}
	result.ObservedAlbums, result.ObservedTracks = result.read.counts()
	if !expected.Known || len(expected.Releases) == 0 {
		result.Problem = "Expected release coverage unavailable"
		return result
	}
	for i, wanted := range expected.Releases {
		entry := MusicReleaseEvidence{ReleaseGroupID: wanted.ID, Title: wanted.Title, Status: musicAbsent, MatchBasis: "unresolved", ExpectedTracks: wanted.Tracks}
		album, basis, unresolved := matches[i].album, matches[i].basis, matches[i].unresolved
		entry.MatchBasis = basis
		if unresolved || wanted.Tracks <= 0 {
			result.Problem = "Expected release coverage unresolved"
			result.read.unknown = true
			entry.Status = musicUnknown
			result.Releases = append(result.Releases, entry)
			continue
		}
		for _, candidate := range albums {
			match, _, _ := matchMusicRelease([]musicPlexMetadata{candidate}, wanted, expected.Releases)
			if match == nil || !trackIdentityKnown[candidate.RatingKey] {
				continue
			}
			group, edition := strings.ToLower(wanted.ID), "unidentified"
			if ids := candidate.musicBrainzIDs(); len(ids) > 0 {
				edition = "plex:" + c.ID + "\x00" + library.ID + "\x00" + candidate.RatingKey
				if len(ids) == 1 {
					edition = ids[0]
				}
				for _, id := range ids {
					if id != group && slices.ContainsFunc(wanted.ReleaseIDs, func(alias string) bool { return strings.EqualFold(alias, id) }) {
						edition = id
						break
					}
				}
			}
			if result.read.known[group] == nil {
				result.read.known[group] = musicContent{}
			}
			mergeMusicContent(result.read.known[group], musicContent{edition: tracksByAlbum[candidate.RatingKey]})
		}
		if album != nil {
			entry.ObservedTracks = len(tracksByAlbum[album.RatingKey])
			entry.NativeURL = musicNativeURL(c.URL, machineID, album.RatingKey)
			if !trackIdentityKnown[album.RatingKey] {
				result.Problem = "Plex track identity unavailable"
				result.read.unknown = true
				entry.Status = musicUnknown
				result.Releases = append(result.Releases, entry)
				continue
			}
			if entry.ObservedTracks >= wanted.Tracks {
				entry.Status = musicInLibrary
			} else if entry.ObservedTracks > 0 {
				entry.Status = musicPartial
			}
		}
		result.Releases = append(result.Releases, entry)
	}
	result.Status = result.read.status(expected)
	result.CompletenessKnown = result.Status != musicUnknown
	return result
}

type musicPlexMetadata struct {
	Thumb            string          `json:"thumb"`
	LibrarySectionID json.RawMessage `json:"librarySectionID"`
	RatingKey        string          `json:"ratingKey"`
	Title            string          `json:"title"`
	ParentTitle      string          `json:"parentTitle"`
	Type             string          `json:"type"`
	Index            int             `json:"index"`
	Disc             int             `json:"parentIndex"`
	GUID             string          `json:"guid"`
	GUIDs            []struct {
		ID string `json:"id"`
	} `json:"Guid"`
}

func identifyMusicTracks(tracks []musicPlexMetadata, localIdentity string) (musicTrackSet, bool) {
	seen, identified := musicTrackSet{}, true
	for _, track := range tracks {
		key := "plex:" + localIdentity + "\x00" + track.RatingKey
		if track.Index > 0 {
			disc := max(track.Disc, 1)
			key = strconv.Itoa(disc) + ":" + strconv.Itoa(track.Index)
		} else if ids := track.musicBrainzIDs(); len(ids) == 1 {
			key = ids[0]
			// Without a position, this ID cannot be reconciled with a copy
			// whose API exposes only its disc/track position.
			identified = false
		} else {
			identified = false
		}
		seen[key] = true
	}
	return seen, identified
}

func matchMusicRelease(albums []musicPlexMetadata, wanted MusicReleaseScope, expected []MusicReleaseScope) (*musicPlexMetadata, string, bool) {
	album, basis, unresolved := matchMusicMetadata(albums, wanted.ID, wanted.Title, wanted.ReleaseIDs...)
	if album != nil && basis == "name" {
		for _, other := range expected {
			if !strings.EqualFold(other.ID, wanted.ID) && strings.EqualFold(strings.TrimSpace(other.Title), strings.TrimSpace(wanted.Title)) {
				return nil, "unresolved", true
			}
		}
	}
	return album, basis, unresolved
}

// matchMusicMetadata allows exact name fallback only when that candidate has no
// exposed MusicBrainz identity. Conflicts and ambiguous names remain evidence.
func matchMusicMetadata(items []musicPlexMetadata, id, name string, aliases ...string) (*musicPlexMetadata, string, bool) {
	id, name = strings.TrimSpace(id), strings.TrimSpace(name)
	if id == "" && name == "" {
		return nil, "unresolved", true
	}
	wantedIDs := make([]string, 0, 1+len(aliases))
	for _, identity := range append([]string{id}, aliases...) {
		if identity != "" {
			wantedIDs = append(wantedIDs, strings.ToLower(identity))
		}
	}
	ids, names := []int{}, []int{}
	conflict, unidentifiedCandidates := false, false
	for i, item := range items {
		identities := item.musicBrainzIDs()
		unidentifiedCandidates = unidentifiedCandidates || len(identities) == 0
		if slices.ContainsFunc(identities, func(identity string) bool { return slices.Contains(wantedIDs, identity) }) {
			ids = append(ids, i)
		}
		if name != "" && strings.EqualFold(strings.TrimSpace(item.Title), strings.TrimSpace(name)) {
			if len(identities) == 0 {
				names = append(names, i)
			} else {
				conflict = true
			}
		}
	}
	if len(ids) > 0 {
		return &items[ids[0]], "musicbrainz", false
	}
	if conflict || len(names) > 1 {
		return nil, "unresolved", true
	}
	// A missing name prevents fallback for candidates without external IDs.
	// An empty catalog or candidates identified as other artists still proves
	// absence when the requested MusicBrainz identity is known.
	if name == "" && unidentifiedCandidates {
		return nil, "unresolved", true
	}
	if len(names) == 1 {
		return &items[names[0]], "name", false
	}
	return nil, "unresolved", false
}

func (m musicPlexMetadata) musicBrainzIDs() []string {
	guids := make([]string, 0, 1+len(m.GUIDs))
	guids = append(guids, m.GUID)
	for _, guid := range m.GUIDs {
		guids = append(guids, guid.ID)
	}
	ids := []string{}
	for _, guid := range guids {
		address, err := url.Parse(guid)
		if err != nil {
			continue
		}
		switch strings.ToLower(address.Scheme) {
		case "mbid", "musicbrainz", "musicbrainzartist", "musicbrainzalbum":
			id := address.Host
			if address.Path != "" && address.Path != "/" {
				id = strings.Trim(address.Path, "/")
			}
			if address.Opaque != "" {
				id = address.Opaque
			}
			ids = append(ids, strings.ToLower(id))
		case "com.plexapp.agents.lastfm":
			// Legacy artist GUIDs contain an MBID. Legacy album GUIDs can
			// instead contain artist/album names, which are not external IDs.
			if len(address.Host) == 36 && strings.Count(address.Host, "-") == 4 && address.Path == "" {
				ids = append(ids, strings.ToLower(address.Host))
			}
		}
	}
	return slices.Compact(slices.Sorted(slices.Values(ids)))
}

func musicNativeURL(base, machineID, key string) string {
	if machineID == "" || key == "" {
		return ""
	}
	address, err := url.Parse(base)
	if err != nil || address.Host == "" || (address.Scheme != "http" && address.Scheme != "https") {
		return ""
	}
	address.User, address.RawQuery, address.Fragment, address.RawFragment = nil, "", "", ""
	address.ForceQuery = false
	address = address.JoinPath("web/index.html")
	address.RawFragment = "!/server/" + url.PathEscape(machineID) + "/details?key=" + url.QueryEscape("/library/metadata/"+key)
	address.Fragment, _ = url.PathUnescape(address.RawFragment)
	return address.String()
}

func (s *Service) musicPlexRead(ctx context.Context, c store.Connection, credential, endpoint string, query url.Values, target any) error {
	// Match the application's existing Plex timeout, including response decoding.
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	base, err := url.Parse(c.URL)
	if err != nil {
		return &plex.Error{Kind: plex.ErrUnreachable}
	}
	address := base.JoinPath(endpoint)
	values := address.Query()
	for name, entries := range query {
		values[name] = entries
	}
	// Plex reads a filter operator from the raw key, as in artist.title==Name,
	// so an escaped operator must be restored.
	address.RawQuery = strings.ReplaceAll(values.Encode(), url.QueryEscape(plexEquals(""))+"=", "==")
	r, err := http.NewRequestWithContext(ctx, http.MethodGet, address.String(), nil)
	if err != nil {
		return &plex.Error{Kind: plex.ErrUnreachable}
	}
	r.Header.Set("Accept", "application/json")
	r.Header.Set("X-Plex-Product", "curatebrr")
	r.Header.Set("X-Plex-Client-Identifier", c.ID)
	r.Header.Set("X-Plex-Token", credential)
	if address.User != nil {
		password, _ := address.User.Password()
		r.SetBasicAuth(address.User.Username(), password)
	}
	response, err := s.transport.RoundTrip(r)
	if err != nil {
		return &plex.Error{Kind: plex.ErrUnreachable}
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		kind := plex.ErrResponse
		switch response.StatusCode {
		case 401, 403:
			kind = plex.ErrUnauthorized
		case 404:
			kind = plex.ErrNotFound
		case 502, 503, 504:
			kind = plex.ErrUnreachable
		}
		return &plex.Error{Kind: kind, StatusCode: response.StatusCode}
	}
	data, err := io.ReadAll(response.Body)
	if err != nil {
		return &plex.Error{Kind: plex.ErrUnreachable}
	}
	if json.Unmarshal(data, target) != nil {
		return &plex.Error{Kind: plex.ErrResponse}
	}
	return nil
}

// plexEquals names a Plex exact-match filter on field.
func plexEquals(field string) string { return field + "=" }

type albumReadBudget struct {
	remaining  int
	releaseIDs []string
	err        error
}

func (s *musicStatusReader) musicMetadata(ctx context.Context, c store.Connection, credential, endpoint string, query url.Values, kind string) ([]musicPlexMetadata, error) {
	items, err := s.Service.musicMetadata(ctx, c, credential, endpoint, query, kind, s.albumBudget)
	if s.albumBudget != nil && err != nil {
		s.albumBudget.err = err
	}
	return items, err
}

func (s *Service) musicMetadata(ctx context.Context, c store.Connection, credential, endpoint string, query url.Values, kind string, budget *albumReadBudget) ([]musicPlexMetadata, error) {
	if query == nil {
		query = url.Values{}
	}
	if budget != nil {
		query.Set("X-Plex-Container-Size", "500")
	}
	items := []musicPlexMetadata{}
	seen := map[string]bool{}
	start, pageSize := 0, 0
	for {
		var response struct {
			Container *struct {
				Size   *int                `json:"size"`
				Offset *int                `json:"offset"`
				Total  *int                `json:"totalSize"`
				Items  []musicPlexMetadata `json:"Metadata"`
			} `json:"MediaContainer"`
		}
		if budget != nil {
			if budget.remaining == 0 {
				return nil, &plex.Error{Kind: plex.ErrResponse}
			}
			budget.remaining--
		}
		if err := s.musicPlexRead(ctx, c, credential, endpoint, query, &response); err != nil {
			return nil, err
		}
		page := response.Container
		if page == nil || (page.Items == nil && page.Size == nil && page.Total == nil) || (page.Size != nil && *page.Size != len(page.Items)) || (page.Offset != nil && *page.Offset != start) || (start > 0 && page.Offset == nil) || (page.Total != nil && *page.Total < start+len(page.Items)) {
			return nil, &plex.Error{Kind: plex.ErrResponse}
		}
		for _, item := range page.Items {
			if item.RatingKey == "" || item.Type != kind {
				return nil, &plex.Error{Kind: plex.ErrResponse}
			}
			if !seen[item.RatingKey] {
				items = append(items, item)
				seen[item.RatingKey] = true
			}
		}
		if budget != nil && kind == "album" && slices.ContainsFunc(items, func(album musicPlexMetadata) bool {
			return slices.ContainsFunc(album.musicBrainzIDs(), func(id string) bool {
				return slices.ContainsFunc(budget.releaseIDs, func(wanted string) bool { return strings.EqualFold(id, wanted) })
			})
		}) {
			return items, nil
		}
		start += len(page.Items)
		if page.Total != nil {
			if start >= *page.Total {
				return items, nil
			}
			if len(page.Items) == 0 {
				return nil, &plex.Error{Kind: plex.ErrResponse}
			}
		} else if page.Size != nil || len(page.Items) == 0 || (pageSize > 0 && len(page.Items) < pageSize) {
			return items, nil
		}
		if budget != nil && kind == "album" {
			return nil, &plex.Error{Kind: plex.ErrResponse}
		}
		pageSize = len(page.Items)
		query.Set("X-Plex-Container-Start", strconv.Itoa(start))
		query.Set("X-Plex-Container-Size", strconv.Itoa(pageSize))
	}
}
