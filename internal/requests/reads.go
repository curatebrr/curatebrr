// SPDX-License-Identifier: GPL-2.0-or-later

package requests

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/curatebrr/curatebrr/internal/auth"
	"github.com/curatebrr/curatebrr/internal/connections"
	"github.com/curatebrr/curatebrr/internal/evidence"
	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
)

type requestInfo struct {
	ConfirmedBy      string              `json:"confirmedBy,omitempty"`
	ProgressStatus   string              `json:"progressStatus,omitempty"`
	ProgressProblems []string            `json:"progressProblems,omitempty"`
	ProgressHistory  []progressEvent     `json:"progressHistory,omitempty"`
	ProgressCounts   *progressCounts     `json:"progressCounts,omitempty"`
	Ongoing          bool                `json:"ongoing"`
	Kind             string              `json:"kind"`
	Title            string              `json:"title"`
	PosterURL        string              `json:"posterUrl,omitempty"`
	ArrURL           string              `json:"arrUrl,omitempty"`
	ArrStatus        string              `json:"arrStatus,omitempty"`
	MediaServers     []requestServer     `json:"mediaServers,omitempty"`
	Watch            *store.RequestWatch `json:"watch,omitempty"`
}

type requestServerStatus string

const (
	requestServerMatched requestServerStatus = "matched"
	requestServerPresent requestServerStatus = "present"
)

type requestServer struct {
	receipt      *store.RefreshConfirmation
	ConnectionID string              `json:"connectionId"`
	Name         string              `json:"name"`
	Kind         string              `json:"kind"`
	URL          string              `json:"url,omitempty"`
	NativeURL    string              `json:"nativeUrl,omitempty"`
	Status       requestServerStatus `json:"status"`
	InLibrary    bool                `json:"inLibrary,omitzero"`
	Reason       string              `json:"reason,omitempty"`
	LibraryID    string              `json:"libraryId,omitempty"`
}

type movieRecord struct {
	store.MovieRequest
	requestInfo
}
type seriesRecord struct {
	store.SeriesRequest
	requestInfo
}
type musicRecord struct {
	store.MusicRequest
	requestInfo
}

func movieRead(record store.MovieRequest, catalog *requestCatalog) (movieRecord, error) {
	var movie Movie
	if err := json.Unmarshal(record.Movie, &movie); err != nil {
		return movieRecord{}, err
	}
	movie.PosterURL = catalog.runtime.OutsideSources().Poster(movie.PosterURL)
	if string(record.Movie) != "null" {
		data, err := json.Marshal(movie)
		if err != nil {
			return movieRecord{}, err
		}
		record.Movie = data
	}
	info := requestInfo{Kind: "movie", Title: movie.Title, PosterURL: movie.PosterURL}
	evidence, err := libraryInfo(record.ConnectionID, record.ArrGeneration, "tmdb:"+strconv.FormatInt(record.TMDBID, 10), movie.ID, movie.TitleSlug, nil, &info, catalog)
	if err == nil {
		err = videoProgress(evidence, record.State, record.Problem, movie.ID, record.CreatedAt, nil, &info, catalog)
	}
	info.Watch = catalog.watches[record.ID]
	return movieRecord{record, info}, err
}
func seriesRead(record store.SeriesRequest, catalog *requestCatalog) (seriesRecord, error) {
	var series Series
	if err := json.Unmarshal(record.Series, &series); err != nil {
		return seriesRecord{}, err
	}
	series.PosterURL = catalog.runtime.OutsideSources().Poster(series.PosterURL)
	if string(record.Series) != "null" {
		data, err := json.Marshal(series)
		if err != nil {
			return seriesRecord{}, err
		}
		record.Series = data
	}
	info := requestInfo{Kind: "series", Title: series.Title, PosterURL: series.PosterURL}
	scope := seriesScope(&record)
	evidence, err := libraryInfo(record.ConnectionID, record.ArrGeneration, "tvdb:"+strconv.FormatInt(record.TVDBID, 10), series.ID, series.TitleSlug, scope, &info, catalog)
	if err == nil {
		err = videoProgress(evidence, record.State, record.Problem, series.ID, record.CreatedAt, &record, &info, catalog)
	}
	info.Watch = catalog.watches[record.ID]
	return seriesRecord{record, info}, err
}
func musicRead(record store.MusicRequest, access groups.SourceAccess) (musicRecord, error) {
	var artist Artist
	var album Album
	if err := json.Unmarshal(record.Artist, &artist); err != nil {
		return musicRecord{}, err
	}
	if err := json.Unmarshal(record.Album, &album); err != nil {
		return musicRecord{}, err
	}
	artist.PosterURL = access.Poster(artist.PosterURL)
	album.filterArt(access)
	var err error
	if artist.ForeignArtistID != "" || string(record.Artist) != "null" {
		record.Artist, err = json.Marshal(artist)
	}
	if err != nil {
		return musicRecord{}, err
	}
	if album.ForeignAlbumID != "" || string(record.Album) != "null" {
		record.Album, err = json.Marshal(album)
	}
	if err != nil {
		return musicRecord{}, err
	}
	info := requestInfo{Kind: "artist", Title: artist.ArtistName, PosterURL: artist.PosterURL, ArrURL: artist.ArrURL}
	if record.ReleaseGroupID != "" {
		info.Kind, info.Title, info.PosterURL, info.ArrURL = "release", album.Title, album.PosterURL, album.ArrURL
	}
	return musicRecord{record, info}, nil
}

func libraryInfo(connectionID string, generation int64, identity string, arrID int64, slug string, scope *store.SeriesProgress, info *requestInfo, catalog *requestCatalog) (videoEvidence, error) {
	var evidence videoEvidence
	if catalog.err != nil {
		return evidence, catalog.err
	}
	c, ok := catalog.connections[connectionID]
	if !ok {
		return evidence, nil
	}
	kind := "radarr"
	if info.Kind == "series" {
		kind = "sonarr"
	}
	if c.Kind != kind || c.ArrGeneration != generation {
		return evidence, nil
	}
	item := catalog.videos[c.ID][identity]
	if item == nil {
		return evidence, nil
	}
	if item.DecodeErr != nil {
		return evidence, item.DecodeErr
	}
	evidence.source = c
	evidence.events = item.Events
	title := item.Title
	if title != nil {
		arrID = title.ID
		switch {
		case title.Removed:
			info.ArrStatus = "removed"
		case len(title.Files) > 0:
			info.ArrStatus = "imported"
		default:
			info.ArrStatus = "missing"
		}
	}
	if arrID > 0 && slug != "" && info.ArrStatus != "removed" {
		info.ArrURL = musicLink(c, info.Kind, slug)
	}
	if title == nil {
		catalogAgreement(c, store.ArrTitle{ExternalID: identity}, scope, info, catalog)
		return evidence, nil
	}
	evidence.title = title
	if len(catalog.servers) == 0 && len(catalog.fileServers) == 0 {
		return evidence, nil
	}
	observations := item.Observations
	for i := range observations {
		observation := &observations[i]
		if observation.Title.ExternalID != identity {
			continue
		}
		server, ok := catalog.observationServer(observation)
		if !ok {
			continue
		}
		evidence.observations = append(evidence.observations, observation)
		if server.FileRefreshServer() && (title.Removed || len(observation.Expected) == 0) {
			continue
		}
		if len(observation.Expected) > 0 && !slices.ContainsFunc(observation.Expected, func(file store.ArrFile) bool { return slices.Contains(title.Files, file) }) {
			continue
		}
		view := *observation
		if scope != nil && len(view.Expected) > 0 {
			view.Expected = scopedFiles(view.Expected, scope)
			if len(view.Expected) == 0 {
				continue
			}
		}
		state := connections.DisplayState(server, view)
		if server.FileRefreshServer() && state == "unknown" {
			continue
		}
		info.MediaServers = append(info.MediaServers, requestServer{ConnectionID: server.ID, Name: server.Name, Kind: server.Kind, URL: publicURL(server.URL), Status: requestServerStatus(state), LibraryID: observation.LibraryID, receipt: observation})
	}
	catalogAgreement(c, *title, scope, info, catalog)
	return evidence, nil
}

func (s *Service) titleStatus(w http.ResponseWriter, r *http.Request) {
	connectionID := r.URL.Query().Get("connectionId")
	identity := r.URL.Query().Get("identity")
	provider, id, valid := strings.Cut(identity, ":")
	number, parseErr := strconv.ParseInt(id, 10, 64)
	var catalog *requestCatalog
	var c store.Connection
	var refreshOnly bool
	err := s.db.ReadRequests(r.Context(), func(snapshot *store.RequestSnapshot) error {
		catalog = s.catalogFor(snapshot, groups.Requests)
		c = catalog.connections[connectionID]
		if c.ID == "" && catalog.runtime.Allows(groups.Refreshes, connectionID) {
			for _, source := range snapshot.Connections {
				if source.ID == connectionID {
					c = source
					refreshOnly = true
					catalog = &requestCatalog{runtime: snapshot.Runtime, connections: map[string]store.Connection{connectionID: c}}
					break
				}
			}
		}
		if c.ID == "" || !valid || parseErr != nil || number <= 0 {
			return nil
		}
		return catalog.loadVideos(r.Context(), snapshot, []videoLookup{{source: c.ID, generation: c.ArrGeneration, identity: identity}})
	})
	if err != nil {
		respondRequest(w, nil, err)
		return
	}
	if c.ID == "" {
		fail(w, 404, errors.New("arr connection unavailable"))
		return
	}
	kind := "movie"
	if c.Kind == "sonarr" {
		kind = "series"
	}
	if !valid || parseErr != nil || number <= 0 || (c.Kind != "radarr" && c.Kind != "sonarr") || (c.Kind == "radarr" && provider != "tmdb") || (c.Kind == "sonarr" && provider != "tvdb") {
		fail(w, 400, errors.New("choose a movie or series identity for this arr"))
		return
	}
	info := requestInfo{Kind: kind}
	evidence, err := libraryInfo(c.ID, c.ArrGeneration, identity, 0, r.URL.Query().Get("slug"), nil, &info, catalog)
	if refreshOnly && evidence.title != nil {
		info.Title = evidence.title.Name
	}
	if err == nil {
		s.videoLinks(r.Context(), identity, &info, catalog)
		for _, entry := range catalog.servers {
			server := entry.connection
			if slices.ContainsFunc(info.MediaServers, func(evidence requestServer) bool { return evidence.ConnectionID == server.ID }) {
				continue
			}
			if !slices.ContainsFunc(server.Libraries, func(library store.Library) bool {
				return slices.Contains(server.SelectedLibraries, library.ID) && (library.Type == "" || library.Type == "mixed" || (kind == "movie" && (library.Type == "movie" || library.Type == "movies")) || (kind == "series" && (library.Type == "show" || library.Type == "series")))
			}) {
				continue
			}
			info.MediaServers = append(info.MediaServers, requestServer{ConnectionID: server.ID, Name: server.Name, Kind: server.Kind, Status: "unknown", Reason: "No identity-associated library observation"})
		}
	}
	respondRequest(w, info, err)
}

func respondRequest(w http.ResponseWriter, value any, err error) {
	if err != nil {
		fail(w, 500, errors.New("saved request metadata unavailable"))
		return
	}
	respond(w, 200, value)
}

func requestFilter(values []string) (store.RequestFilter, bool) {
	if len(values) != 1 {
		return store.RequestFilter{}, len(values) == 0
	}
	provider, id, _ := strings.Cut(values[0], ":")
	if provider == "artist" {
		return store.RequestFilter{ArtistMbid: id}, mbidPattern.MatchString(id)
	}
	number, err := strconv.ParseInt(id, 10, 64)
	valid := err == nil && number > 0 && strconv.FormatInt(number, 10) == id && (provider == "tmdb" || provider == "tvdb")
	return store.RequestFilter{ID: number, Series: provider == "tvdb"}, valid
}

func (s *Service) list(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	owner := auth.CurrentUserID(ctx)
	query, err := url.ParseQuery(r.URL.RawQuery)
	filter, valid := requestFilter(query["identity"])
	if err != nil || !valid {
		fail(w, 400, errors.New("choose one movie, series or artist identity"))
		return
	}
	rows, catalog, err := s.savedRequests(ctx, owner, filter)
	if err != nil {
		fail(w, 500, errors.New("saved request metadata unavailable"))
		return
	}
	result := make([]any, 0, len(rows))
	for _, row := range rows {
		var value any
		switch {
		case row.DecodeErr != nil:
			err = row.DecodeErr
		case row.Movie != nil:
			value, err = movieRead(*row.Movie, catalog)
		case row.Series != nil:
			value, err = seriesRead(*row.Series, catalog)
		default:
			value, err = s.savedMusicRead(*row.Music, catalog)
		}
		if err != nil {
			s.log.Error().Err(err).Str("requestId", row.ID).Msg("Saved request skipped")
			continue
		}
		result = append(result, value)
	}
	respond(w, 200, result)
}

func (s *Service) savedMusicRead(record store.MusicRequest, catalog *requestCatalog) (musicRecord, error) {
	var artist Artist
	var album Album
	if err := json.Unmarshal(record.Artist, &artist); err != nil {
		return musicRecord{}, err
	}
	if err := json.Unmarshal(record.Album, &album); err != nil {
		return musicRecord{}, err
	}
	artist.ArrURL, album.ArrURL, album.Artist.ArrURL = "", "", ""
	artist.LibraryStatus, album.LibraryStatus, album.Artist.LibraryStatus = nil, nil, nil
	if catalog.err != nil {
		return musicRecord{}, catalog.err
	}
	var err error
	c, ok := catalog.connections[record.ConnectionID]
	if ok && c.Kind == "lidarr" && c.ArrGeneration == record.ArrGeneration {
		if artist.ID > 0 && artist.ForeignArtistID == record.ArtistMbid {
			artist.ArrURL = musicLink(c, "artist", record.ArtistMbid)
		}
		if album.ID > 0 && record.ReleaseGroupID != "" && album.ForeignAlbumID == record.ReleaseGroupID {
			album.ArrURL = musicLink(c, "album", record.ReleaseGroupID)
		}
	}
	if artist.ForeignArtistID != "" {
		record.Artist, err = json.Marshal(artist)
		if err != nil {
			return musicRecord{}, err
		}
	}
	if album.ForeignAlbumID != "" {
		record.Album, err = json.Marshal(album)
		if err != nil {
			return musicRecord{}, err
		}
	}
	return musicRead(record, catalog.runtime.OutsideSources())
}

func catalogAgreement(source store.Connection, title store.ArrTitle, scope *store.SeriesProgress, info *requestInfo, catalog *requestCatalog) {
	files := scopedFiles(title.Files, scope)
	for _, entry := range catalog.servers {
		server := entry.connection
		identity := store.CatalogIdentity{ExternalID: title.ExternalID, Series: info.Kind == "series"}
		snapshot := entry.catalog.LibraryCompare
		if snapshot == nil || snapshot.ServerRevision != server.Revision {
			continue
		}
		generation, ok := snapshot.Sources[source.ID]
		wantedFiles := files
		if title.Removed || !ok || generation != source.ArrGeneration || !snapshot.Answered(source.ID, "") {
			wantedFiles = nil
		}
		agreeing := map[string]evidence.Result{}
		var matches map[store.ArrFile]string
		if entry.hasCurrentCatalog(source, "", catalog.now) && slices.ContainsFunc(info.MediaServers, func(row requestServer) bool {
			return row.ConnectionID == server.ID && row.Status == "unknown"
		}) {
			matches = make(map[store.ArrFile]string)
		}
		for _, wanted := range wantedFiles {
			key, eligible := entry.mappedFile(wanted, entry.connection.Libraries)
			if _, saved := entry.catalog.Sizes[key]; !eligible || !saved && !snapshot.Answered("", key.LibraryID) {
				continue
			}
			previous, visited := agreeing[key.LibraryID]
			if !visited {
				previous = evidence.Match
			}
			result := entry.catalogResult(key, wanted)
			if matches != nil && result == evidence.Match {
				matches[wanted] = key.LibraryID
			}
			agreeing[key.LibraryID] = previous.Combine(result)
		}
		if len(matches) > 0 {
			for i := range info.MediaServers {
				row := &info.MediaServers[i]
				if row.ConnectionID == server.ID && row.Status == "unknown" && row.receipt != nil &&
					snapshot.CompletedAt.After(row.receipt.FinishedAt) && row.filesMatch(matches, scope) {
					row.Status = requestServerMatched
				}
			}
		}
		statuses := map[string]requestServerStatus{}
		for library, agrees := range agreeing {
			switch agrees {
			case evidence.Unknown:
				statuses[library] = "unknown"
			case evidence.Match:
				statuses[library] = requestServerMatched
			}
		}
		identityLibraries := entry.catalog.Libraries[identity]
		for _, library := range identityLibraries {
			if slices.Contains(server.SelectedLibraries, library) && statuses[library] == "" {
				statuses[library] = requestServerPresent
				if !snapshot.Answered("", library) {
					statuses[library] = "unknown"
				}
			}
		}
		libraries := slices.Sorted(maps.Keys(statuses))
		for _, library := range libraries {
			identityMatched := slices.Contains(identityLibraries, library) && snapshot.Answered("", library)
			if i := slices.IndexFunc(info.MediaServers, func(evidence requestServer) bool {
				return evidence.ConnectionID == server.ID && (evidence.LibraryID == "" || evidence.LibraryID == library)
			}); i >= 0 {
				if info.MediaServers[i].Status != "deleted" {
					info.MediaServers[i].InLibrary = info.MediaServers[i].InLibrary || identityMatched
				}
				continue
			}
			info.MediaServers = append(info.MediaServers, requestServer{ConnectionID: server.ID, Name: server.Name, Kind: server.Kind, URL: publicURL(server.URL), Status: statuses[library], InLibrary: identityMatched, LibraryID: library})
		}
	}
}

func (row requestServer) filesMatch(matches map[store.ArrFile]string, scope *store.SeriesProgress) bool {
	files := scopedFiles(row.receipt.Expected, scope)
	for _, file := range files {
		if library := matches[file]; library == "" || row.LibraryID != "" && row.LibraryID != library {
			return false
		}
	}
	return len(files) > 0
}

func (entry *requestCatalogServer) mappedFile(file store.ArrFile, libraries []store.Library) (store.CatalogPath, bool) {
	mapped, eligible := connections.EligiblePath(entry.connection, file.Path)
	if !eligible {
		return store.CatalogPath{}, false
	}
	server := entry.connection
	server.Libraries = libraries
	library := connections.VideoLibrary(server, mapped)
	return store.CatalogPath{LibraryID: library, Path: mapped}, library != ""
}

func (s *Service) savedRequests(ctx context.Context, owner string, filter store.RequestFilter) ([]store.SavedRequest, *requestCatalog, error) {
	var rows []store.SavedRequest
	var catalog *requestCatalog
	err := s.db.ReadRequests(ctx, func(snapshot *store.RequestSnapshot) error {
		var err error
		rows, err = snapshot.SavedRequests(ctx, owner, filter)
		if err != nil {
			return err
		}
		catalog = s.catalogFor(snapshot, groups.Requests)
		return s.prepareSaved(ctx, snapshot, catalog, rows, owner, filter)
	})
	return rows, catalog, err
}

func (s *Service) prepareSaved(ctx context.Context, snapshot *store.RequestSnapshot, catalog *requestCatalog, rows []store.SavedRequest, owner string, filter store.RequestFilter) error {
	var err error
	if catalog.runtime.Option(groups.Playback, groups.Recording) {
		catalog.watches, err = snapshot.OwnerRequestWatches(ctx, owner, filter)
		if err != nil {
			s.log.Error().Err(err).Msg("Request watched progress unavailable")
		}
	}
	return catalog.loadVideos(ctx, snapshot, savedVideos(rows))
}
