// SPDX-License-Identifier: GPL-2.0-or-later

package requests

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/curatebrr/curatebrr/internal/auth"
	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
)

type seasonStatistics struct {
	EpisodeFileCount *int `json:"episodeFileCount,omitempty"`
	EpisodeCount     *int `json:"episodeCount,omitempty"`
	TotalEpisodes    *int `json:"totalEpisodeCount,omitempty"`
}

// Season holds Sonarr monitoring state and any supplied episode availability counts.
type Season struct {
	Statistics *seasonStatistics `json:"statistics,omitempty"`
	Number     int               `json:"seasonNumber"`
	Monitored  bool              `json:"monitored"`
}

// Series holds Sonarr lookup or managed-series metadata retained with a request.
type Series struct {
	Tags             []int64  `json:"tags,omitempty"`
	PosterURL        string   `json:"posterUrl,omitempty"`
	ID               int64    `json:"id"`
	TVDBID           int64    `json:"tvdbId"`
	Title            string   `json:"title"`
	TitleSlug        string   `json:"titleSlug"`
	Year             int      `json:"year"`
	Overview         string   `json:"overview"`
	Type             string   `json:"seriesType"`
	Genres           []string `json:"genres"`
	Monitored        bool     `json:"monitored"`
	MonitorNewItems  string   `json:"monitorNewItems"`
	QualityProfileID int      `json:"qualityProfileId"`
	RootFolderPath   string   `json:"rootFolderPath"`
	Seasons          []Season `json:"seasons"`
}
type episode struct {
	AirDateUTC string         `json:"airDateUtc"`
	File       *store.ArrFile `json:"-"`
	ID         int64          `json:"id"`
	SeriesID   int64          `json:"seriesId"`
	Season     int            `json:"seasonNumber"`
	HasFile    bool           `json:"hasFile"`
	FileID     int64          `json:"episodeFileId"`
	Monitored  bool           `json:"monitored"`
}

func arrName(c store.Connection) string {
	if c.Kind == "lidarr" {
		return "Lidarr"
	}
	if c.Kind == "sonarr" {
		return "Sonarr"
	}
	return "Radarr"
}
func (s *Service) defaults(ctx context.Context, c store.Connection) (store.RequestDefaults, error) {
	if c.Kind == "lidarr" {
		return s.db.MusicDefaults(ctx, c.ID)
	}
	if c.Kind == "sonarr" {
		return s.db.SeriesDefaults(ctx, c.ID)
	}
	return s.db.MovieDefaults(ctx, c.ID)
}
func (s *Service) saveConnectionDefaults(ctx context.Context, c store.Connection, d store.RequestDefaults) error {
	if c.Kind == "lidarr" {
		return s.db.SaveMusicDefaults(ctx, c.ID, d)
	}
	if c.Kind == "sonarr" {
		return s.db.SaveSeriesDefaults(ctx, c.ID, d)
	}
	return s.db.SaveMovieDefaults(ctx, c.ID, d)
}
func (s *Service) searchSeries(w http.ResponseWriter, r *http.Request, c store.Connection, key, term string) {
	series := []Series{}
	if err := s.exchange(r.Context(), c, key, "GET", "/api/v3/series/lookup", url.Values{"term": {term}}, nil, &series); err != nil {
		fail(w, 502, err)
		return
	}
	managed := make(map[int64]Series)
	for _, hit := range series {
		if hit.ID > 0 {
			managed[hit.ID] = hit
		}
	}
	if len(managed) > 0 {
		var current []Series
		var err error
		if len(managed) == 1 {
			for id := range managed {
				var title Series
				err = s.exchange(r.Context(), c, key, "GET", "/api/v3/series/"+strconv.FormatInt(id, 10), nil, nil, &title)
				current = []Series{title}
			}
		} else {
			err = s.exchange(r.Context(), c, key, "GET", "/api/v3/series", nil, nil, &current)
		}
		if err != nil {
			s.log.Error().Err(err).Str("connectionId", c.ID).Msg("Series search enrichment failed")
			current = nil
		}
		for _, title := range current {
			managed[title.ID] = title
		}
		for i := range series {
			if title, ok := managed[series[i].ID]; ok && title.TVDBID == series[i].TVDBID {
				series[i].Seasons = title.Seasons
			}
		}
	}
	access := s.responseSources(r.Context(), w, false)
	for i := range series {
		series[i].PosterURL = access.Poster(series[i].PosterURL)
		series[i].Type = detectedSeriesType(series[i])
	}
	respond(w, 200, series)
}
func (s *Service) submitSeries(w http.ResponseWriter, r *http.Request, input submission) {
	if input.TMDBID != 0 || (input.AllSeasons && slices.ContainsFunc(input.Seasons, func(number int) bool { return number != 0 })) || (!input.AllSeasons && len(input.Seasons) == 0) {
		fail(w, 400, errors.New("choose seasons or All seasons for one TV series"))
		return
	}
	for _, number := range input.Seasons {
		if number < 0 {
			fail(w, 400, errors.New("invalid season selection"))
			return
		}
	}
	s.seriesWriteMu.Lock()
	defer s.seriesWriteMu.Unlock()
	c, key, ok := s.connection(w, r, input.ConnectionID)
	if !ok {
		return
	}
	if c.Kind != "sonarr" {
		fail(w, 400, errors.New("choose a Sonarr connection for TV"))
		return
	}
	if input.generation != nil && *input.generation != c.ArrGeneration {
		fail(w, 409, errors.New("connection changed. Review it again"))
		return
	}
	record, status, err := s.requestSeries(r.Context(), c, key, auth.CurrentUserID(r.Context()), input)
	if err != nil {
		fail(w, 500, errors.New("could not retain TV request"))
		return
	}
	value, readErr := seriesRead(record, s.submittedCatalog(r.Context(), record.OwnerID, store.SavedRequest{ID: record.ID, Series: &record}))
	if readErr != nil {
		s.log.Error().Err(readErr).Str("requestId", record.ID).Str("kind", "series").Msg("Saved request enrichment failed")
	}
	respond(w, status, value)
}

func (s *Service) requestSeries(ctx context.Context, c store.Connection, key, requester string, input submission) (store.SeriesRequest, int, error) {
	record, err := s.db.BeginSeriesRequest(ctx, store.SeriesRequest{OwnerID: requester, ConnectionID: c.ID, ArrGeneration: c.ArrGeneration, TVDBID: input.TVDBID, QualityProfileID: input.QualityProfileID, RootFolderPath: input.RootFolderPath})
	if err != nil {
		return record, 0, err
	}
	previous := record
	record.AllSeasons = input.AllSeasons
	record.Seasons = slices.Clone(input.Seasons)
	if record.Seasons == nil {
		record.Seasons = []int{}
	}
	slices.Sort(record.Seasons)
	record, status, upstreamErr := s.fulfillSeries(ctx, c, key, record, input, previous)
	if upstreamErr != nil {
		record.Series = previous.Series
		if previous.Accepted {
			record.Seasons, record.AllSeasons, record.Progress = previous.Seasons, previous.AllSeasons, previous.Progress
			record.QualityProfileID, record.RootFolderPath = previous.QualityProfileID, previous.RootFolderPath
		}
		record.State, record.Problem, status = "failed", upstreamErr.Error(), failureStatus(upstreamErr)
	} else {
		if previous.Accepted && previous.AllSeasons {
			record.AllSeasons = true
		}
		record.State, record.Problem, record.Accepted = "accepted", "", true
		if s.approval != nil {
			return record, status, nil
		}
	}
	record, err = s.db.SaveSeriesRequest(ctx, record)
	if err != nil {
		return record, 0, err
	}
	return record, status, nil
}

func (s *Service) fulfillSeries(ctx context.Context, c store.Connection, key string, record store.SeriesRequest, input submission, previous store.SeriesRequest) (store.SeriesRequest, int, error) {
	var retained []int
	if previous.Accepted {
		retained = previous.Seasons
	}
	if record.State == "accepted" {
		record.Action = ""
		record.ActionSeasons = nil
	}
	var resources []json.RawMessage
	if err := s.exchange(ctx, c, key, "GET", "/api/v3/series", url.Values{"tvdbId": {strconv.FormatInt(record.TVDBID, 10)}}, nil, &resources); err != nil {
		return record, 0, err
	}
	if resources == nil {
		return record, 0, errors.New("invalid Sonarr series response")
	}
	for _, raw := range resources {
		var series Series
		if err := json.Unmarshal(raw, &series); err != nil {
			return record, 0, errors.New("invalid Sonarr series response")
		}
		if series.TVDBID != record.TVDBID || series.ID <= 0 {
			continue
		}
		if previous.Accepted {
			var saved Series
			if err := json.Unmarshal(previous.Series, &saved); err != nil {
				return record, 0, err
			}
			if specialsArrived(previous, saved, series) && !slices.Contains(record.Seasons, 0) {
				record.Seasons = append(record.Seasons, 0)
			}
		}
		record.Series = raw
		record.QualityProfileID, record.RootFolderPath = series.QualityProfileID, series.RootFolderPath
		var err error
		record, err = s.monitorSeries(ctx, c, key, record, series, true, input.tagIDs)
		if err != nil {
			return record, 0, err
		}
		selected := record.Seasons
		record.Seasons = append(slices.Clone(record.Seasons), retained...)
		slices.Sort(record.Seasons)
		record.Seasons = slices.Compact(record.Seasons)
		if s.approval != nil && s.approval.Scope.Household && previous.Accepted {
			selected = slices.DeleteFunc(selected, func(n int) bool { return inScope(previous, n) })
		}
		return s.searchSeriesGaps(ctx, c, key, record, series.ID, selected)
	}
	if len(resources) > 0 {
		return record, 0, errors.New("sonarr returned a different series identity")
	}
	if input.attachOnly {
		return record, 0, errors.New("series is no longer managed. Review the destination again")
	}
	series, err := s.lookupSeries(ctx, c, key, record.TVDBID)
	if err != nil {
		return record, 0, err
	}
	if input.SeriesType != nil {
		series.Type = *input.SeriesType
	}
	if input.QualityProfileID == 0 || input.RootFolderPath == "" {
		defaults, err := s.defaults(ctx, c)
		if err != nil {
			return record, 0, errors.New("saved defaults unavailable")
		}
		target := defaults.Target(series.Type)
		input.QualityProfileID = cmp.Or(input.QualityProfileID, target.QualityProfileID)
		input.RootFolderPath = cmp.Or(input.RootFolderPath, target.RootFolderPath)
	}
	record.QualityProfileID, record.RootFolderPath = input.QualityProfileID, input.RootFolderPath
	if input.QualityProfileID <= 0 || input.RootFolderPath == "" {
		return record, 0, errRequestTarget
	}
	if err := validateSeasons(record, series); err != nil {
		return record, 0, err
	}
	for i := range series.Seasons {
		series.Seasons[i].Monitored = inScope(record, series.Seasons[i].Number)
	}
	future := "none"
	if record.AllSeasons {
		future = "all"
	}
	body := struct {
		Tags         []int64  `json:"tags,omitempty"`
		TVDBID       int64    `json:"tvdbId"`
		Title        string   `json:"title"`
		Type         string   `json:"seriesType"`
		Seasons      []Season `json:"seasons"`
		Monitored    bool     `json:"monitored"`
		Future       string   `json:"monitorNewItems"`
		Profile      int      `json:"qualityProfileId"`
		Root         string   `json:"rootFolderPath"`
		SeasonFolder bool     `json:"seasonFolder"`
		Options      struct {
			Monitor string `json:"monitor"`
			Missing bool   `json:"searchForMissingEpisodes"`
			Cutoff  bool   `json:"searchForCutoffUnmetEpisodes"`
		} `json:"addOptions"`
	}{TVDBID: series.TVDBID, Title: series.Title, Type: series.Type, Seasons: series.Seasons, Monitored: true, Future: future, Profile: record.QualityProfileID, Root: record.RootFolderPath, SeasonFolder: true}
	body.Tags = input.tagIDs
	body.Options.Monitor = "skip"
	body.Options.Missing = true
	setRequestScope(&record, series)
	record.Action = "add"
	record.ActionSeasons = []int{}
	for _, season := range series.Seasons {
		if season.Monitored {
			record.ActionSeasons = append(record.ActionSeasons, season.Number)
		}
	}
	if err := s.db.SaveSeriesAction(ctx, record); err != nil {
		return record, 0, err
	}
	if s.approval != nil {
		s.addSeasons = record.ActionSeasons
	}
	var raw json.RawMessage
	if err := s.exchange(ctx, c, key, "POST", "/api/v3/series", nil, body, &raw); err != nil {
		if rejected(err) {
			record.Action = ""
		}
		return record, 0, err
	}
	var added Series
	if err := json.Unmarshal(raw, &added); err != nil || added.ID <= 0 || added.TVDBID != record.TVDBID {
		return record, 0, errors.New("invalid Sonarr add response; retry to reconcile the series")
	}
	record.Series = raw
	setRequestScope(&record, added)
	record.Seasons = append(record.Seasons, retained...)
	slices.Sort(record.Seasons)
	record.Seasons = slices.Compact(record.Seasons)
	return record, 201, nil
}

func validateSeasons(record store.SeriesRequest, series Series) error {
	if record.AllSeasons {
		return nil
	}
	for _, number := range record.Seasons {
		found := false
		for _, season := range series.Seasons {
			if season.Number == number {
				found = true
				break
			}
		}
		if !found {
			return &upstreamError{status: 400, message: fmt.Sprintf("Sonarr has no season %d for this series", number)}
		}
	}
	return nil
}
func setRequestScope(record *store.SeriesRequest, series Series) {
	if !record.AllSeasons {
		return
	}
	seasons := []int{}
	if slices.Contains(record.Seasons, 0) {
		seasons = append(seasons, 0)
	}
	for _, season := range series.Seasons {
		if season.Number > 0 {
			seasons = append(seasons, season.Number)
		}
	}
	slices.Sort(seasons)
	record.Seasons = seasons
}

func specialsArrived(record store.SeriesRequest, previous, current Series) bool {
	return record.AllSeasons && slices.Contains(record.Seasons, 0) &&
		slices.ContainsFunc(current.Seasons, func(season Season) bool { return season.Number == 0 }) &&
		!slices.ContainsFunc(previous.Seasons, func(season Season) bool { return season.Number == 0 })
}

func inScope(record store.SeriesRequest, season int) bool {
	return (record.AllSeasons && season > 0) || slices.Contains(record.Seasons, season)
}

func (s *Service) monitorSeries(ctx context.Context, c store.Connection, key string, record store.SeriesRequest, series Series, submit bool, tags []int64) (store.SeriesRequest, error) {
	if series.Seasons == nil {
		return record, errors.New("invalid Sonarr season response")
	}
	if err := validateSeasons(record, series); err != nil {
		return record, err
	}
	setRequestScope(&record, series)
	var body map[string]json.RawMessage
	if err := json.Unmarshal(record.Series, &body); err != nil {
		return record, err
	}
	// Set future monitoring with the original season flags. Sonarr's ordinary
	// series PUT cascades changed season flags to all episodes, including files
	// deliberately left unmonitored. Never send changed flags through that path.
	future := record.AllSeasons && series.MonitorNewItems != "all"
	missing := missingTags(series.Tags, tags)
	if len(missing) > 0 && !future {
		if err := s.appendTags(ctx, c, key, series.ID, series.Tags, tags); err != nil {
			return record, err
		}
	}
	if len(missing) > 0 {
		merged, err := json.Marshal(append(series.Tags, missing...))
		if err != nil {
			return record, err
		}
		body["tags"] = merged
	}
	if future {
		body["monitorNewItems"] = json.RawMessage(`"all"`)
		body["monitored"] = json.RawMessage("true")
		series.MonitorNewItems = "all"
		series.Monitored = true
		if err := s.exchange(ctx, c, key, "PUT", "/api/v3/series/"+strconv.FormatInt(series.ID, 10), url.Values{"moveFiles": {"false"}}, body, nil, append(s.approvalEffects("tag", missing), "future")...); err != nil {
			return record, err
		}
	}
	if future || len(missing) > 0 {
		raw, err := json.Marshal(body)
		if err != nil {
			return record, err
		}
		record.Series = raw
	}
	changes := []Season{}
	for i, season := range series.Seasons {
		if inScope(record, season.Number) && !season.Monitored {
			series.Seasons[i].Monitored = true
			changes = append(changes, series.Seasons[i])
		}
	}
	monitored := series.Monitored || submit
	if len(changes) > 0 || (!series.Monitored && submit) {
		// Omit monitoringOptions entirely: Sonarr's seasonpass null-options path
		// persists season flags using UpdateSeries(series, false), preserving all
		// episode flags. Missing selected episodes are enabled separately below.
		input := struct {
			Series []struct {
				ID        int64    `json:"id"`
				Monitored bool     `json:"monitored"`
				Seasons   []Season `json:"seasons"`
			} `json:"series"`
		}{}
		input.Series = append(input.Series, struct {
			ID        int64    `json:"id"`
			Monitored bool     `json:"monitored"`
			Seasons   []Season `json:"seasons"`
		}{series.ID, monitored, changes})
		var effects []string
		if s.approval != nil {
			if !series.Monitored {
				effects = append(effects, "series-monitor")
			}
			for _, season := range changes {
				effects = append(effects, "season/"+strconv.Itoa(season.Number))
			}
		}
		if err := s.exchange(ctx, c, key, "POST", "/api/v3/seasonpass", nil, input, nil, effects...); err != nil {
			return record, err
		}
		seasons, err := json.Marshal(series.Seasons)
		if err != nil {
			return record, err
		}
		body["seasons"] = seasons
		body["monitored"] = json.RawMessage(strconv.FormatBool(monitored))
		raw, err := json.Marshal(body)
		if err != nil {
			return record, err
		}
		record.Series = raw
	}
	return record, nil
}

func (s *Service) readEpisodes(ctx context.Context, c store.Connection, key string, id int64) ([]episode, error) {
	var episodes []episode
	if err := s.exchange(ctx, c, key, "GET", "/api/v3/episode", url.Values{"seriesId": {strconv.FormatInt(id, 10)}}, nil, &episodes); err != nil {
		return nil, err
	}
	if episodes == nil {
		return nil, errors.New("invalid Sonarr episode response")
	}
	return episodes, nil
}
func (s *Service) seriesEpisodes(ctx context.Context, c store.Connection, key string, id int64) ([]episode, map[int64]bool, error) {
	query := url.Values{"seriesId": {strconv.FormatInt(id, 10)}}
	episodes, err := s.readEpisodes(ctx, c, key, id)
	if err != nil {
		return nil, nil, err
	}
	var queue []struct {
		EpisodeID int64 `json:"episodeId"`
	}
	if err := s.exchange(ctx, c, key, "GET", "/api/v3/queue/details", query, nil, &queue); err != nil {
		return nil, nil, err
	}
	if queue == nil {
		return nil, nil, errors.New("invalid Sonarr queue response")
	}
	downloading := map[int64]bool{}
	for _, item := range queue {
		downloading[item.EpisodeID] = true
	}
	if slices.ContainsFunc(episodes, func(e episode) bool { return e.FileID > 0 }) {
		var files []struct {
			ID   int64  `json:"id"`
			Path string `json:"path"`
			Size int64  `json:"size"`
		}
		if err := s.exchange(ctx, c, key, "GET", "/api/v3/episodefile", query, nil, &files); err != nil {
			return nil, nil, err
		}
		if files == nil {
			return nil, nil, errors.New("invalid Sonarr episode-file response")
		}
		byID := make(map[int64]store.ArrFile, len(files))
		for _, file := range files {
			byID[file.ID] = store.ArrFile{Path: file.Path, Size: file.Size}
		}
		for i := range episodes {
			if file, ok := byID[episodes[i].FileID]; ok {
				episodes[i].File = &file
			}
		}
	}
	return episodes, downloading, nil
}
func updateProgress(record *store.SeriesRequest, episodes []episode, downloading map[int64]bool) {
	record.Progress = store.SeriesProgress{}
	for _, e := range episodes {
		if !slices.Contains(record.Seasons, e.Season) {
			continue
		}
		record.Progress.Total++
		record.Progress.Episodes = append(record.Progress.Episodes, store.RequestEpisode{ID: e.ID, Season: e.Season, AirDateUTC: e.AirDateUTC, File: e.File})
		if e.HasFile || e.FileID > 0 {
			record.Progress.Current++
		} else if downloading[e.ID] {
			record.Progress.Downloading++
		}
	}
}
func (s *Service) monitorMissing(ctx context.Context, c store.Connection, key string, ids []int64) error {
	if len(ids) == 0 {
		return nil
	}
	body := struct {
		IDs       []int64 `json:"episodeIds"`
		Monitored bool    `json:"monitored"`
	}{ids, true}
	return s.exchange(ctx, c, key, "PUT", "/api/v3/episode/monitor", nil, body, nil, s.approvalEffects("episode", ids)...)
}

func (s *Service) searchSeriesGaps(ctx context.Context, c store.Connection, key string, record store.SeriesRequest, id int64, selected []int) (store.SeriesRequest, int, error) {
	episodes, downloading, err := s.seriesEpisodes(ctx, c, key, id)
	if err != nil {
		return record, 0, err
	}
	updateProgress(&record, episodes, downloading)
	var done map[string]bool
	if s.approval != nil {
		done, err = s.db.CompletedApprovalActions(ctx, *s.approval)
		if err != nil {
			return record, 0, err
		}
	}
	var monitor, missing []int64
	for _, e := range episodes {
		if e.SeriesID != id || e.ID <= 0 || !slices.Contains(selected, e.Season) || e.HasFile || e.FileID > 0 {
			continue
		}
		if !e.Monitored && !s.completedEffect(done, "episode", e.ID) {
			monitor = append(monitor, e.ID)
		}
		if s.recoveredAdd != nil && slices.Contains(s.recoveredAdd.Seasons, e.Season) {
			continue
		}
		if !downloading[e.ID] && (record.Action != "add" || !slices.Contains(record.ActionSeasons, e.Season)) && !s.completedEffect(done, "search", e.ID) {
			missing = append(missing, e.ID)
		}
	}
	if err := s.monitorMissing(ctx, c, key, monitor); err != nil {
		return record, 0, err
	}
	if len(missing) == 0 {
		return record, 200, nil
	}
	record.Action = "search"
	record.ActionSeasons = nil
	if err := s.db.SaveSeriesAction(ctx, record); err != nil {
		return record, 0, err
	}
	body := struct {
		Name string  `json:"name"`
		IDs  []int64 `json:"episodeIds"`
	}{"EpisodeSearch", missing}
	err = s.exchange(ctx, c, key, "POST", "/api/v3/command", nil, body, nil, s.approvalEffects("search", missing)...)
	if rejected(err) {
		record.Action = ""
	}
	return record, 200, err
}

// Reconcile reads requested series and searches newly discovered seasons in scope.
// It never scans files or refreshes media servers.
func (s *Service) Reconcile(ctx context.Context, id string) error {
	rt, err := s.db.Runtime(ctx)
	if err != nil || !rt.Allows(groups.Requests, id) {
		return err
	}
	ctx = pinRequest(ctx, rt)
	c, key, err := s.db.ConnectionWithCredential(ctx, id)
	if err != nil {
		return err
	}
	if c.Kind != "sonarr" {
		return nil
	}
	records, err := s.db.AcceptedSeriesRequests(ctx, c)
	if err != nil {
		return err
	}
	var owner string
	if len(records) > 0 && !rt.Option(groups.Requests, groups.Household) {
		owner, err = s.db.OwnerID(ctx)
		if err != nil {
			return err
		}
	}
	var failures error
	reconciled := false
	for _, record := range records {
		if owner != "" && record.OwnerID != owner {
			continue
		}
		reconciled = true
		err := s.reconcileSeriesRequest(ctx, c, key, record)
		if errors.Is(err, store.ErrPaused) {
			break
		}
		failures = errors.Join(failures, err)
	}
	if reconciled {
		s.db.NotifyUI()
	}
	return failures
}

func (s *Service) reconcileSeriesRequest(ctx context.Context, c store.Connection, key string, record store.SeriesRequest) error {
	s.seriesWriteMu.Lock()
	defer s.seriesWriteMu.Unlock()
	record, err := s.db.SeriesRequest(ctx, record.ID, record.OwnerID)
	if err != nil {
		return err
	}
	if !record.Accepted {
		return nil
	}
	updated, pollErr := s.reconcileSeries(ctx, c, key, record)
	if errors.Is(pollErr, store.ErrPaused) {
		if slices.Equal(record.Seasons, updated.Seasons) {
			return pollErr
		}
		_, err := s.db.SaveSeriesRequest(context.WithoutCancel(ctx), updated)
		if err != nil {
			return err
		}
		return pollErr
	}
	if pollErr != nil {
		updated.Problem = pollErr.Error()
	} else if updated.State != "failed" {
		updated.Problem = ""
	}
	_, saveErr := s.db.SaveSeriesRequest(ctx, updated)
	return errors.Join(pollErr, saveErr)
}
func (s *Service) reconcileSeries(ctx context.Context, c store.Connection, key string, record store.SeriesRequest) (store.SeriesRequest, error) {
	var previous Series
	if err := json.Unmarshal(record.Series, &previous); err != nil || previous.ID <= 0 {
		return record, errors.New("saved Sonarr series identity unavailable")
	}
	var raw json.RawMessage
	if err := s.exchange(ctx, c, key, "GET", "/api/v3/series/"+strconv.FormatInt(previous.ID, 10), nil, nil, &raw); err != nil {
		return record, err
	}
	var series Series
	if err := json.Unmarshal(raw, &series); err != nil || series.ID != previous.ID || series.TVDBID != record.TVDBID {
		return record, errors.New("sonarr series identity changed")
	}
	if series.Seasons == nil {
		return record, errors.New("invalid Sonarr season response")
	}
	saved := record.Series
	record.Series = raw
	if record.AllSeasons {
		pending := record
		pending.AllSeasons = false
		pending.Seasons = []int{}
		if specialsArrived(record, previous, series) {
			pending.Seasons = append(pending.Seasons, 0)
		}
		for _, season := range series.Seasons {
			if season.Number > 0 && !slices.Contains(record.Seasons, season.Number) {
				pending.Seasons = append(pending.Seasons, season.Number)
			}
		}
		if len(pending.Seasons) > 0 {
			pending, err := s.monitorSeries(ctx, c, key, pending, series, false, nil)
			if err != nil {
				record.Series = saved
				return record, err
			}
			pending, _, err = s.searchSeriesGaps(ctx, c, key, pending, series.ID, pending.Seasons)
			if err != nil {
				record.Series = saved
				return record, err
			}
			record.Series = pending.Series
			record.Action, record.ActionSeasons = pending.Action, pending.ActionSeasons
			record.Seasons = append(slices.Clone(record.Seasons), pending.Seasons...)
			slices.Sort(record.Seasons)
			record.Seasons = slices.Compact(record.Seasons)
		}
	}
	episodes, downloading, err := s.seriesEpisodes(ctx, c, key, series.ID)
	if err != nil {
		return record, err
	}
	updateProgress(&record, episodes, downloading)
	return record, nil
}

func (s *Service) lookupSeries(ctx context.Context, c store.Connection, key string, tvdbID int64) (Series, error) {
	var lookup []Series
	if err := s.exchange(ctx, c, key, "GET", "/api/v3/series/lookup", url.Values{"term": {"tvdb:" + strconv.FormatInt(tvdbID, 10)}}, nil, &lookup); err != nil {
		return Series{}, err
	}
	var series Series
	for _, candidate := range lookup {
		if candidate.TVDBID == tvdbID {
			series = candidate
			break
		}
	}
	if series.TVDBID == 0 || (series.Type != "standard" && series.Type != "daily" && series.Type != "anime") || series.Seasons == nil {
		return Series{}, errors.New("sonarr lookup did not resolve this series and its seasons")
	}
	series.Type = detectedSeriesType(series)
	return series, nil
}

func detectedSeriesType(series Series) string {
	if series.ID <= 0 && series.Type == "standard" && slices.ContainsFunc(series.Genres, func(genre string) bool { return strings.EqualFold(genre, "Anime") }) {
		return "anime"
	}
	return series.Type
}
