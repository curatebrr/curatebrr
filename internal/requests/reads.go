// SPDX-License-Identifier: GPL-2.0-or-later

package requests

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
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

func (s *Service) movieRead(ctx context.Context, record store.MovieRequest, catalog *requestCatalog) (movieRecord, error) {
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
	evidence, err := s.libraryInfo(ctx, record.ConnectionID, record.ArrGeneration, "tmdb:"+strconv.FormatInt(record.TMDBID, 10), movie.ID, movie.TitleSlug, nil, &info, catalog)
	if err == nil {
		err = s.videoProgress(ctx, evidence, record.State, record.Problem, movie.ID, record.CreatedAt, nil, &info, catalog)
	}
	watch := catalog.watches[record.ID]
	var watchErr error
	if !catalog.watchesLoaded && catalog.runtime.Option(groups.Playback, groups.Recording) {
		watch, watchErr = s.db.MovieRequestWatch(ctx, record.TMDBID)
	}
	if watchErr != nil {
		s.log.Error().Err(watchErr).Str("requestId", record.ID).Msg("Request watched progress unavailable")
	} else {
		info.Watch = watch
	}
	return movieRecord{record, info}, err
}
func (s *Service) seriesRead(ctx context.Context, record store.SeriesRequest, catalog *requestCatalog) (seriesRecord, error) {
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
	scope := &record.Progress
	if !record.AllSeasons && len(record.Seasons) == 0 {
		scope = nil
	}
	evidence, err := s.libraryInfo(ctx, record.ConnectionID, record.ArrGeneration, "tvdb:"+strconv.FormatInt(record.TVDBID, 10), series.ID, series.TitleSlug, scope, &info, catalog)
	if err == nil {
		err = s.videoProgress(ctx, evidence, record.State, record.Problem, series.ID, record.CreatedAt, &record, &info, catalog)
	}
	watch := catalog.watches[record.ID]
	var watchErr error
	if !catalog.watchesLoaded && catalog.runtime.Option(groups.Playback, groups.Recording) {
		watch, watchErr = s.db.SeriesRequestWatch(ctx, record.TVDBID, record.Seasons, record.Progress.Total)
	}
	if watchErr != nil {
		s.log.Error().Err(watchErr).Str("requestId", record.ID).Msg("Request watched progress unavailable")
	} else {
		info.Watch = watch
	}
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

func (s *Service) libraryInfo(ctx context.Context, connectionID string, generation int64, identity string, arrID int64, slug string, scope *store.SeriesProgress, info *requestInfo, catalog *requestCatalog) (videoEvidence, error) {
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
	if len(catalog.servers) == 0 {
		return s.titleEvidence(ctx, c, identity, arrID, slug, scope, info, catalog)
	}
	if catalog.compareTimes == nil {
		catalog.compareTimes, catalog.err = s.db.RequestCompareTimes(ctx)
		if catalog.err != nil {
			return evidence, catalog.err
		}
	}
	for {
		detail := *info
		evidence, err := s.titleEvidence(ctx, c, identity, arrID, slug, scope, &detail, catalog)
		if err != nil {
			return evidence, err
		}
		times, err := s.db.RequestCompareTimes(ctx)
		if err != nil {
			catalog.err = err
			return videoEvidence{}, err
		}
		if !catalog.comparisonsChanged(times) {
			*info = detail
			return evidence, nil
		}
	}
}

func (s *Service) titleEvidence(ctx context.Context, c store.Connection, identity string, arrID int64, slug string, scope *store.SeriesProgress, info *requestInfo, catalog *requestCatalog) (videoEvidence, error) {
	evidence := videoEvidence{source: c}
	title, err := s.db.RequestTitle(ctx, c, identity)
	if err != nil {
		return evidence, err
	}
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
		return evidence, s.catalogAgreement(ctx, c, store.ArrTitle{ExternalID: identity}, scope, info, catalog)
	}
	evidence.title = title
	if len(catalog.servers) == 0 && len(catalog.fileServers) == 0 {
		return evidence, nil
	}
	observations, err := s.db.RequestConfirmations(ctx, c, title.ID)
	if err != nil {
		return evidence, err
	}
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
	return evidence, s.catalogAgreement(ctx, c, *title, scope, info, catalog)
}

func (s *Service) titleStatus(w http.ResponseWriter, r *http.Request) {
	connectionID := r.URL.Query().Get("connectionId")
	catalog := s.newRequestCatalog(r.Context())
	if catalog.err != nil {
		respondRequest(w, nil, catalog.err)
		return
	}
	c, ok := catalog.connections[connectionID]
	refreshOnly := !ok && catalog.runtime.Allows(groups.Refreshes, connectionID)
	if refreshOnly {
		var err error
		c, err = s.db.Connection(r.Context(), connectionID)
		ok = err == nil
		catalog = &requestCatalog{runtime: catalog.runtime, connections: map[string]store.Connection{connectionID: c}}
	}
	if !ok {
		fail(w, 404, errors.New("arr connection unavailable"))
		return
	}
	identity := r.URL.Query().Get("identity")
	provider, id, valid := strings.Cut(identity, ":")
	number, err := strconv.ParseInt(id, 10, 64)
	kind := "movie"
	if c.Kind == "sonarr" {
		kind = "series"
	}
	if !valid || err != nil || number <= 0 || (c.Kind != "radarr" && c.Kind != "sonarr") || (c.Kind == "radarr" && provider != "tmdb") || (c.Kind == "sonarr" && provider != "tvdb") {
		fail(w, 400, errors.New("choose a movie or series identity for this arr"))
		return
	}
	info := requestInfo{Kind: kind}
	evidence, err := s.libraryInfo(r.Context(), c.ID, c.ArrGeneration, identity, 0, r.URL.Query().Get("slug"), nil, &info, catalog)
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

func (s *Service) list(w http.ResponseWriter, r *http.Request) {
	owner := auth.CurrentUserID(r.Context())
	refs, err := s.db.OwnerRequests(r.Context(), owner)
	if err != nil {
		fail(w, 500, errors.New("saved requests unavailable"))
		return
	}
	catalog := s.newRequestCatalog(r.Context())
	if catalog.err != nil {
		fail(w, 500, errors.New("saved request metadata unavailable"))
		return
	}
	catalog.watchesLoaded = true
	if catalog.runtime.Option(groups.Playback, groups.Recording) {
		catalog.watches, err = s.db.OwnerRequestWatches(r.Context(), owner)
	}
	if err != nil {
		s.log.Error().Err(err).Msg("Request watched progress unavailable")
	}
	result := make([]any, 0, len(refs))
	for _, ref := range refs {
		var value any
		switch ref.Kind {
		case "movie":
			var record store.MovieRequest
			record, err = s.db.MovieRequest(r.Context(), ref.ID, owner)
			if err == nil {
				value, err = s.movieRead(r.Context(), record, catalog)
			}
		case "series":
			var record store.SeriesRequest
			record, err = s.db.SeriesRequest(r.Context(), ref.ID, owner)
			if err == nil {
				value, err = s.seriesRead(r.Context(), record, catalog)
			}
		default:
			var record store.MusicRequest
			record, err = s.db.MusicRequest(r.Context(), ref.ID, owner)
			if err == nil {
				value, err = s.savedMusicRead(record, catalog)
			}
		}
		if err != nil {
			if catalog.err != nil {
				fail(w, 500, errors.New("saved request metadata unavailable"))
				return
			}
			s.log.Error().Err(err).Str("requestId", ref.ID).Str("kind", ref.Kind).Msg("Saved request skipped")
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

func (s *Service) catalogAgreement(ctx context.Context, source store.Connection, title store.ArrTitle, scope *store.SeriesProgress, info *requestInfo, catalog *requestCatalog) error {
	files := scopedFiles(title.Files, scope)
	for _, entry := range catalog.servers {
		server := entry.connection
		if catalog.compareTimes != nil && catalog.compareTimes[server.ID] == "" {
			entry.catalog = store.RequestCatalog{}
			continue
		}
		identity := store.CatalogIdentity{ExternalID: title.ExternalID, Series: info.Kind == "series"}
		if err := s.loadRequestCatalog(ctx, entry, files, identity); err != nil {
			catalog.err = err
			return err
		}
		snapshot := entry.catalog.LibraryCompare
		if snapshot == nil || snapshot.ServerRevision != server.Revision {
			continue
		}
		generation, ok := snapshot.Sources[source.ID]
		wantedFiles := files
		if title.Removed || !ok || generation != source.ArrGeneration {
			wantedFiles = nil
		}
		agreeing := map[string]evidence.Result{}
		var matches map[store.ArrFile]string
		if entry.hasCurrentCatalog(source, catalog.now) && slices.ContainsFunc(info.MediaServers, func(row requestServer) bool {
			return row.ConnectionID == server.ID && row.Status == "unknown"
		}) {
			matches = make(map[store.ArrFile]string)
		}
		for _, wanted := range wantedFiles {
			key, eligible := entry.mappedFile(wanted, entry.connection.Libraries)
			if !eligible {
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
		// Each season can have its own receipt, even in the same library.
		// Only a newer match for its own files can replace an Unknown result.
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
		identityLibraries := entry.catalog.Libraries
		for _, library := range identityLibraries {
			if slices.Contains(server.SelectedLibraries, library) && statuses[library] == "" {
				statuses[library] = requestServerPresent
			}
		}
		libraries := slices.Sorted(maps.Keys(statuses))
		for _, library := range libraries {
			identityMatched := slices.Contains(identityLibraries, library)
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
	return nil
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
