// SPDX-License-Identifier: GPL-2.0-or-later

package requests

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/curatebrr/curatebrr/internal/auth"
	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
)

type musicStatistics struct {
	AlbumCount      int `json:"albumCount"`
	TotalTrackCount int `json:"totalTrackCount"`
}

// Artist holds Lidarr artist metadata and any request library evidence.
type Artist struct {
	Tags              []int64             `json:"tags,omitempty"`
	PosterURL         string              `json:"posterUrl,omitempty"`
	ID                int64               `json:"id"`
	ForeignArtistID   string              `json:"foreignArtistId"`
	AddOptions        json.RawMessage     `json:"addOptions,omitempty"`
	ArtistName        string              `json:"artistName"`
	Monitored         bool                `json:"monitored"`
	MonitorNewItems   string              `json:"monitorNewItems"`
	QualityProfileID  int                 `json:"qualityProfileId"`
	MetadataProfileID int                 `json:"metadataProfileId"`
	RootFolderPath    string              `json:"rootFolderPath"`
	Path              string              `json:"path"`
	Statistics        musicStatistics     `json:"statistics"`
	ArrURL            string              `json:"arrUrl,omitempty"`
	LibraryStatus     *MusicLibraryStatus `json:"libraryStatus,omitempty"`
}
type albumRelease struct {
	ForeignReleaseID string `json:"foreignReleaseId"`
	Status           string `json:"status"`
	TrackCount       int    `json:"trackCount"`
	Monitored        bool   `json:"monitored"`
}

// Album holds Lidarr release-group metadata, releases and any request library evidence.
type Album struct {
	PosterURL      string              `json:"posterUrl,omitempty"`
	ID             int64               `json:"id"`
	ArtistID       int64               `json:"artistId"`
	ForeignAlbumID string              `json:"foreignAlbumId"`
	Title          string              `json:"title"`
	AlbumType      string              `json:"albumType"`
	SecondaryTypes []string            `json:"secondaryTypes"`
	ReleaseDate    string              `json:"releaseDate"`
	Year           int                 `json:"year"`
	Monitored      bool                `json:"monitored"`
	Artist         Artist              `json:"artist"`
	Releases       []albumRelease      `json:"releases"`
	Statistics     musicStatistics     `json:"statistics"`
	Source         string              `json:"source"`
	ArrURL         string              `json:"arrUrl,omitempty"`
	LibraryStatus  *MusicLibraryStatus `json:"libraryStatus,omitempty"`
}
type musicRoot struct {
	ID       int    `json:"id"`
	Path     string `json:"path"`
	Quality  int    `json:"defaultQualityProfileId"`
	Metadata int    `json:"defaultMetadataProfileId"`
}

func musicLink(c store.Connection, kind, id string) string {
	u, err := url.Parse(c.URL)
	if err != nil {
		return ""
	}
	u.User = nil
	u.RawQuery = ""
	u.Fragment = ""
	u.RawFragment = ""
	u.ForceQuery = false
	return u.JoinPath(kind, id).String()
}
func (s *Service) musicOptions(w http.ResponseWriter, r *http.Request, c store.Connection, key string) {
	profiles := []struct {
		ID   int    `json:"id"`
		Name string `json:"name"`
	}{}
	roots := []musicRoot{}
	if err := s.readArr(r.Context(), c, key, "/api/v1/qualityprofile", nil, &profiles); err != nil {
		fail(w, 502, err)
		return
	}
	if err := s.readArr(r.Context(), c, key, "/api/v1/rootfolder", nil, &roots); err != nil {
		fail(w, 502, err)
		return
	}
	defaults, err := s.defaults(r.Context(), c)
	if err != nil {
		fail(w, 500, errors.New("saved defaults unavailable"))
		return
	}
	respond(w, 200, map[string]any{"qualityProfiles": profiles, "rootFolders": roots, "defaults": defaults})
}
func (s *Service) lookupArtists(ctx context.Context, c store.Connection, key, term string) ([]Artist, error) {
	artists := []Artist{}
	err := s.readArr(ctx, c, key, "/api/v1/artist/lookup", url.Values{"term": {term}}, &artists)
	if err == nil && artists == nil {
		err = errors.New("invalid Lidarr artist lookup response")
	}
	return artists, err
}
func (s *Service) lookupAlbums(ctx context.Context, c store.Connection, key, term string) ([]Album, error) {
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
func (s *Service) resolveRelease(ctx context.Context, c store.Connection, key, id string) (Album, error) {
	// Lidarr SkyHookProxy.SearchForNewAlbum accepts lidarr:<release-group MBID>.
	albums, err := s.lookupAlbums(ctx, c, key, "lidarr:"+id)
	if err != nil {
		return Album{}, err
	}
	for _, album := range albums {
		if strings.EqualFold(album.ForeignAlbumID, id) {
			return album, nil
		}
	}
	if len(albums) > 0 {
		return Album{}, errors.New("lidarr returned a different release identity")
	}
	return s.mbRelease(ctx, "release-group", id)
}

type musicSearchFallback struct {
	Available bool   `json:"available"`
	Problem   string `json:"problem,omitempty"`
}

func (s *Service) searchMusic(w http.ResponseWriter, r *http.Request, c store.Connection, key, term string) {
	artists, albums := []Artist{}, []Album{}
	var fallback *musicSearchFallback
	kind, id, direct, err := musicIdentity(term, "")
	if err != nil {
		fail(w, 400, err)
		return
	}
	switch {
	case direct && (kind == "artist" || kind == ""):
		artists, err = s.lookupArtists(r.Context(), c, key, "lidarr:"+id)
		if kind == "" && err == nil {
			artists = slices.DeleteFunc(artists, func(artist Artist) bool {
				return !strings.EqualFold(artist.ForeignArtistID, id)
			})
			if len(artists) == 0 {
				var album Album
				album, err = s.resolveRelease(r.Context(), c, key, id)
				if err == nil {
					albums = append(albums, album)
				}
			}
		}
	case direct:
		var album Album
		if kind == "release" {
			album, err = s.mbRelease(r.Context(), kind, id)
		} else {
			album, err = s.resolveRelease(r.Context(), c, key, id)
		}
		if err == nil {
			albums = append(albums, album)
		}
	default:
		artists, err = s.lookupArtists(r.Context(), c, key, term)
		if err == nil {
			albums, err = s.lookupAlbums(r.Context(), c, key, term)
		}
		if err == nil && len(albums) == 0 && s.sources(r.Context()).Enabled(groups.MusicBrainz) {
			found, fallbackErr := s.mbSearch(r.Context(), term)
			fallback = &musicSearchFallback{Available: fallbackErr == nil}
			if fallbackErr != nil {
				fallback.Problem = fallbackErr.Error()
			} else {
				albums = found
			}
		}
	}
	if err != nil {
		fail(w, 502, err)
		return
	}
	reader := musicStatusReader{Service: s}
	for i := range artists {
		coverage, err := s.artistCoverage(r.Context(), c, key, artists[i])
		status := reader.musicStatus(r.Context(), artists[i].ForeignArtistID, artists[i].ArtistName, "", "", coverage)
		if err != nil {
			status.Status, status.CompletenessKnown, status.Problem = musicUnknown, false, err.Error()
		}
		artists[i].LibraryStatus = &status
		if artists[i].ID > 0 {
			artists[i].ArrURL = musicLink(c, "artist", artists[i].ForeignArtistID)
		}
	}
	for i := range albums {
		album := &albums[i]
		status := reader.musicStatus(r.Context(), album.Artist.ForeignArtistID, album.Artist.ArtistName, album.ForeignAlbumID, album.Title, releaseCoverage(*album))
		album.LibraryStatus = &status
		if album.ID > 0 {
			album.ArrURL = musicLink(c, "album", album.ForeignAlbumID)
		}
	}
	access := s.responseSources(r.Context(), w, false)
	for i := range artists {
		artists[i].PosterURL = access.Poster(artists[i].PosterURL)
	}
	for i := range albums {
		albums[i].filterArt(access)
	}
	respond(w, 200, struct {
		Artists     []Artist             `json:"artists"`
		Albums      []Album              `json:"albums"`
		MusicBrainz *musicSearchFallback `json:"musicbrainz,omitempty"`
	}{Artists: artists, Albums: albums, MusicBrainz: fallback})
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
func (s *Service) artistCoverage(ctx context.Context, c store.Connection, key string, artist Artist) (MusicCoverage, error) {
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
func (s *Service) musicRoot(ctx context.Context, c store.Connection, key, path string) (musicRoot, error) {
	var roots []musicRoot
	if err := s.readArr(ctx, c, key, "/api/v1/rootfolder", nil, &roots); err != nil {
		return musicRoot{}, err
	}
	for _, root := range roots {
		if root.Path == path {
			if root.Metadata <= 0 {
				return musicRoot{}, errors.New("lidarr root folder metadata profile is unavailable")
			}
			return root, nil
		}
	}
	return musicRoot{}, &upstreamError{status: 422, message: "selected Lidarr root folder is unavailable"}
}
func (s *Service) managedArtist(ctx context.Context, c store.Connection, key, id string) (Artist, json.RawMessage, error) {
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
func (input submission) musicID() (string, string, error) {
	field, defaultKind := input.ArtistMbid, "artist"
	if input.ReleaseGroupID != "" {
		field, defaultKind = input.ReleaseGroupID, "release-group"
	}
	kind, id, direct, err := musicIdentity(field, defaultKind)
	if err != nil || !direct || (defaultKind == "artist" && kind != "artist") || (defaultKind == "release-group" && kind == "artist") {
		return "", "", errors.New("choose a valid MusicBrainz artist or release-group ID")
	}
	return kind, id, nil
}

func (s *Service) submitMusic(w http.ResponseWriter, r *http.Request, input submission, unlock func()) {
	kind, id, err := input.musicID()
	if err != nil {
		fail(w, 400, err)
		return
	}
	c, key, ok := s.connection(w, r, input.ConnectionID)
	if !ok {
		return
	}
	if input.generation != nil && *input.generation != c.ArrGeneration {
		fail(w, 409, errors.New("connection changed. Review it again"))
		return
	}
	if c.Kind != "lidarr" {
		fail(w, 400, errors.New("choose a Lidarr connection for music"))
		return
	}
	if kind == "release" {
		album, resolveErr := s.mbRelease(r.Context(), kind, id)
		if resolveErr != nil {
			fail(w, 502, resolveErr)
			return
		}
		id = album.ForeignAlbumID
	}
	if input.ArtistMbid != "" {
		input.ArtistMbid = id
	} else {
		input.ReleaseGroupID = id
	}
	if input.generation == nil {
		defaults, err := s.defaults(r.Context(), c)
		if err != nil {
			fail(w, 500, errors.New("saved defaults unavailable"))
			return
		}
		if input.QualityProfileID == 0 {
			input.QualityProfileID = defaults.QualityProfileID
		}
		if input.RootFolderPath == "" {
			input.RootFolderPath = defaults.RootFolderPath
		}
	}
	record, err := s.db.BeginMusicRequest(r.Context(), store.MusicRequest{OwnerID: auth.CurrentUserID(r.Context()), ConnectionID: c.ID, ArrGeneration: c.ArrGeneration, ArtistMbid: input.ArtistMbid, ReleaseGroupID: input.ReleaseGroupID, QualityProfileID: input.QualityProfileID, RootFolderPath: input.RootFolderPath})
	if err != nil {
		fail(w, 500, errors.New("could not retain music request"))
		return
	}
	var status int
	record.QualityProfileID, record.RootFolderPath = input.QualityProfileID, input.RootFolderPath
	switch {
	case record.State == "waiting":
		if len(input.Tags) > 0 {
			record.PendingTags, err = mergeTags(record.PendingTags, input.Tags)
			if err != nil {
				fail(w, 409, errMusicTagsChanged)
				return
			}
			record, err = s.db.SaveMusicRequest(r.Context(), record)
			if err != nil {
				fail(w, 500, errors.New("could not retain pending music tags"))
				return
			}
		}
		record, err = s.applyWaitingMusic(r.Context(), record)
		status = 200
		if record.State == "waiting" {
			status = 202
		}
	case input.ReleaseGroupID != "":
		record, status, err = s.fulfillRelease(r.Context(), c, key, record, input.tagIDs)
	default:
		record, status, err = s.fulfillArtist(r.Context(), c, key, record, input.tagIDs)
	}
	if err != nil {
		if record.State == "accepted" && errors.Is(err, errTagUpdate) {
			fail(w, failureStatus(err), err)
			return
		}
		if musicTargetChanged(err) {
			record.State, record.Action = "failed", ""
		} else if record.State != "waiting" {
			record.State = "failed"
		}
		record.Problem, status = err.Error(), failureStatus(err)
		if errors.Is(err, errMusicTagsChanged) {
			status = http.StatusConflict
		}
	} else if record.State != "waiting" {
		record.State, record.Action, record.Problem = "accepted", "", ""
	}
	if err == nil || record.State != "waiting" {
		record.PendingTags = nil
	}
	record, err = s.db.SaveMusicRequest(context.WithoutCancel(r.Context()), record)
	if err != nil {
		fail(w, 500, errors.New("could not retain Lidarr result"))
		return
	}
	unlock()
	if record.State == "waiting" {
		s.wakeMusic()
	}
	s.respondMusic(w, r, status, record, nil)
}
func (s *Service) newArtist(ctx context.Context, c store.Connection, key string, record *store.MusicRequest, artist Artist, releaseOnly bool, tags []int64) (map[string]any, error) {
	if record.RootFolderPath == "" {
		return nil, &upstreamError{status: 422, message: "choose a quality profile and root folder"}
	}
	root, err := s.musicRoot(ctx, c, key, record.RootFolderPath)
	if err != nil {
		return nil, err
	}
	if record.QualityProfileID <= 0 {
		record.QualityProfileID = root.Quality
	}
	if record.QualityProfileID <= 0 {
		return nil, &upstreamError{status: 422, message: "choose a quality profile"}
	}
	newItems, monitor := "all", "all"
	if releaseOnly {
		newItems, monitor = "none", "existing"
	}
	options := map[string]any{"monitor": monitor, "searchForMissingAlbums": false}
	body := map[string]any{"foreignArtistId": artist.ForeignArtistID, "artistName": artist.ArtistName, "qualityProfileId": record.QualityProfileID, "metadataProfileId": root.Metadata, "rootFolderPath": root.Path, "monitored": true, "monitorNewItems": newItems, "addOptions": options}
	if len(tags) > 0 {
		body["tags"] = tags
	}
	return body, nil
}
func (s *Service) fulfillArtist(ctx context.Context, c store.Connection, key string, record store.MusicRequest, tags []int64) (store.MusicRequest, int, error) {
	op := s.direct(c, key)
	expectedArtistID, err := waitingMusicArtistID(record)
	if err != nil {
		return record, 0, err
	}
	if err := forgetMusicManagement(&record); err != nil {
		return record, 0, err
	}
	artist, raw, err := s.managedArtist(ctx, c, key, record.ArtistMbid)
	if err != nil {
		return record, 0, err
	}
	if expectedArtistID > 0 && artist.ID != expectedArtistID {
		return record, 0, errMusicArtistChanged
	}
	if artist.ID > 0 {
		record.Artist = raw
		record.QualityProfileID, record.RootFolderPath = artist.QualityProfileID, artist.RootFolderPath
		if artist.addPending() {
			if err := op.appendTags(ctx, artist.ID, artist.Tags, tags); err != nil {
				return record, 0, err
			}
			return waitForMusicArtist(record), 202, nil
		}
		var albums []Album
		if err := s.readArr(ctx, c, key, "/api/v1/album", url.Values{"artistId": {strconv.FormatInt(artist.ID, 10)}}, &albums); err != nil {
			return record, 0, err
		}
		if albums == nil {
			return record, 0, errors.New("invalid Lidarr album response")
		}
		profile, err := s.musicMetadataProfile(ctx, c, key, artist.MetadataProfileID)
		if err != nil {
			return record, 0, err
		}
		revision, _ := ctx.Value(requestRevision{}).(int64)
		resuming := revision > 0 && record.Action == "search"
		ids := make([]int64, 0, len(albums))
		allMonitored := true
		for _, album := range albums {
			if !profile.allowsAlbum(album) {
				continue
			}
			if !resuming || !album.Monitored {
				ids = append(ids, album.ID)
			}
			allMonitored = allMonitored && album.Monitored
		}
		if record.State == "accepted" && record.Problem == "" && artist.Monitored && artist.MonitorNewItems == "all" && allMonitored {
			return record, 200, op.appendTags(ctx, artist.ID, artist.Tags, tags)
		}
		var resource map[string]any
		if err := json.Unmarshal(raw, &resource); err != nil {
			return record, 0, err
		}
		resource["monitored"], resource["monitorNewItems"] = true, "all"
		missing := missingTags(artist.Tags, tags)
		if len(missing) > 0 {
			resource["tags"] = append(artist.Tags, missing...)
		}
		record, err = s.saveMusicAction(ctx, record, "search")
		if err != nil {
			return record, 0, err
		}
		if !resuming || !artist.Monitored || artist.MonitorNewItems != "all" || len(missing) > 0 {
			var updated Artist
			if err := op.write(ctx, arrWrite{method: "PUT", endpoint: "/api/v1/artist/" + strconv.FormatInt(artist.ID, 10), body: resource, target: &updated}); err != nil {
				return record, 0, err
			}
		}
		if len(ids) > 0 {
			if err := op.write(ctx, arrWrite{method: "PUT", endpoint: "/api/v1/album/monitor", body: map[string]any{"albumIds": ids, "monitored": true}}); err != nil {
				return record, 0, err
			}
		}
		record.Artist, err = json.Marshal(resource)
		if err != nil {
			return record, 0, err
		}
		if err := op.write(ctx, arrWrite{method: "POST", endpoint: "/api/v1/command", body: map[string]any{"name": "MissingAlbumSearch", "artistId": artist.ID}}); err != nil {
			return record, 0, err
		}
		record.State = "accepted"
		return record, 200, nil
	}
	artists, err := s.lookupArtists(ctx, c, key, "lidarr:"+record.ArtistMbid)
	if err != nil {
		return record, 0, err
	}
	for _, candidate := range artists {
		if strings.EqualFold(candidate.ForeignArtistID, record.ArtistMbid) {
			artist = candidate
			break
		}
	}
	if artist.ForeignArtistID == "" {
		return record, 0, errors.New("lidarr lookup did not resolve this artist")
	}
	body, err := s.newArtist(ctx, c, key, &record, artist, false, tags)
	if err != nil {
		return record, 0, err
	}
	record, err = s.saveMusicAction(ctx, record, "add")
	if err != nil {
		return record, 0, err
	}
	var added json.RawMessage
	if err := op.write(ctx, arrWrite{method: "POST", endpoint: "/api/v1/artist", body: body, target: &added}); err != nil {
		return record, 0, err
	}
	if err := json.Unmarshal(added, &artist); err != nil || artist.ID <= 0 || !strings.EqualFold(artist.ForeignArtistID, record.ArtistMbid) {
		return record, 0, errors.New("invalid Lidarr artist add response; retry to reconcile")
	}
	record.Artist = added
	return waitForMusicArtist(record), 201, nil
}
func (s *Service) fulfillRelease(ctx context.Context, c store.Connection, key string, record store.MusicRequest, tags []int64) (store.MusicRequest, int, error) {
	op := s.direct(c, key)
	expectedArtistID, err := waitingMusicArtistID(record)
	if err != nil {
		return record, 0, err
	}
	if err := forgetMusicManagement(&record); err != nil {
		return record, 0, err
	}
	album, err := s.resolveRelease(ctx, c, key, record.ReleaseGroupID)
	if err != nil {
		return record, 0, err
	}
	if !mbidPattern.MatchString(album.Artist.ForeignArtistID) {
		return record, 0, errors.New("lidarr release has no artist identity")
	}
	record.ArtistMbid = album.Artist.ForeignArtistID
	// Lookup supplies identity and coverage metadata, not managed existence.
	record.Artist, err = json.Marshal(album.Artist.unverified())
	if err != nil {
		return record, 0, err
	}
	record.Album, err = json.Marshal(album.unverified())
	if err != nil {
		return record, 0, err
	}
	artist, raw, err := s.managedArtist(ctx, c, key, record.ArtistMbid)
	if err != nil {
		return record, 0, err
	}
	if expectedArtistID > 0 && artist.ID != expectedArtistID {
		return record, 0, errMusicArtistChanged
	}
	var artistBody map[string]any
	if artist.ID > 0 {
		record.Artist = raw
		if err := json.Unmarshal(raw, &artistBody); err != nil {
			return record, 0, err
		}
		record.QualityProfileID, record.RootFolderPath = artist.QualityProfileID, artist.RootFolderPath
		if artist.addPending() {
			if err := op.appendTags(ctx, artist.ID, artist.Tags, tags); err != nil {
				return record, 0, err
			}
			return waitForMusicArtist(record), 202, nil
		}
	} else {
		artistBody, err = s.newArtist(ctx, c, key, &record, album.Artist, true, tags)
		if err != nil {
			return record, 0, err
		}
		artist.MetadataProfileID = artistBody["metadataProfileId"].(int)
	}
	var managed []Album
	if err := s.readArr(ctx, c, key, "/api/v1/album", url.Values{"foreignAlbumId": {record.ReleaseGroupID}}, &managed); err != nil {
		return record, 0, err
	}
	if managed == nil {
		return record, 0, errors.New("invalid Lidarr album response")
	}
	var target Album
	for _, candidate := range managed {
		if candidate.ID > 0 && strings.EqualFold(candidate.ForeignAlbumID, record.ReleaseGroupID) {
			target = candidate
			break
		}
	}
	if target.ID == 0 && len(managed) > 0 {
		return record, 0, errors.New("lidarr returned a different release identity")
	}
	if target.ID > 0 {
		target.Source = album.Source
		record.Album, err = json.Marshal(target)
		if err != nil {
			return record, 0, err
		}
	}
	// Current existence is retained even if the profile refuses acquisition.
	if err := s.checkReleaseProfile(ctx, c, key, artist.MetadataProfileID, album); err != nil {
		return record, 0, err
	}
	if artist.ID > 0 {
		if err := op.appendTags(ctx, artist.ID, artist.Tags, tags); err != nil {
			return record, 0, err
		}
		if len(tags) > 0 {
			artistBody["tags"] = append(artist.Tags, missingTags(artist.Tags, tags)...)
		}
	}
	status := 200
	if target.ID == 0 {
		record, err = s.saveMusicAction(ctx, record, "add")
		if err != nil {
			return record, 0, err
		}
		body := map[string]any{"foreignAlbumId": record.ReleaseGroupID, "title": album.Title, "artist": artistBody, "monitored": false, "anyReleaseOk": true, "addOptions": map[string]any{"searchForNewAlbum": false}}
		if err := op.write(ctx, arrWrite{method: "POST", endpoint: "/api/v1/album", body: body, target: &target}); err != nil {
			return record, 0, err
		}
		if target.ID <= 0 || !strings.EqualFold(target.ForeignAlbumID, record.ReleaseGroupID) {
			return record, 0, errors.New("invalid Lidarr album add response; retry to reconcile")
		}
		target.Source = album.Source
		record.Album, err = json.Marshal(target)
		if err != nil {
			return record, 0, err
		}
		if target.Artist.ID > 0 && strings.EqualFold(target.Artist.ForeignArtistID, record.ArtistMbid) {
			record.Artist, err = json.Marshal(target.Artist)
			if err != nil {
				return record, 0, err
			}
		}
		status = 201
	}
	if artist.ID == 0 {
		_, currentRaw, readErr := s.managedArtist(ctx, c, key, record.ArtistMbid)
		if readErr != nil {
			return waitForMusicArtist(record), 0, readErr
		}
		record.Artist = currentRaw
		return waitForMusicArtist(record), status, nil
	}
	if status == 200 && record.State == "accepted" && target.Monitored && (record.Action != "search" || record.Problem == "") {
		return record, 200, nil
	}
	// Renew acceptance before any monitor/search side effect. The old accepted
	// receipt must not suppress a search after an interrupted re-request.
	record, err = s.saveMusicAction(ctx, record, "search")
	if err != nil {
		return record, 0, err
	}
	// Never invoke broad artist/album monitoring options for a release request.
	if !target.Monitored {
		if err := op.write(ctx, arrWrite{method: "PUT", endpoint: "/api/v1/album/monitor", body: map[string]any{"albumIds": []int64{target.ID}, "monitored": true}}); err != nil {
			return record, 0, err
		}
	}
	target.Monitored = true
	record.Album, err = json.Marshal(target)
	if err != nil {
		return record, 0, err
	}
	record, err = s.db.SaveMusicRequest(context.WithoutCancel(ctx), record)
	if err != nil {
		return record, 0, err
	}
	if err := op.write(ctx, arrWrite{method: "POST", endpoint: "/api/v1/command", body: map[string]any{"name": "AlbumSearch", "albumIds": []int64{target.ID}}}); err != nil {
		return record, 0, err
	}
	record.State = "accepted"
	return record, status, nil
}

// Saved management fields are historical. Only reads and successful mutations
// during this operation can establish current existence and native links.
func (artist Artist) unverified() Artist {
	artist.ID, artist.Monitored, artist.ArrURL = 0, false, ""
	return artist
}
func (album Album) unverified() Album {
	album.ID, album.ArtistID, album.Monitored, album.ArrURL = 0, 0, false, ""
	album.Artist = album.Artist.unverified()
	return album
}
func forgetMusicManagement(record *store.MusicRequest) error {
	var artist Artist
	if err := json.Unmarshal(record.Artist, &artist); err != nil {
		return err
	}
	data, err := json.Marshal(artist.unverified())
	if err != nil {
		return err
	}
	record.Artist = data
	var album Album
	if err := json.Unmarshal(record.Album, &album); err != nil {
		return err
	}
	data, err = json.Marshal(album.unverified())
	if err != nil {
		return err
	}
	record.Album = data
	return nil
}

type profileType struct {
	Type struct {
		Name string `json:"name"`
	} `json:"albumType"`
	Allowed bool `json:"allowed"`
}

type musicMetadataProfile struct {
	ID        int           `json:"id"`
	Name      string        `json:"name"`
	Primary   []profileType `json:"primaryAlbumTypes"`
	Secondary []profileType `json:"secondaryAlbumTypes"`
	Statuses  []struct {
		Status struct {
			Name string `json:"name"`
		} `json:"releaseStatus"`
		Allowed bool `json:"allowed"`
	} `json:"releaseStatuses"`
}

func (s *Service) musicMetadataProfile(ctx context.Context, c store.Connection, key string, id int) (musicMetadataProfile, error) {
	var profiles []musicMetadataProfile
	if err := s.readArr(ctx, c, key, "/api/v1/metadataprofile", nil, &profiles); err != nil {
		return musicMetadataProfile{}, err
	}
	for _, profile := range profiles {
		if profile.ID == id {
			return profile, nil
		}
	}
	return musicMetadataProfile{}, &upstreamError{status: 422, message: fmt.Sprintf("Lidarr metadata profile %d is unavailable", id)}
}

func profileAllowsType(types []profileType, name string) bool {
	return slices.ContainsFunc(types, func(item profileType) bool { return item.Allowed && strings.EqualFold(item.Type.Name, name) })
}

func (profile musicMetadataProfile) allowsType(album Album) bool {
	if !profileAllowsType(profile.Primary, album.AlbumType) {
		return false
	}
	if len(album.SecondaryTypes) == 0 {
		return profileAllowsType(profile.Secondary, "Studio")
	}
	return slices.ContainsFunc(album.SecondaryTypes, func(kind string) bool { return profileAllowsType(profile.Secondary, kind) })
}

// Match SkyHookProxy.FilterAlbums in Lidarr 0da14541927e22c7e5f6edc0dbe929ffdd8ad402:
// https://github.com/Lidarr/Lidarr/blob/0da14541927e22c7e5f6edc0dbe929ffdd8ad402/src/NzbDrone.Core/MetadataSource/SkyHook/SkyHookProxy.cs#L137-L147
func (profile musicMetadataProfile) allowsAlbum(album Album) bool {
	if !profile.allowsType(album) {
		return false
	}
	for _, release := range album.Releases {
		for _, status := range profile.Statuses {
			if status.Allowed && strings.EqualFold(status.Status.Name, release.Status) {
				return true
			}
		}
	}
	return false
}

func (s *Service) checkReleaseProfile(ctx context.Context, c store.Connection, key string, id int, album Album) error {
	profile, err := s.musicMetadataProfile(ctx, c, key, id)
	if err != nil {
		return err
	}
	if !profile.allowsType(album) {
		return &upstreamError{status: 422, message: fmt.Sprintf("metadata profile %q excludes release type %s", profile.Name, album.AlbumType)}
	}
	return nil
}

func (s *Service) respondMusic(w http.ResponseWriter, r *http.Request, status int, record store.MusicRequest, libraryErr error) {
	var artist Artist
	var album Album
	_ = json.Unmarshal(record.Artist, &artist)
	_ = json.Unmarshal(record.Album, &album)
	artist.ArrURL, album.ArrURL, album.Artist.ArrURL = "", "", ""
	coverage := MusicCoverage{}
	c, key, connectionErr := s.requestConnection(r.Context(), record.ConnectionID)
	current := connectionErr == nil && c.Kind == "lidarr" && c.ArrGeneration == record.ArrGeneration
	if current {
		if artist.ID > 0 {
			artist.ArrURL = musicLink(c, "artist", record.ArtistMbid)
		}
		if album.ID > 0 {
			album.ArrURL = musicLink(c, "album", record.ReleaseGroupID)
		}
		if record.ReleaseGroupID == "" && libraryErr == nil {
			coverage, libraryErr = s.artistCoverage(r.Context(), c, key, artist)
		}
	}
	if data, err := json.Marshal(artist); err == nil && artist.ForeignArtistID != "" {
		record.Artist = data
	}
	if data, err := json.Marshal(album); err == nil && album.ForeignAlbumID != "" {
		record.Album = data
	}
	if record.ReleaseGroupID != "" {
		coverage = releaseCoverage(album)
	}
	library := MusicLibraryStatus{Status: musicUnknown, Servers: []MusicServerStatus{}}
	if !errors.Is(connectionErr, store.ErrPaused) {
		reader := musicStatusReader{Service: s}
		library = reader.musicStatus(r.Context(), record.ArtistMbid, artist.ArtistName, record.ReleaseGroupID, album.Title, coverage)
	}
	if libraryErr != nil {
		library.Status, library.CompletenessKnown, library.Problem = musicUnknown, false, libraryErr.Error()
	}
	view, err := musicRead(record, s.responseSources(r.Context(), w, false))
	if err != nil {
		fail(w, 500, errors.New("saved music metadata unavailable"))
		return
	}
	respond(w, status, struct {
		musicRecord
		LibraryStatus MusicLibraryStatus `json:"libraryStatus"`
	}{view, library})
}
func (s *Service) getMusic(w http.ResponseWriter, r *http.Request) {
	record, err := s.db.MusicRequest(r.Context(), chi.URLParam(r, "id"), auth.CurrentUserID(r.Context()))
	if err != nil {
		fail(w, 404, errors.New("request not found"))
		return
	}
	if err := forgetMusicManagement(&record); err != nil {
		fail(w, 500, errors.New("invalid saved music metadata"))
		return
	}
	var artist Artist
	var album Album
	_ = json.Unmarshal(record.Artist, &artist)
	_ = json.Unmarshal(record.Album, &album)
	var libraryErr error
	c, key, connectionErr := s.requestConnection(r.Context(), record.ConnectionID)
	if connectionErr == nil && c.Kind == "lidarr" && c.ArrGeneration == record.ArrGeneration {
		current, _, readErr := s.managedArtist(r.Context(), c, key, record.ArtistMbid)
		libraryErr = readErr
		if current.ID > 0 {
			artist = current
		}
		if record.ReleaseGroupID != "" && libraryErr == nil {
			var albums []Album
			libraryErr = s.readArr(r.Context(), c, key, "/api/v1/album", url.Values{"foreignAlbumId": {record.ReleaseGroupID}}, &albums)
			for _, current := range albums {
				if current.ID > 0 && current.ForeignAlbumID == record.ReleaseGroupID {
					album = current
					break
				}
			}
		}
	}
	if data, marshalErr := json.Marshal(artist); marshalErr == nil && artist.ForeignArtistID != "" {
		record.Artist = data
	}
	if data, marshalErr := json.Marshal(album); marshalErr == nil && album.ForeignAlbumID != "" {
		record.Album = data
	}
	s.respondMusic(w, r, 200, record, libraryErr)
}

func (artist Artist) addPending() bool {
	return len(artist.AddOptions) > 0 && string(artist.AddOptions) != "null"
}

func waitForMusicArtist(record store.MusicRequest) store.MusicRequest {
	record.State, record.Problem = "waiting", "Waiting for Lidarr to finish adding the artist"
	return record
}

func (s *Service) saveMusicAction(ctx context.Context, record store.MusicRequest, action string) (store.MusicRequest, error) {
	if record.State != "waiting" {
		record.State = "requested"
	}
	record.Action = action
	return s.db.SaveMusicRequest(context.WithoutCancel(ctx), record)
}
