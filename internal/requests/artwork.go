// SPDX-License-Identifier: GPL-2.0-or-later

package requests

import (
	"context"
	"iter"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/musicart"
	"github.com/curatebrr/curatebrr/internal/plex"
	"github.com/curatebrr/curatebrr/internal/store"
)

// ArtworkQuery identifies an artist, album or playing track. A track's
// rating key belongs only to the Plex installation that reported the play.
type ArtworkQuery struct {
	Kind, ArtistID, Artist, ReleaseGroupID, Album string
	TrackID, Track, ServerID, RatingKey, GUID     string
}

type artworkLookup struct {
	*Service
	ArtworkQuery
	connections []store.Connection
	plexGroup   groups.Group
}

// ArtworkSources resolves the selected library's artwork on a cache miss.
// A playing track uses its parent album, never the artist's photo.
func (s *Service) ArtworkSources(ctx context.Context, q ArtworkQuery, connections []store.Connection) musicart.Sources {
	lookup := artworkLookup{s, q, connections, groups.Requests}
	switch q.Kind {
	case "track":
		lookup.plexGroup = groups.Playback
		if src := lookup.playingAlbum(ctx); src.PlexURL != "" {
			return src
		}
		album := lookup.lidarrAlbum(ctx)
		if album.Title == "" {
			return musicart.Sources{}
		}
		lookup.Kind, lookup.Album, lookup.ReleaseGroupID = "album", album.Title, album.ForeignAlbumID
		src := lookup.catalog(ctx, album)
		src.LidarrURL, src.Lidarr = album.PosterURL, nil
		return src
	case "artist", "album":
		return lookup.catalog(ctx, Album{})
	default:
		return musicart.Sources{}
	}
}

func (a artworkLookup) servers(ctx context.Context, kind string) iter.Seq2[store.Connection, string] {
	return func(yield func(store.Connection, string) bool) {
		group := groups.Requests
		if kind == "plex" {
			group = a.plexGroup
		}
		rt, err := a.db.Runtime(ctx)
		if err != nil {
			return
		}
		for _, listed := range a.connections {
			if listed.Kind != kind || !rt.Allows(group, listed.ID) {
				continue
			}
			c, key, err := a.db.ConnectionWithCredential(ctx, listed.ID)
			if err != nil || c.Kind != kind || c.Revision != listed.Revision || c.CredentialRevision != listed.CredentialRevision {
				continue
			}
			if !yield(c, key) {
				return
			}
		}
	}
}

func (a artworkLookup) plexReader(id string) *Service {
	return a.guarded(func(rt store.Runtime) bool { return rt.Allows(a.plexGroup, id) })
}

var (
	metadataKey = regexp.MustCompile(`^[1-9][0-9]*$`)
	thumbPath   = regexp.MustCompile(`^/library/metadata/([1-9][0-9]*)/thumb(?:/[0-9]+)?$`)
)

func plexThumb(c store.Connection, key, thumb string) string {
	if thumb == "" && metadataKey.MatchString(key) {
		thumb = "/library/metadata/" + key + "/thumb"
	}
	match := thumbPath.FindStringSubmatch(thumb)
	if match == nil || (key != "" && match[1] != key) {
		return ""
	}
	address, err := url.JoinPath(c.URL, thumb)
	if err != nil {
		return ""
	}
	return address
}

func selectedMusicLibrary(c store.Connection, lib store.Library) bool {
	return lib.Type == "artist" && slices.Contains(c.SelectedLibraries, lib.ID)
}

type playingTrack struct {
	plex.WatchItem
	ParentGUID      string `json:"parentGuid"`
	ParentTitle     string `json:"parentTitle"`
	ParentRatingKey string `json:"parentRatingKey"`
	ParentThumb     string `json:"parentThumb"`
}

func (a artworkLookup) matchesTrack(item playingTrack) bool {
	if item.Type != "track" || item.RatingKey != a.RatingKey {
		return false
	}
	if a.GUID != "" {
		if guid, _, _ := strings.Cut(item.GUID, "?"); guid == a.GUID {
			return true
		}
		for _, guid := range item.GUIDs {
			if guid.ID == a.GUID {
				return true
			}
		}
		return false
	}
	return a.Track != "" && a.Artist != "" && strings.EqualFold(a.Track, item.Title) && strings.EqualFold(a.Artist, item.GrandparentTitle)
}

func (a artworkLookup) playingAlbum(ctx context.Context) musicart.Sources {
	if a.ServerID == "" || !metadataKey.MatchString(a.RatingKey) {
		return musicart.Sources{}
	}
	for c, key := range a.servers(ctx, "plex") {
		reader := musicStatusReader{Service: a.plexReader(c.ID)}
		if !slices.ContainsFunc(c.Libraries, func(lib store.Library) bool { return selectedMusicLibrary(c, lib) }) {
			continue
		}
		machine, err := reader.serverIdentity(ctx, c, key)
		if err != nil || machine != a.ServerID {
			continue
		}
		var result struct {
			Container struct {
				Items []playingTrack `json:"Metadata"`
			} `json:"MediaContainer"`
		}
		err = reader.musicPlexRead(ctx, c, key, "/library/metadata/"+a.RatingKey, url.Values{"includeGuids": {"1"}}, &result)
		if err != nil || len(result.Container.Items) != 1 {
			continue
		}
		item := result.Container.Items[0]
		if !a.matchesTrack(item) || !slices.ContainsFunc(c.Libraries, func(lib store.Library) bool {
			return lib.ID == item.LibraryID() && selectedMusicLibrary(c, lib)
		}) {
			continue
		}
		if thumb := plexThumb(c, item.ParentRatingKey, item.ParentThumb); thumb != "" {
			if item.ParentTitle != "" {
				a.Kind, a.Album = "album", item.ParentTitle
			}
			return musicart.Sources{PlexURL: thumb, PlexToken: key, Fallback: func(ctx context.Context) musicart.Sources {
				parent := a.albumMetadata(ctx, c, key, item)
				return a.albumFallback(ctx, &parent)
			}}
		}
	}
	return musicart.Sources{}
}

func (a artworkLookup) albumMetadata(ctx context.Context, c store.Connection, key string, item playingTrack) musicPlexMetadata {
	parent := musicPlexMetadata{GUID: item.ParentGUID}
	if len(parent.musicBrainzIDs()) > 0 || !metadataKey.MatchString(item.ParentRatingKey) {
		return parent
	}
	albums, err := a.plexReader(c.ID).musicMetadata(ctx, c, key, "/library/metadata/"+item.ParentRatingKey, url.Values{"includeGuids": {"1"}}, "album", nil)
	if err != nil || len(albums) != 1 || albums[0].RatingKey != item.ParentRatingKey ||
		(plex.WatchItem{LibrarySectionID: albums[0].LibrarySectionID}).LibraryID() != item.LibraryID() ||
		(item.ParentGUID != "" && albums[0].GUID != item.ParentGUID) {
		return parent
	}
	return albums[0]
}

func (a artworkLookup) catalog(ctx context.Context, album Album) musicart.Sources {
	id, name, kind := a.ArtistID, a.Artist, "8"
	src := musicart.Sources{ArtistID: id, Lidarr: a.lidarrArtist}
	if a.Kind == "album" {
		id, name, kind = a.ReleaseGroupID, a.Album, "9"
		src = musicart.Sources{ReleaseGroupID: id}
		src.Lidarr = func(ctx context.Context) string { return a.lidarrAlbum(ctx).PosterURL }
	}
	if strings.TrimSpace(name) == "" {
		return src
	}
	items, thumbs := a.candidates(ctx, kind, name, id)
	var match *musicPlexMetadata
	if id == "" {
		src.Ambiguous = len(items) > 1
		if len(items) == 1 {
			match = &items[0]
			if ids := match.musicBrainzIDs(); a.Kind == "artist" && len(ids) == 1 {
				a.ArtistID, src.ArtistID = ids[0], ids[0]
				src.Lidarr = a.lidarrArtist
			}
		}
		if a.Kind == "album" {
			src.Fallback = func(ctx context.Context) musicart.Sources { return a.albumFallback(ctx, match) }
		}
	} else {
		var conflict bool
		match, _, conflict = matchMusicMetadata(items, id, name)
		if conflict && a.Kind == "album" {
			if album.ForeignAlbumID == "" {
				album = a.lidarrAlbum(ctx)
			}
			editions := releaseCoverage(album).Releases[0].ReleaseIDs
			match, _, _ = matchMusicMetadata(items, id, name, editions...)
			if match != nil {
				for _, edition := range match.musicBrainzIDs() {
					if slices.Contains(editions, edition) {
						src.ReleaseID = edition
						break
					}
				}
			}
			src.LidarrURL, src.Lidarr = album.PosterURL, nil
		}
	}
	for i := range items {
		if match == &items[i] && thumbs[i].url != "" {
			src.PlexURL, src.PlexToken = thumbs[i].url, thumbs[i].token
		}
	}
	return src
}

type plexArtwork struct{ url, token string }

func (a artworkLookup) candidates(ctx context.Context, kind, name, id string) ([]musicPlexMetadata, []plexArtwork) {
	var items []musicPlexMetadata
	var thumbs []plexArtwork
	for c, key := range a.servers(ctx, "plex") {
		for _, lib := range c.Libraries {
			if !selectedMusicLibrary(c, lib) {
				continue
			}
			query := url.Values{"type": {kind}, "title": {name}, "includeGuids": {"1"}}
			candidates, err := a.plexReader(c.ID).musicMetadata(ctx, c, key, "/library/sections/"+url.PathEscape(lib.ID)+"/all", query, a.Kind, nil)
			if err != nil {
				continue
			}
			for _, item := range candidates {
				if len(item.LibrarySectionID) != 0 && (plex.WatchItem{LibrarySectionID: item.LibrarySectionID}).LibraryID() != lib.ID {
					continue
				}
				if kind == "9" && (a.Artist == "" || !strings.EqualFold(item.ParentTitle, a.Artist)) && len(item.musicBrainzIDs()) == 0 {
					continue
				}
				if id == "" && (!strings.EqualFold(item.Title, name) || (kind == "9" && !strings.EqualFold(item.ParentTitle, a.Artist))) {
					continue
				}
				items = append(items, item)
				thumbs = append(thumbs, plexArtwork{plexThumb(c, item.RatingKey, item.Thumb), key})
			}
		}
	}
	return items, thumbs
}

func (a artworkLookup) lidarrArtist(ctx context.Context) string {
	if a.ArtistID == "" {
		return ""
	}
	for c, key := range a.servers(ctx, "lidarr") {
		artist, _, err := a.managedArtist(ctx, c, key, a.ArtistID)
		if err == nil && artist.PosterURL != "" {
			return artist.PosterURL
		}
	}
	return ""
}

func (a artworkLookup) albumFallback(ctx context.Context, item *musicPlexMetadata) musicart.Sources {
	if item != nil {
		if ids := item.musicBrainzIDs(); len(ids) > 0 {
			return musicart.Sources{PlexAlbumIDs: ids, Lidarr: func(ctx context.Context) string { return a.lidarrAlbum(ctx).PosterURL }}
		}
	}
	album := a.lidarrAlbum(ctx)
	return musicart.Sources{ReleaseGroupID: album.ForeignAlbumID, LidarrURL: album.PosterURL}
}

func (a artworkLookup) lidarrAlbum(ctx context.Context) Album {
	if a.ReleaseGroupID == "" && a.ArtistID == "" {
		return Album{}
	}
	for c, key := range a.servers(ctx, "lidarr") {
		query := url.Values{"foreignAlbumId": {a.ReleaseGroupID}}
		if a.ReleaseGroupID == "" {
			artist, _, err := a.managedArtist(ctx, c, key, a.ArtistID)
			if err != nil || artist.ID == 0 {
				continue
			}
			if a.Kind == "track" {
				tracks, err := a.artistTracks(ctx, c, key, artist.ID)
				if err != nil {
					continue
				}
				match := (ArtistTracks{Tracks: tracks}).match(&a.TrackID, &a.Track)
				if match != nil && match.release != nil {
					return *match.release
				}
				continue
			}
			query = url.Values{"artistId": {strconv.FormatInt(artist.ID, 10)}}
		}
		var albums []Album
		if err := a.exchange(ctx, c, key, "GET", "/api/v1/album", query, nil, &albums); err != nil {
			continue
		}
		var match *Album
		for i := range albums {
			album := &albums[i]
			if a.ReleaseGroupID != "" {
				if strings.EqualFold(album.ForeignAlbumID, a.ReleaseGroupID) {
					return *album
				}
			} else if strings.EqualFold(album.Title, a.Album) {
				if match != nil {
					return Album{}
				}
				match = album
			}
		}
		if match != nil {
			return *match
		}
	}
	return Album{}
}
