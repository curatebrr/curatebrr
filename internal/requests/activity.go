// SPDX-License-Identifier: GPL-2.0-or-later

package requests

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/curatebrr/curatebrr/internal/connections"
	"github.com/curatebrr/curatebrr/internal/evidence"
	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/plex"
	"github.com/curatebrr/curatebrr/internal/store"
)

type activityServer struct {
	ConnectionID string `json:"connectionId"`
	Name         string `json:"name"`
	Kind         string `json:"kind"`
	URL          string `json:"url"`
	NativeURL    string `json:"nativeUrl,omitempty"`
}
type activityTitle struct {
	ConnectionID string           `json:"connectionId"`
	Identity     string           `json:"identity"`
	Title        string           `json:"title"`
	ArrURL       string           `json:"arrUrl,omitempty"`
	MediaServers []activityServer `json:"mediaServers"`
	ConfirmedAt  time.Time        `json:"confirmedAt"`
}
type activityEpisode struct {
	Name        string    `json:"name"`
	ConfirmedAt time.Time `json:"confirmedAt"`
}
type activitySeason struct {
	Season   int               `json:"season"`
	Episodes []activityEpisode `json:"episodes"`
}
type activitySeries struct {
	ConnectionID string           `json:"connectionId"`
	Identity     string           `json:"identity"`
	Title        string           `json:"title"`
	ArrURL       string           `json:"arrUrl,omitempty"`
	MediaServers []activityServer `json:"mediaServers"`
	Seasons      []activitySeason `json:"seasons"`
}
type activityArtist struct {
	Identity string `json:"identity"`
	Name     string `json:"name"`
}
type activityAlbum struct {
	ConnectionID string           `json:"connectionId"`
	Identity     string           `json:"identity"`
	Title        string           `json:"title"`
	Artist       activityArtist   `json:"artist"`
	ArrURL       string           `json:"arrUrl,omitempty"`
	MediaServers []activityServer `json:"mediaServers"`
	ConfirmedAt  time.Time        `json:"confirmedAt"`
}
type activityDigest struct {
	Movies      []activityTitle   `json:"movies"`
	Episodes    []activitySeries  `json:"episodes"`
	Albums      []activityAlbum   `json:"albums"`
	Unavailable map[string]string `json:"unavailable"`
}

// Activity reads timestamped current-file confirmations without contacting upstream services.
func (s *Service) Activity(w http.ResponseWriter, r *http.Request) {
	since, err := time.Parse(time.RFC3339Nano, r.URL.Query().Get("since"))
	if err != nil {
		fail(w, http.StatusBadRequest, errors.New("since is required and must be an RFC3339 timestamp with a timezone"))
		return
	}
	if state := r.URL.Query().Get("state"); state != "" && state != "confirmed" {
		fail(w, http.StatusBadRequest, errors.New("state must be confirmed"))
		return
	}
	result, err := s.activity(r.Context(), since)
	if err != nil {
		fail(w, http.StatusInternalServerError, errors.New("confirmed activity unavailable"))
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	respond(w, http.StatusOK, result)
}

type activityEvidence struct {
	title   store.ArrTitle
	times   map[string]time.Time
	latest  time.Time
	servers map[string]activityServer
}

func (a *activityEvidence) after(since time.Time, kind string) bool {
	if kind == "movie" {
		if len(a.times) == 0 || len(a.times) != len(a.title.Files) {
			return false
		}
		for _, at := range a.times {
			if at.After(a.latest) {
				a.latest = at
			}
		}
		return a.latest.After(since)
	}
	if a.title.Activity == nil {
		return false
	}
	for _, episode := range a.title.Activity.Episodes {
		if at := a.times[episode.Path]; !at.IsZero() && at.After(since) && slices.Contains(a.title.Files, episode.ArrFile) {
			return true
		}
	}
	return false
}

func (s *Service) activity(ctx context.Context, since time.Time) (activityDigest, error) {
	result := activityDigest{Movies: []activityTitle{}, Episodes: []activitySeries{}, Albums: []activityAlbum{}, Unavailable: map[string]string{}}
	err := s.db.ReadRequests(ctx, func(snapshot *store.RequestSnapshot) error {
		return s.readActivity(ctx, snapshot, since, &result)
	})
	return result, err
}

func (s *Service) readActivity(ctx context.Context, snapshot *store.RequestSnapshot, since time.Time, result *activityDigest) error {
	catalog := s.catalogFor(snapshot, groups.Refreshes)
	sources := []string{}
	for id, source := range catalog.connections {
		if source.Kind == "radarr" || source.Kind == "sonarr" {
			sources = append(sources, id)
		}
	}
	slices.Sort(sources)
	for _, id := range sources {
		source := catalog.connections[id]
		rows, err := snapshot.ConfirmedActivity(ctx, source)
		if err != nil {
			return err
		}
		titles := map[int64]*activityEvidence{}
		order := []int64{}
		for _, row := range rows {
			if row.DecodeErr != nil {
				s.log.Error().Err(row.DecodeErr).Int64("arrTitleId", row.Title.ID).Str("connectionId", id).Msg("Activity record skipped")
				continue
			}
			title, observation := row.Title, row.Observation
			if observation.Title.ExternalID != title.ExternalID || observation.State != store.ConfirmationConfirmed {
				continue
			}
			server, eligible := catalog.observationServer(&observation)
			if !eligible || server.FileRefreshServer() {
				continue
			}
			proof := observation.Observation(server)
			arrival := titles[title.ID]
			if arrival == nil {
				arrival = &activityEvidence{title: title, times: map[string]time.Time{}, servers: map[string]activityServer{}}
				titles[title.ID] = arrival
				order = append(order, title.ID)
			}
			agrees := false
			libraryID, libraryKnown := "", true
			for _, file := range observation.Expected {
				if !slices.Contains(title.Files, file) {
					continue
				}
				mapped, eligible := connections.EligiblePath(server, file.Path)
				if server.Kind == "plex" && (!eligible || proof.File(store.ArrFile{Path: mapped, Size: file.Size}) != evidence.Match) {
					continue
				}
				agrees = true
				library := connections.VideoLibrary(server, mapped)
				if !eligible || library == "" || (libraryID != "" && libraryID != library) {
					libraryKnown = false
				}
				libraryID = library
				at := observation.ConfirmedAt(file)
				if server.Kind != "silo" || at.IsZero() {
					continue
				}
				previous := arrival.times[file.Path]
				if previous.IsZero() || at.Before(previous) {
					arrival.times[file.Path] = at
				}
			}
			if agrees {
				nativeURL := ""
				if libraryKnown {
					nativeURL = s.activityNativeURL(server, libraryID, title.ExternalID)
				}
				if previous, exists := arrival.servers[server.ID]; exists && previous.NativeURL != nativeURL {
					nativeURL = ""
				}
				arrival.servers[server.ID] = activityServer{ConnectionID: server.ID, Name: server.Name, Kind: server.Kind, URL: publicURL(server.URL), NativeURL: nativeURL}
			}
		}
		kind := "movie"
		if source.Kind == "sonarr" {
			kind = "series"
		}
		order = slices.DeleteFunc(order, func(id int64) bool {
			return !titles[id].after(since, kind)
		})
		if len(order) == 0 {
			continue
		}
		for _, server := range catalog.servers {
			server.catalog = store.CatalogBatch{}
			var files []store.ArrFile
			for _, id := range order {
				if _, exists := titles[id].servers[server.connection.ID]; !exists {
					files = append(files, titles[id].title.Files...)
				}
			}
			if len(files) > 0 {
				if err := server.load(ctx, snapshot, files, nil); err != nil {
					s.log.Error().Err(err).Str("connectionId", id).Str("serverId", server.connection.ID).Msg("Activity catalog evidence skipped")
				}
			}
		}
		for _, titleID := range order {
			evidence := titles[titleID]
			title := evidence.title
			info := requestInfo{Kind: kind}
			if len(evidence.servers) < len(catalog.servers) {
				catalogAgreement(source, title, nil, &info, catalog)
			}
			for _, server := range info.MediaServers {
				if _, confirmed := evidence.servers[server.ConnectionID]; !confirmed && server.Status == requestServerMatched {
					evidence.servers[server.ConnectionID] = activityServer{ConnectionID: server.ConnectionID, Name: server.Name, Kind: server.Kind, URL: server.URL, NativeURL: s.activityNativeURL(catalog.connections[server.ConnectionID], server.LibraryID, title.ExternalID)}
				}
			}
			servers := []activityServer{}
			for _, server := range evidence.servers {
				servers = append(servers, server)
			}
			slices.SortFunc(servers, func(a, b activityServer) int {
				if a.ConnectionID < b.ConnectionID {
					return -1
				}
				if a.ConnectionID > b.ConnectionID {
					return 1
				}
				return 0
			})
			arrURL := ""
			if title.Activity != nil && title.Activity.Slug != "" {
				arrURL = musicLink(source, kind, title.Activity.Slug)
			}
			if source.Kind == "radarr" {
				result.Movies = append(result.Movies, activityTitle{ConnectionID: id, Identity: title.ExternalID, Title: title.Name, ArrURL: arrURL, MediaServers: servers, ConfirmedAt: evidence.latest})
				continue
			}
			group := activitySeries{ConnectionID: id, Identity: title.ExternalID, Title: title.Name, ArrURL: arrURL, MediaServers: servers, Seasons: []activitySeason{}}
			for _, episode := range title.Activity.Episodes {
				if !slices.Contains(title.Files, episode.ArrFile) {
					continue
				}
				at := evidence.times[episode.Path]
				if at.IsZero() || !at.After(since) {
					continue
				}
				i := slices.IndexFunc(group.Seasons, func(season activitySeason) bool { return season.Season == episode.Season })
				if i < 0 {
					group.Seasons = append(group.Seasons, activitySeason{Season: episode.Season, Episodes: []activityEpisode{}})
					i = len(group.Seasons) - 1
				}
				group.Seasons[i].Episodes = append(group.Seasons[i].Episodes, activityEpisode{Name: episode.Name, ConfirmedAt: at})
			}
			if len(group.Seasons) > 0 {
				slices.SortFunc(group.Seasons, func(a, b activitySeason) int { return a.Season - b.Season })
				for i := range group.Seasons {
					slices.SortFunc(group.Seasons[i].Episodes, func(a, b activityEpisode) int { return strings.Compare(a.Name, b.Name) })
				}
				result.Episodes = append(result.Episodes, group)
			}
		}
	}
	if !catalog.runtime.Resolution.AlbumConfirmation {
		return nil
	}
	rows, err := snapshot.AlbumConfirmations(ctx, since)
	if err != nil {
		return err
	}
	type albumKey struct{ connectionID, releaseGroup string }
	albums := map[albumKey]int{}
	for _, row := range rows {
		source, sourceExists := catalog.connections[row.ConnectionID]
		server, serverExists := catalog.connections[row.ServerID]
		if !sourceExists || source.Kind != "lidarr" || !serverExists || server.Kind != "plex" {
			continue
		}
		key := albumKey{row.ConnectionID, row.ReleaseGroupID}
		i, exists := albums[key]
		if !exists {
			i = len(result.Albums)
			albums[key] = i
			result.Albums = append(result.Albums, activityAlbum{ConnectionID: row.ConnectionID, Identity: row.ReleaseGroupID, Title: row.Title,
				Artist: activityArtist{Identity: row.ArtistID, Name: row.ArtistName}, ArrURL: musicLink(source, "album", row.ReleaseGroupID),
				ConfirmedAt: row.ConfirmedAt, MediaServers: []activityServer{}})
		}
		album := &result.Albums[i]
		// Stored times are RFC3339Nano text, which does not sort chronologically,
		// so the earliest confirmation is chosen here rather than by row order.
		if row.ConfirmedAt.Before(album.ConfirmedAt) {
			album.ConfirmedAt = row.ConfirmedAt
		}
		nativeURL := ""
		if row.LibraryID != "" {
			nativeURL = s.basePath + "/api/activity/open?" + url.Values{"connectionId": {server.ID}, "lidarrId": {row.ConnectionID}, "identity": {row.ReleaseGroupID}}.Encode()
		}
		album.MediaServers = append(album.MediaServers, activityServer{ConnectionID: server.ID, Name: server.Name, Kind: server.Kind, URL: publicURL(server.URL), NativeURL: nativeURL})
	}
	result.Albums = slices.DeleteFunc(result.Albums, func(album activityAlbum) bool { return !album.ConfirmedAt.After(since) })
	slices.SortStableFunc(result.Albums, func(a, b activityAlbum) int { return a.ConfirmedAt.Compare(b.ConfirmedAt) })
	for i := range result.Albums {
		slices.SortFunc(result.Albums[i].MediaServers, func(a, b activityServer) int { return strings.Compare(a.ConnectionID, b.ConnectionID) })
	}

	return nil
}

func (s *Service) activityNativeURL(server store.Connection, libraryID, identity string) string {
	return s.basePath + "/api/activity/open?" + url.Values{"connectionId": {server.ID}, "libraryId": {libraryID}, "identity": {identity}}.Encode()
}

// OpenActivity resolves a title against the current server without persisting its native ID.
func (s *Service) OpenActivity(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	query := r.URL.Query()
	allowed := func(rt store.Runtime) bool {
		serverID := query.Get("connectionId")
		if source := query.Get("lidarrId"); source != "" {
			return albumAllowed(source, serverID)(rt)
		}
		return rt.Option(groups.Refreshes, groups.Confirmation) && rt.Allows(groups.Refreshes, serverID)
	}
	rt, err := s.db.Runtime(r.Context())
	if err != nil || !allowed(rt) {
		http.NotFound(w, r)
		return
	}
	s = s.guarded(allowed)
	server, credential, err := s.db.ConnectionWithCredential(r.Context(), query.Get("connectionId"))
	if err != nil || (server.Kind != "plex" && server.Kind != "silo") {
		reason := "unsupported server kind"
		switch {
		case errors.Is(err, store.ErrConnectionNotFound):
			reason = "connection not found"
		case err != nil:
			reason = "connection read failed"
		}
		s.log.Debug().Err(err).Str("connectionId", query.Get("connectionId")).Str("libraryId", query.Get("libraryId")).Str("reason", reason).Msg("Native title link unresolved")
		fail(w, http.StatusNotFound, errors.New(reason))
		return
	}
	library := query.Get("libraryId")
	identity := query.Get("identity")
	var album store.AlbumConfirmation
	var scope store.AlbumScope
	if sourceID := query.Get("lidarrId"); sourceID != "" {
		album, scope, err = s.db.AlbumLink(r.Context(), server.ID, sourceID, identity)
		if err != nil || server.Kind != "plex" || album.LibraryID == "" {
			s.log.Debug().Err(err).Str("connectionId", server.ID).Str("identity", identity).Str("reason", "album confirmation unavailable").Msg("Native title link unresolved")
			fail(w, http.StatusNotFound, errors.New("album confirmation unavailable"))
			return
		}
		library = album.LibraryID
	}
	if !slices.Contains(server.SelectedLibraries, library) {
		s.log.Debug().Str("connectionId", server.ID).Str("libraryId", library).Str("reason", "library not selected").Msg("Native title link unresolved")
		fail(w, http.StatusNotFound, errors.New("library not selected"))
		return
	}
	if album.LibraryID == "" && !strings.HasPrefix(identity, "tmdb:") && !strings.HasPrefix(identity, "tvdb:") {
		fail(w, http.StatusNotFound, errors.New("title identity or selected library is unavailable"))
		return
	}
	var link string
	if album.LibraryID != "" {
		link, err = s.albumLink(r.Context(), server, credential, album, scope)
	} else {
		link, err = s.videoLink(r.Context(), server, library, identity, strings.HasPrefix(identity, "tvdb:"))
	}
	if err != nil || link == "" {
		s.log.Debug().Err(err).Str("connectionId", server.ID).Str("libraryId", library).Str("identity", identity).Msg("Native title link unresolved")
		fail(w, http.StatusNotFound, errors.New("title could not be resolved on the media server"))
		return
	}
	http.Redirect(w, r, link, http.StatusFound) //nolint:gosec // The destination comes from the saved media-server URL and a live native ID, never a caller-supplied URL.
}

func (s *Service) albumLink(ctx context.Context, server store.Connection, credential string, album store.AlbumConfirmation, scope store.AlbumScope) (string, error) {
	identity := "mbid:" + album.ReleaseGroupID
	guid, err := s.db.PlexGUID(ctx, server.ID, album.LibraryID, identity)
	if err != nil {
		return "", err
	}
	key := ""
	if guid != "" {
		client, err := plex.New(server, credential, 15*time.Second, s.log, s.transport)
		if err != nil {
			return "", err
		}
		key, err = client.KeyByGUID(ctx, album.LibraryID, "9", guid, "")
		if err != nil {
			s.log.Debug().Err(err).Str("connectionId", server.ID).Msg("Plex GUID lookup failed; using album lookup")
		}
	}
	reader := musicStatusReader{Service: s, albumBudget: &albumReadBudget{remaining: 1, releaseIDs: append([]string{album.ReleaseGroupID}, scope.ReleaseIDs...)}}
	if key == "" {
		release := MusicReleaseScope{ID: album.ReleaseGroupID, Title: album.Title, ReleaseIDs: scope.ReleaseIDs}
		albums, err := reader.importedAlbums(ctx, server, credential, album.LibraryID, album.ArtistName, release, album.QueryRoute)
		if err != nil {
			return "", err
		}
		matched, _, _ := matchMusicRelease(albums, release, []MusicReleaseScope{release})
		if album.ReleaseID != "" {
			for _, candidate := range albums {
				if !slices.ContainsFunc(candidate.musicBrainzIDs(), func(id string) bool { return strings.EqualFold(id, album.ReleaseID) }) {
					continue
				}
				preferred, _, _ := matchMusicRelease([]musicPlexMetadata{candidate}, release, []MusicReleaseScope{release})
				if preferred != nil {
					matched = preferred
					break
				}
			}
		}
		guid = fallbackAlbumGUID(albums, matched, release)
		if err := s.db.RecordPlexGUIDs(ctx, server.ID, []store.PlexGUID{{LibraryID: album.LibraryID, Identity: identity, GUID: guid}}, s.clock.Now()); err != nil {
			s.log.Debug().Err(err).Str("connectionId", server.ID).Msg("Plex GUID self-heal failed")
		}
		if matched == nil {
			return "", nil
		}
		key = matched.RatingKey
	}
	machine, err := reader.serverIdentity(ctx, server, credential)
	if err != nil {
		return "", err
	}
	return musicNativeURL(server.URL, machine, key), nil
}
