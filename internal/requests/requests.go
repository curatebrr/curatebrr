// SPDX-License-Identifier: GPL-2.0-or-later

// Package requests owns movie, TV and music intent submitted through the authenticated API.
package requests

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/rs/zerolog"

	"github.com/curatebrr/curatebrr/internal/auth"
	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/redact"
	"github.com/curatebrr/curatebrr/internal/store"
	"github.com/curatebrr/curatebrr/internal/tmdb"
)

// Service handles owner-scoped movie, TV and music requests through arr connections.
type Service struct {
	approval      *store.Approval
	recoveredAdd  *store.ReservedAdd
	addSeasons    []int
	basePath      string
	db            *store.Store
	log           zerolog.Logger
	transport     http.RoundTripper
	clock         Clock
	movieMu       sync.Mutex
	seriesMu      sync.Mutex
	seriesWriteMu sync.Mutex
	rulesMu       sync.Mutex
	musicMu       sync.Mutex
	musicWake     chan struct{}
	artistIDs     artistIDCache
}

// Clock spaces MusicBrainz requests.
type Clock interface {
	Now() time.Time
	After(time.Duration) <-chan time.Time
}

type wallClock struct{}

func (wallClock) Now() time.Time                         { return time.Now() }
func (wallClock) After(d time.Duration) <-chan time.Time { return time.After(d) }

// Option configures a request service.
type Option func(*Service)

// WithBaseURL sets the mount path for local Activity links.
func WithBaseURL(baseURL string) Option {
	return func(s *Service) { s.basePath = strings.TrimSuffix(baseURL, "/") }
}

// WithClock replaces the wall clock that spaces MusicBrainz requests, so tests
// can prove the spacing without waiting for it.
func WithClock(clock Clock) Option { return func(s *Service) { s.clock = clock } }

// New constructs a request service, using the default HTTP transport when transport is nil.
func New(db *store.Store, log zerolog.Logger, transport http.RoundTripper, options ...Option) *Service {
	if transport == nil {
		transport = http.DefaultTransport
	}
	s := &Service{db: db, log: log, transport: transport, clock: wallClock{}, musicWake: make(chan struct{}, 1)}
	for _, option := range options {
		option(s)
	}
	return s
}

// Routes returns the request API routes guarded by owner authorization.
func (s *Service) Routes() chi.Router {
	r := chi.NewRouter()
	r.Use(s.authorize)
	r.Get("/search", s.search)
	r.Get("/title", s.titleStatus)
	r.Get("/details", s.titleDetails)
	r.Get("/collection", s.collectionOptions)
	r.Get("/options", s.options)
	r.Get("/tags", s.tags)
	r.Get("/rules", s.rules)
	r.Get("/sources", s.householdSources)
	r.Put("/sources/{kind}", s.saveHouseholdSource)
	r.Get("/approvals", s.approvalQueue)
	r.Post("/approvals/{id}/{action}", s.decision)
	r.Post("/preview", s.preview)
	r.Put("/rules", s.saveRules)
	r.Put("/defaults", s.saveDefaults)
	r.Post("/", s.submit)
	r.Get("/", s.list)
	r.Get("/{id}", s.get)
	return r
}

// Movie holds Radarr lookup or managed-movie metadata retained with a request.
type Movie struct {
	Tags      []int64 `json:"tags,omitempty"`
	PosterURL string  `json:"posterUrl,omitempty"`
	ID        int64   `json:"id"`
	TMDBID    int64   `json:"tmdbId"`
	IMDBID    string  `json:"imdbId"`
	Title     string  `json:"title"`
	Year      int     `json:"year"`
	TitleSlug string  `json:"titleSlug"`
	Overview  string  `json:"overview"`
	HasFile   bool    `json:"hasFile"`
	Monitored bool    `json:"monitored"`
	MovieFile *struct {
		ID int64 `json:"id"`
	} `json:"movieFile,omitempty"`
}

func respond(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func fail(w http.ResponseWriter, status int, err error) {
	respond(w, status, map[string]string{"error": err.Error()})
}

func (s *Service) connection(w http.ResponseWriter, r *http.Request, id string) (store.Connection, string, bool) {
	c, key, err := s.requestConnection(r.Context(), id)
	if err != nil {
		fail(w, http.StatusNotFound, errors.New("arr connection unavailable"))
		return c, "", false
	}
	if c.Kind != "radarr" && c.Kind != "sonarr" && c.Kind != "lidarr" {
		fail(w, http.StatusBadRequest, errors.New("choose a Radarr, Sonarr or Lidarr connection"))
		return c, "", false
	}
	return c, key, true
}

func (s *Service) exchange(ctx context.Context, c store.Connection, key, method, endpoint string, query url.Values, input, target any, effects ...string) error {
	if s.approval != nil && method != http.MethodGet {
		return s.dispatchApproval(ctx, c, key, method, endpoint, query, input, target, effects)
	}
	return s.exchangeArr(ctx, c, key, method, endpoint, query, input, target)
}

func (s *Service) exchangeArr(ctx context.Context, c store.Connection, key, method, endpoint string, query url.Values, input, target any) error {
	transport := store.Guard(s.db, s.transport, func(rt store.Runtime) bool {
		return rt.Allows(groups.Requests, c.ID) && currentRequest(ctx, rt)
	})
	return sendArr(ctx, transport, c, key, method, endpoint, query, input, target)
}

func sendArr(ctx context.Context, transport http.RoundTripper, c store.Connection, key, method, endpoint string, query url.Values, input, target any) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	base, err := url.Parse(c.URL)
	if err != nil {
		return fmt.Errorf("invalid %s address", arrName(c))
	}
	address := base.JoinPath(endpoint)
	values := address.Query()
	for k, v := range query {
		values[k] = v
	}
	address.RawQuery = values.Encode()
	var body io.Reader
	if input != nil {
		data, encodeErr := json.Marshal(input)
		if encodeErr != nil {
			return encodeErr
		}
		body = bytes.NewReader(data)
	}
	r, err := http.NewRequestWithContext(ctx, method, address.String(), body)
	if err != nil {
		return fmt.Errorf("invalid %s request", arrName(c))
	}
	r.Header.Set("X-Api-Key", key)
	r.Header.Set("Accept", "application/json")
	if input != nil {
		r.Header.Set("Content-Type", "application/json")
	}
	if address.User != nil {
		password, _ := address.User.Password()
		r.SetBasicAuth(address.User.Username(), password)
	}
	response, err := transport.RoundTrip(r)
	if errors.Is(err, store.ErrPaused) {
		return store.ErrPaused
	}
	if err != nil {
		return &upstreamError{message: arrName(c) + " request failed"}
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return radarrProblem(response, c, key)
	}
	if target == nil {
		_, err := io.Copy(io.Discard, response.Body)
		return err
	}
	data, err := io.ReadAll(response.Body)
	if err != nil {
		return &upstreamError{message: arrName(c) + " request failed"}
	}
	if json.Unmarshal(data, target) != nil {
		return fmt.Errorf("invalid %s response", arrName(c))
	}
	return nil
}

type upstreamError struct {
	status  int
	message string
}

func (e *upstreamError) Error() string { return e.message }

func radarrProblem(response *http.Response, c store.Connection, key string) error {
	var body json.RawMessage
	parts := []string{fmt.Sprintf("%s returned HTTP %d", arrName(c), response.StatusCode)}
	if json.NewDecoder(response.Body).Decode(&body) == nil {
		var validation []struct {
			ErrorMessage string `json:"errorMessage"`
		}
		var problem struct {
			Message string `json:"message"`
			Detail  string `json:"detail"`
		}
		if json.Unmarshal(body, &validation) == nil {
			for _, item := range validation {
				if item.ErrorMessage != "" {
					parts = append(parts, item.ErrorMessage)
				}
			}
		} else if json.Unmarshal(body, &problem) == nil {
			if problem.Detail != "" {
				parts = append(parts, problem.Detail)
			} else if problem.Message != "" {
				parts = append(parts, problem.Message)
			}
		}
	}
	message := redact.ErrorText(c.URL, key, strings.Join(parts, ": "))
	return &upstreamError{status: response.StatusCode, message: message}
}

var errRequestTarget = errors.New("choose a quality profile and root folder")

func failureStatus(err error) int {
	if errors.Is(err, errRequestTarget) {
		return http.StatusBadRequest
	}
	if rejected(err) {
		return http.StatusUnprocessableEntity
	}
	return http.StatusBadGateway
}

func rejected(err error) bool {
	upstream, ok := errors.AsType[*upstreamError](err)
	return ok && upstream.status >= 400 && upstream.status < 500
}

func (s *Service) options(w http.ResponseWriter, r *http.Request) {
	c, key, ok := s.connection(w, r, r.URL.Query().Get("connectionId"))
	if !ok {
		return
	}
	if c.Kind == "lidarr" {
		s.musicOptions(w, r, c, key)
		return
	}
	options, err := s.destinationOptions(r.Context(), c, key)
	if err != nil {
		fail(w, 502, err)
		return
	}
	respond(w, 200, options)
}

type qualityProfile struct {
	ID   int    `json:"id"`
	Name string `json:"name"`
}

type rootFolder struct {
	ID   int    `json:"id"`
	Path string `json:"path"`
}

type destinationOptions struct {
	Profiles []qualityProfile      `json:"qualityProfiles"`
	Roots    []rootFolder          `json:"rootFolders"`
	Defaults store.RequestDefaults `json:"defaults"`
}

func (s *Service) destinationOptions(ctx context.Context, c store.Connection, key string) (destinationOptions, error) {
	api := "/api/v3/"
	if c.Kind == "lidarr" {
		api = "/api/v1/"
	}
	options := destinationOptions{Profiles: []qualityProfile{}, Roots: []rootFolder{}}
	if err := s.exchange(ctx, c, key, "GET", api+"qualityprofile", nil, nil, &options.Profiles); err != nil {
		return options, err
	}
	if err := s.exchange(ctx, c, key, "GET", api+"rootfolder", nil, nil, &options.Roots); err != nil {
		return options, err
	}
	defaults, err := s.defaults(ctx, c)
	if err != nil {
		s.log.Error().Err(err).Str("connectionId", c.ID).Msg("Request defaults unavailable")
		return options, errors.New("saved defaults unavailable")
	}
	options.Defaults = defaults
	return options, nil
}

func (s *Service) saveDefaults(w http.ResponseWriter, r *http.Request) {
	c, _, ok := s.connection(w, r, r.URL.Query().Get("connectionId"))
	if !ok {
		return
	}
	var input struct {
		store.RequestDefaults
		MinimumAvailability json.RawMessage `json:"minimumAvailability"`
		Anime               json.RawMessage `json:"anime"`
	}
	if !decode(w, r, &input) {
		return
	}
	defaults := input.RequestDefaults
	if input.MinimumAvailability != nil {
		if c.Kind != "radarr" {
			fail(w, 400, errors.New("minimum availability is only valid for Radarr"))
			return
		}
		if err := json.Unmarshal(input.MinimumAvailability, &defaults.MinimumAvailability); err != nil {
			fail(w, 400, errors.New("invalid minimum availability"))
			return
		}
		switch defaults.MinimumAvailability {
		case "", "announced", "inCinemas", "released":
		default:
			fail(w, 400, errors.New("invalid minimum availability"))
			return
		}
	}
	if input.Anime != nil {
		if c.Kind != "sonarr" {
			fail(w, 400, errors.New("anime defaults are only valid for Sonarr"))
			return
		}
		decoder := json.NewDecoder(bytes.NewReader(input.Anime))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&defaults.Anime); err != nil || (defaults.Anime != nil && defaults.Anime.QualityProfileID < 0) {
			fail(w, 400, errors.New("invalid anime defaults"))
			return
		}
	}
	if defaults.QualityProfileID <= 0 || defaults.RootFolderPath == "" {
		fail(w, 400, errors.New("choose a quality profile and root folder"))
		return
	}
	if err := s.saveConnectionDefaults(r.Context(), c, defaults); err != nil {
		fail(w, 500, errors.New("could not save defaults"))
		return
	}
	respond(w, 200, defaults)
}

func (s *Service) search(w http.ResponseWriter, r *http.Request) {
	c, key, ok := s.connection(w, r, r.URL.Query().Get("connectionId"))
	if !ok {
		return
	}
	term := strings.TrimSpace(r.URL.Query().Get("term"))
	if term == "" {
		fail(w, http.StatusBadRequest, errors.New("enter a title"))
		return
	}
	if c.Kind == "lidarr" {
		s.searchMusic(w, r, c, key, term)
		return
	}
	if c.Kind == "sonarr" {
		s.searchSeries(w, r, c, key, term)
		return
	}
	movies := []Movie{}
	if err := s.exchange(r.Context(), c, key, "GET", "/api/v3/movie/lookup", url.Values{"term": {term}}, nil, &movies); err != nil {
		fail(w, http.StatusBadGateway, err)
		return
	}
	access := s.responseSources(r.Context(), w, false)
	for i := range movies {
		movies[i].PosterURL = access.Poster(movies[i].PosterURL)
	}
	respond(w, http.StatusOK, movies)
}

func (s *Service) authorize(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !auth.IsOwner(r.Context()) {
			fail(w, http.StatusForbidden, errors.New("owner access required"))
			return
		}
		s.responseSources(r.Context(), w, false)
		next.ServeHTTP(w, r)
	})
}

type submission struct {
	recoverAdd           *store.ReservedAdd
	Tags                 []store.RequestTag `json:"tags"`
	TagConnectionID      string             `json:"tagConnectionId"`
	TagGeneration        *int64             `json:"tagGeneration"`
	tagIDs               []int64
	generation           *int64
	attachOnly           bool
	Choice               string `json:"choice"`
	minimumAvailability  string
	OverrideConnectionID string  `json:"overrideConnectionId"`
	RouteToken           string  `json:"routeToken"`
	CollectionID         int64   `json:"collectionId"`
	SeriesType           *string `json:"seriesType"`
	ConnectionID         string  `json:"connectionId"`
	TMDBID               int64   `json:"tmdbId"`
	TVDBID               int64   `json:"tvdbId"`
	Seasons              []int   `json:"seasons"`
	AllSeasons           bool    `json:"allSeasons"`
	QualityProfileID     int     `json:"qualityProfileId"`
	RootFolderPath       string  `json:"rootFolderPath"`
	ArtistMbid           string  `json:"artistMbid"`
	ReleaseGroupID       string  `json:"releaseGroupId"`
}

func decode(w http.ResponseWriter, r *http.Request, target any) bool {
	kind, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || kind != "application/json" {
		fail(w, 415, errors.New("use application/json"))
		return false
	}
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		fail(w, 400, errors.New("invalid request"))
		return false
	}
	var extra json.RawMessage
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		fail(w, 400, errors.New("invalid request"))
		return false
	}
	return true
}

func (s *Service) submit(w http.ResponseWriter, r *http.Request) {
	var input submission
	if !decode(w, r, &input) {
		return
	}
	if !input.valid() {
		fail(w, 400, errors.New("choose one title and one compatible destination"))
		return
	}
	ctx, err := s.beginRequest(r.Context(), false)
	if err != nil {
		fail(w, 409, store.ErrPaused)
		return
	}
	r = r.WithContext(ctx)
	lock := &s.movieMu
	switch input.mediaKind() {
	case "music":
		lock = &s.musicMu
	case "tv":
		lock = &s.seriesMu
	}
	lock.Lock()
	unlock := sync.OnceFunc(lock.Unlock)
	defer unlock()
	rules, revision, ok := s.ruleSnapshot(w, r, s.effectiveRules)
	if !ok {
		return
	}
	if input.RouteToken == "" && (len(input.Tags) > 0 || input.Choice != "" || input.OverrideConnectionID != "" || slices.ContainsFunc(rules, func(rule store.RequestRule) bool { return rule.Kind == input.mediaKind() && rule.Choice == "" })) {
		fail(w, 409, errors.New("preview the destination before requesting"))
		return
	}
	var collection tmdb.Collection
	var managed map[int64]bool
	if input.RouteToken != "" {
		result, err := s.resolve(r.Context(), rules, input, true)
		if err != nil {
			fail(w, 502, err)
			return
		}
		_, current, ok := s.ruleSnapshot(w, r, s.effectiveRules)
		if !ok {
			return
		}
		if result.Problem != "" || input.RouteToken != result.Token || current != revision {
			fail(w, 409, errors.New("the destination changed. Review it and confirm again"))
			return
		}
		input.ConnectionID = result.ConnectionID
		input.Tags = result.Tags
		for _, tag := range result.Tags {
			input.tagIDs = append(input.tagIDs, tag.ID)
		}
		input.QualityProfileID = result.QualityProfileID
		input.RootFolderPath = result.RootFolderPath
		input.generation = &result.Generation
		input.SeriesType = result.seriesType
		input.attachOnly = result.Managed && input.CollectionID == 0
		if !input.attachOnly {
			input.minimumAvailability = result.Options.Defaults.Availability()
			if input.QualityProfileID <= 0 || input.RootFolderPath == "" {
				fail(w, 400, errRequestTarget)
				return
			}
		}
		collection = result.collection
		if input.CollectionID != 0 {
			managed = make(map[int64]bool, len(result.Parts))
			for _, part := range result.Parts {
				managed[part.TMDBID] = part.Managed
			}
		}
	}
	if input.mediaKind() == "music" {
		s.submitMusic(w, r, input, unlock)
		return
	}
	if input.TVDBID > 0 {
		s.submitSeries(w, r, input)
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
	if c.Kind != "radarr" {
		fail(w, 400, errors.New("choose a Radarr connection for a movie"))
		return
	}
	if input.generation == nil {
		defaults, err := s.defaults(r.Context(), c)
		if err != nil {
			s.log.Error().Err(err).Str("connectionId", c.ID).Msg("Movie request defaults unavailable")
			fail(w, 500, errors.New("saved defaults unavailable"))
			return
		}
		input.QualityProfileID = cmp.Or(input.QualityProfileID, defaults.QualityProfileID)
		input.RootFolderPath = cmp.Or(input.RootFolderPath, defaults.RootFolderPath)
		input.minimumAvailability = defaults.Availability()
	}
	if !input.attachOnly && (input.QualityProfileID <= 0 || input.RootFolderPath == "") {
		fail(w, 400, errRequestTarget)
		return
	}
	if input.CollectionID > 0 {
		s.submitCollection(w, r, c, key, input, collection, managed)
		return
	}
	record, status, err := s.requestMovie(r.Context(), c, key, auth.CurrentUserID(r.Context()), input)
	if err != nil {
		fail(w, 500, err)
		return
	}
	value, readErr := movieRead(record, s.submittedCatalog(r.Context(), record.OwnerID, store.SavedRequest{ID: record.ID, Movie: &record}))
	if readErr != nil {
		s.log.Error().Err(readErr).Str("requestId", record.ID).Str("kind", "movie").Msg("Saved request enrichment failed")
	}
	respond(w, status, value)
}

func (s *Service) requestMovie(ctx context.Context, c store.Connection, key, ownerID string, input submission) (store.MovieRequest, int, error) {
	record, _, err := s.db.BeginMovieRequest(ctx, store.MovieRequest{OwnerID: ownerID, ConnectionID: c.ID, ArrGeneration: c.ArrGeneration, TMDBID: input.TMDBID, QualityProfileID: input.QualityProfileID, RootFolderPath: input.RootFolderPath})
	if err != nil {
		return store.MovieRequest{}, 0, errors.New("could not retain movie request")
	}
	record, status, err := s.fulfill(ctx, c, key, record, input)
	if err != nil {
		record.State, record.Problem, status = "failed", err.Error(), failureStatus(err)
	} else {
		record.State, record.Problem = "accepted", ""
		if s.approval != nil {
			return record, status, nil
		}
	}
	record, err = s.db.SaveMovieRequest(ctx, record)
	if err != nil {
		return store.MovieRequest{}, 0, errors.New("could not retain Radarr result")
	}
	return record, status, nil
}

func (s *Service) managedMovie(ctx context.Context, c store.Connection, key string, tmdbID int64) (Movie, error) {
	movies := []Movie{}
	err := s.exchange(ctx, c, key, "GET", "/api/v3/movie", url.Values{"tmdbId": {strconv.FormatInt(tmdbID, 10)}}, nil, &movies)
	if err != nil {
		return Movie{}, err
	}
	if movies == nil {
		return Movie{}, errors.New("invalid Radarr movie response")
	}
	for _, movie := range movies {
		if movie.TMDBID != tmdbID || movie.ID <= 0 {
			continue
		}
		return movie, nil
	}
	if len(movies) > 0 {
		return Movie{}, errors.New("radarr returned a different movie identity")
	}
	return Movie{}, nil
}

func (s *Service) fulfill(ctx context.Context, c store.Connection, key string, record store.MovieRequest, input submission) (store.MovieRequest, int, error) {
	if record.State == "accepted" {
		record.Action = ""
	}
	movie, err := s.managedMovie(ctx, c, key, record.TMDBID)
	if err != nil {
		return record, 0, err
	}
	if movie.ID > 0 {
		return s.attachMovie(ctx, c, key, record, movie, input.tagIDs)
	}
	if input.attachOnly {
		return record, 0, errors.New("movie is no longer managed. Review the destination again")
	}
	var lookup []Movie
	if err := s.exchange(ctx, c, key, "GET", "/api/v3/movie/lookup", url.Values{"term": {"tmdb:" + strconv.FormatInt(record.TMDBID, 10)}}, nil, &lookup); err != nil {
		return record, 0, err
	}
	var resolved Movie
	for _, candidate := range lookup {
		if candidate.TMDBID == record.TMDBID {
			resolved = candidate
			break
		}
	}
	if resolved.TMDBID == 0 {
		return record, 0, errors.New("radarr lookup did not resolve this movie")
	}
	record.QualityProfileID, record.RootFolderPath = input.QualityProfileID, input.RootFolderPath
	record.Action = "add"
	saved, err := s.db.SaveMovieRequest(ctx, record)
	if err != nil {
		return record, 0, err
	}
	record = saved
	monitor := "movieOnly"
	if input.CollectionID > 0 {
		monitor = "movieAndCollection"
	}
	body := map[string]any{"minimumAvailability": input.minimumAvailability, "tmdbId": record.TMDBID, "title": resolved.Title, "year": resolved.Year, "qualityProfileId": record.QualityProfileID, "rootFolderPath": record.RootFolderPath, "monitored": true, "addOptions": map[string]any{"monitor": monitor, "searchForMovie": true}}
	if len(input.tagIDs) > 0 {
		body["tags"] = input.tagIDs
	}
	err = s.exchange(ctx, c, key, "POST", "/api/v3/movie", nil, body, &movie)
	if err != nil {
		if rejected(err) {
			if input.CollectionID > 0 {
				existing, readErr := s.managedMovie(ctx, c, key, record.TMDBID)
				if readErr != nil {
					return record, 0, readErr
				}
				if existing.ID > 0 {
					return s.attachMovie(ctx, c, key, record, existing, input.tagIDs)
				}
			}
			record.Action = ""
		}
		return record, 0, err
	}
	if movie.ID <= 0 || movie.TMDBID != record.TMDBID {
		return record, 0, errors.New("invalid Radarr add response; retry to reconcile the movie")
	}
	record.Movie, err = json.Marshal(movie)
	return record, 201, err
}

func (s *Service) attachMovie(ctx context.Context, c store.Connection, key string, record store.MovieRequest, movie Movie, tags []int64) (store.MovieRequest, int, error) {
	if err := s.appendTags(ctx, c, key, movie.ID, movie.Tags, tags); err != nil {
		return record, 0, err
	}
	movie.Tags = append(movie.Tags, missingTags(movie.Tags, tags)...)
	if movie.MovieFile != nil && movie.MovieFile.ID > 0 {
		movie.HasFile = true
	}
	var err error
	record.Movie, err = json.Marshal(movie)
	if err != nil {
		return record, 0, err
	}
	if movie.HasFile || record.Action == "add" {
		return record, 200, nil
	}
	if s.recoveredAdd != nil && movie.Monitored {
		restoring, err := s.db.ApprovalActionStarted(ctx, *s.approval, s.approval.ID+movieEditorPath)
		if err != nil || !restoring {
			return record, 200, err
		}
	}
	queue := []struct {
		MovieID int64 `json:"movieId"`
	}{}
	if err := s.exchange(ctx, c, key, "GET", "/api/v3/queue/details", url.Values{"movieId": {strconv.FormatInt(movie.ID, 10)}}, nil, &queue); err != nil {
		return record, 0, err
	}
	if queue == nil {
		return record, 0, errors.New("invalid Radarr queue response")
	}
	for _, item := range queue {
		if item.MovieID == movie.ID {
			return record, 200, nil
		}
	}
	if !movie.Monitored {
		if err := s.exchange(ctx, c, key, "PUT", movieEditorPath, nil, map[string]any{"movieIds": []int64{movie.ID}, "monitored": true}, nil); err != nil {
			return record, 0, err
		}
		movie.Monitored = true
		record.Movie, err = json.Marshal(movie)
		if err != nil {
			return record, 0, err
		}
	}
	record.Action = "search"
	saved, err := s.db.SaveMovieRequest(ctx, record)
	if err != nil {
		return record, 0, err
	}
	record = saved
	err = s.exchange(ctx, c, key, "POST", "/api/v3/command", nil, map[string]any{"name": "MoviesSearch", "movieIds": []int64{movie.ID}}, nil)
	if rejected(err) {
		record.Action = ""
	}
	return record, 200, err
}

func (s *Service) get(w http.ResponseWriter, r *http.Request) {
	rows, catalog, err := s.savedRequests(r.Context(), auth.CurrentUserID(r.Context()), store.RequestFilter{RequestID: chi.URLParam(r, "id")})
	if err != nil {
		respondRequest(w, nil, err)
		return
	}
	if len(rows) == 0 {
		s.getMusic(w, r)
		return
	}
	row := rows[0]
	if row.DecodeErr != nil {
		respondRequest(w, nil, row.DecodeErr)
		return
	}
	if row.Series != nil {
		series := *row.Series
		value, err := seriesRead(series, catalog)
		if err == nil {
			s.videoLinks(r.Context(), "tvdb:"+strconv.FormatInt(series.TVDBID, 10), &value.requestInfo, catalog)
		}
		respondRequest(w, value, err)
		return
	}
	record := *row.Movie
	value, err := movieRead(record, catalog)
	if err == nil {
		s.videoLinks(r.Context(), "tmdb:"+strconv.FormatInt(record.TMDBID, 10), &value.requestInfo, catalog)
	}
	respondRequest(w, value, err)
}
