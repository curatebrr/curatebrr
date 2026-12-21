// SPDX-License-Identifier: GPL-2.0-or-later

package requests

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"

	"github.com/curatebrr/curatebrr/internal/auth"
	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
	"github.com/curatebrr/curatebrr/internal/tmdb"
)

type destination struct {
	ConnectionID string `json:"connectionId"`
	Generation   int64  `json:"arrGeneration"`
	store.RequestTarget
}

type route struct {
	Tags    []store.RequestTag `json:"tags,omitempty"`
	matched bool
	destination
	Reason   string `json:"reason"`
	Language string `json:"originalLanguage"`
	Managed  bool   `json:"managed"`
	Problem  string `json:"problem,omitempty"`
}

type memberRoute struct {
	TMDBID int64 `json:"tmdbId"`
	route
}

type preview struct {
	route
	Choices        []string            `json:"choices,omitempty"`
	DetailsProblem string              `json:"detailsProblem,omitempty"`
	Token          string              `json:"routeToken"`
	Options        *destinationOptions `json:"options,omitempty"`
	Collection     *collectionRef      `json:"collection,omitempty"`
	Parts          []memberRoute       `json:"parts,omitempty"`
	collection     tmdb.Collection
	seriesType     *string
}

func (s *Service) preview(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	var request struct {
		submission
		Live bool `json:"live"`
	}
	if !decode(w, r, &request) {
		return
	}
	input := request.submission
	input.RouteToken = ""
	if !input.valid() {
		fail(w, 400, errors.New("choose one title and one compatible destination"))
		return
	}
	rules, err := s.effectiveRules(r.Context())
	if err != nil {
		s.log.Error().Err(err).Msg("Preview rules unavailable")
		fail(w, 500, errors.New("request rules unavailable"))
		return
	}
	result, err := s.resolve(r.Context(), rules, input, request.Live)
	if err != nil {
		fail(w, 502, err)
		return
	}
	respond(w, 200, result)
}

func (input submission) valid() bool {
	if input.Choice != "" && input.OverrideConnectionID != "" {
		return false
	}
	if input.mediaKind() == "music" {
		_, _, err := input.musicID()
		return err == nil && input.TMDBID == 0 && input.TVDBID == 0 && input.CollectionID == 0 && input.SeriesType == nil && input.Seasons == nil && !input.AllSeasons && (input.ArtistMbid == "" || input.ReleaseGroupID == "")
	}

	if input.TVDBID > 0 {
		return input.TMDBID == 0 && input.CollectionID == 0 && (input.SeriesType == nil || *input.SeriesType == "anime" || *input.SeriesType == "standard" || *input.SeriesType == "daily")
	}
	return input.TMDBID > 0 && input.TVDBID == 0 && input.CollectionID >= 0 && input.SeriesType == nil && input.Seasons == nil && !input.AllSeasons
}

func (input submission) mediaKind() string {
	if input.ArtistMbid != "" || input.ReleaseGroupID != "" {
		return "music"
	}
	if input.TVDBID > 0 {
		return "tv"
	}
	return "movie"
}

func (input submission) selectRoute(rules []store.RequestRule, language string) route {
	result := route{Language: language}
	if input.OverrideConnectionID != "" {
		result.ConnectionID = input.OverrideConnectionID
		result.Reason = "Owner override"
		return result
	}
	result.ConnectionID = input.ConnectionID
	result.Reason = "No matching rule. Using request defaults."
	for i, rule := range rules {
		if rule.Kind != input.mediaKind() || rule.Choice != input.Choice || rule.OriginalLanguage != "" && rule.OriginalLanguage != language {
			continue
		}
		if rule.Anime != nil && (input.SeriesType == nil || *rule.Anime != (*input.SeriesType == "anime")) {
			continue
		}
		result.matched = true
		result.Tags = rule.Tags
		result.destination = destination{rule.ConnectionID, rule.ArrGeneration, rule.RequestTarget}
		result.Reason = fmt.Sprintf("Rule %d · %s", i+1, rule.Name)
		if rule.OriginalLanguage != "" {
			result.Reason += " · " + language
		}
		if rule.Anime != nil {
			if *rule.Anime {
				result.Reason += " · Anime"
			} else {
				result.Reason += " · Other TV"
			}
		}
		return result
	}
	if input.Choice != "" {
		result.ConnectionID = ""
		result.Reason = "No matching rule"
		result.Problem = "No rule matches this choice. Choose another option or update the rules."
	}
	return result
}

func (s *Service) metadata(ctx context.Context, input submission) (tmdb.Details, tmdb.Collection, error) {
	if input.mediaKind() == "music" {
		return tmdb.Details{}, tmdb.Collection{}, nil
	}
	key, err := s.db.TMDBKey(ctx)
	if err != nil {
		s.log.Error().Err(err).Msg("Routing TMDB credential unavailable")
	}
	if err != nil || key == "" {
		if input.CollectionID != 0 {
			return tmdb.Details{}, tmdb.Collection{}, errors.New("TMDB application credential unavailable")
		}
		return tmdb.Details{}, tmdb.Collection{}, nil
	}
	client := tmdb.New(key, s.transport)
	if input.CollectionID != 0 {
		collection, err := client.Collection(ctx, input.CollectionID)
		if err != nil {
			s.log.Warn().Err(err).Msg("Routing TMDB collection unavailable")
			return tmdb.Details{}, tmdb.Collection{}, errors.New("TMDB collection unavailable")
		}
		for _, part := range collection.Parts {
			if part.ID == input.TMDBID {
				return tmdb.Details{OriginalLanguage: part.OriginalLanguage, Collection: &tmdb.CollectionRef{ID: collection.ID, Name: collection.Name}}, collection, nil
			}
		}
		return tmdb.Details{}, tmdb.Collection{}, errors.New("movie does not belong to this TMDB collection")
	}
	var details tmdb.Details
	if input.TVDBID > 0 {
		details, err = client.SeriesByTVDB(ctx, input.TVDBID)
	} else {
		details, err = client.Movie(ctx, input.TMDBID)
	}
	return details, tmdb.Collection{}, err
}

func (s *Service) resolve(ctx context.Context, rules []store.RequestRule, input submission, live bool) (preview, error) {
	var result preview
	rt, err := s.db.Runtime(ctx)
	if err != nil {
		return result, err
	}
	if !rt.Ready(groups.Requests) || !currentRequest(ctx, rt) ||
		len(input.Tags) > 0 && !rt.Option(groups.Requests, groups.Tags) ||
		input.Choice != "" && !rt.Option(groups.Requests, groups.Rules) {
		return result, store.ErrPaused
	}
	ctx = pinRequest(ctx, rt)
	details, collection, err := s.metadata(ctx, input)
	if err != nil {
		if input.CollectionID != 0 {
			return result, err
		}
		s.log.Warn().Err(err).Msg("Routing TMDB details unavailable")
		result.DetailsProblem = "TMDB details unavailable"
	}
	if details.Collection != nil {
		result.Collection = &collectionRef{TMDBID: details.Collection.ID, Name: details.Collection.Name}
	}
	result.collection = collection
	for _, rule := range rules {
		if rule.Kind == input.mediaKind() && rule.Choice != "" && !slices.Contains(result.Choices, rule.Choice) {
			result.Choices = append(result.Choices, rule.Choice)
		}
	}
	id := cmp.Or(input.TMDBID, input.TVDBID)
	if input.TVDBID > 0 && input.SeriesType == nil {
		lookup := input.ConnectionID
		if input.OverrideConnectionID != "" || !slices.ContainsFunc(rules, func(r store.RequestRule) bool { return r.Kind == "tv" && r.Choice == input.Choice && r.Anime != nil }) {
			provisional := input.selectRoute(rules, details.OriginalLanguage)
			if provisional.Problem != "" {
				result.route = provisional
				return result, nil
			}
			lookup = provisional.ConnectionID
		}
		source, key, err := s.requestConnection(ctx, lookup)
		if err != nil || source.Kind != "sonarr" {
			s.log.Warn().Err(err).Str("connectionId", lookup).Msg("Sonarr lookup connection unavailable")
			return result, errors.New("choose a Sonarr connection to look up this series")
		}
		series, err := s.lookupSeries(ctx, source, key, id)
		if err != nil {
			return result, err
		}
		input.SeriesType = &series.Type
	}
	result.seriesType = input.SeriesType
	result.route = input.selectRoute(rules, details.OriginalLanguage)
	if result.Problem != "" {
		return result, nil
	}
	ids := []int64{id}
	if input.CollectionID != 0 {
		ids = make([]int64, 0, len(collection.Parts))
		for _, part := range collection.Parts {
			member := input.selectRoute(rules, part.OriginalLanguage)
			result.Parts = append(result.Parts, memberRoute{part.ID, member})
			ids = append(ids, part.ID)
			if member.ConnectionID != result.ConnectionID || member.Problem != "" {
				result.Problem = "Collection movies have different destinations. Choose one Radarr for the whole collection."
			}
		}
		if result.Problem != "" {
			return result, nil
		}
	}
	c, key, err := s.requestConnection(ctx, result.ConnectionID)
	if err != nil || c.Kind != arrKind(input.mediaKind()) {
		s.log.Warn().Err(err).Str("connectionId", result.ConnectionID).Msg("Routing destination unavailable or incompatible")
		result.Problem = "The destination is missing or incompatible. Fix the rule or choose another connection."
		return result, nil
	}
	if result.matched && result.Generation != c.ArrGeneration {
		result.Problem = "The connection was replaced. Update the rule or choose a destination."
		return result, nil
	}
	if c.Kind != "lidarr" {
		managed, err := s.managedTitles(ctx, c, key, ids, live)
		if err != nil {
			return result, err
		}
		result.Managed = managed[id]
		for i := range result.Parts {
			part := &result.Parts[i]
			if part.matched && part.Generation != c.ArrGeneration {
				result.Problem = "The connection was replaced. Update the rule or choose a destination."
				return result, nil
			}
			part.Managed = managed[part.TMDBID]
		}
		if result.Managed && input.CollectionID != 0 {
			for _, part := range result.Parts {
				if !part.Managed {
					result.route = part.route
					break
				}
			}
		}
	}
	result.Generation = c.ArrGeneration
	if result.Problem = s.resolveTags(ctx, c, key, input, &result); result.Problem != "" {
		return result, nil
	}
	if result.Managed && input.CollectionID == 0 && !input.recovers(result.destination) {
		token, err := routeToken("managed", c.Kind, c.ID, c.ArrGeneration, id, input.Choice, result.Tags)
		if err != nil {
			return result, err
		}
		var retry bool
		if input.RouteToken != "" && token != input.RouteToken {
			retry, err = s.db.CanRetryVideoAdd(ctx, auth.CurrentUserID(ctx), c, id)
			if err != nil {
				s.log.Error().Err(err).Msg("Previous request unavailable")
				return result, errors.New("previous request unavailable")
			}
		}
		if !retry {
			result.RequestTarget = store.RequestTarget{}
			if !result.matched && input.OverrideConnectionID == "" {
				result.Reason = "Already managed here"
			}
			result.Generation = c.ArrGeneration
			result.Token = token
			return result, nil
		}
	}
	options, err := s.destinationOptions(ctx, c, key)
	if err != nil {
		s.log.Warn().Err(err).Str("connectionId", c.ID).Msg("Routing options unavailable")
		result.Problem = fmt.Sprintf("Could not read settings from “%s”. Check the connection or choose another one.", c.Name)
		return result, nil
	}
	result.Options = &options
	input.completeRoute(&result.route, c, options)
	if input.ArtistMbid != "" && (result.Problem != "" || result.QualityProfileID == 0 || result.RootFolderPath == "") {
		_, artistID, err := input.musicID()
		if err != nil {
			return result, err
		}
		artist, _, err := s.managedArtist(ctx, c, key, artistID)
		if err != nil {
			return result, err
		}
		if artist.ID > 0 {
			result.Managed = true
			result.Problem = ""
			result.RequestTarget = store.RequestTarget{}
		}
	}
	for i := range result.Parts {
		part := &result.Parts[i]
		if part.Managed {
			part.Generation = c.ArrGeneration
			continue
		}
		input.completeRoute(&part.route, c, options)
		if part.Problem != "" || part.destination != result.destination {
			result.Problem = "Collection settings differ or are unavailable. Choose one destination for the whole collection."
		}
	}
	if result.Problem != "" {
		return result, nil
	}
	if !result.Managed && (result.QualityProfileID == 0 || result.RootFolderPath == "") {
		return result, nil
	}
	members := make([]int64, 0, len(result.Parts))
	for _, part := range result.Parts {
		members = append(members, part.TMDBID)
	}
	var profileName string
	for _, p := range options.Profiles {
		if p.ID == result.QualityProfileID {
			profileName = p.Name
		}
	}
	result.Token, err = routeToken(input.Choice, input.OverrideConnectionID, input.ArtistMbid, input.ReleaseGroupID, input.TMDBID, input.TVDBID, input.CollectionID, input.SeriesType, result.destination, members, options.Defaults.Availability(), profileName, result.Tags)
	return result, err
}

func routeToken(fields ...any) (string, error) {
	data, err := json.Marshal(fields)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", sha256.Sum256(data)), nil
}

func (input submission) completeRoute(route *route, c store.Connection, options destinationOptions) {
	route.Generation = c.ArrGeneration
	seriesType := ""
	if input.SeriesType != nil {
		seriesType = *input.SeriesType
	}
	defaults := options.Defaults.Target(seriesType)
	route.QualityProfileID = cmp.Or(input.QualityProfileID, route.QualityProfileID, defaults.QualityProfileID)
	route.RootFolderPath = cmp.Or(input.RootFolderPath, route.RootFolderPath, defaults.RootFolderPath)
	if route.QualityProfileID == 0 && len(options.Profiles) == 1 {
		route.QualityProfileID = options.Profiles[0].ID
	}
	if route.RootFolderPath == "" && len(options.Roots) == 1 {
		route.RootFolderPath = options.Roots[0].Path
	}
	route.Problem = options.problem(route.RequestTarget)
}

func (s *Service) managedTitles(ctx context.Context, c store.Connection, key string, ids []int64, live bool) (map[int64]bool, error) {
	if live {
		found, err := s.liveManaged(ctx, c, key, ids)
		if err != nil {
			s.log.Warn().Err(err).Str("connectionId", c.ID).Msg("Live title ownership unavailable")
			return nil, fmt.Errorf("%s could not be reached to check existing titles. Verify the connection and try again", c.Name)
		}
		return found, nil
	}
	prefix := "tmdb:"
	if c.Kind == "sonarr" {
		prefix = "tvdb:"
	}
	keys := make([]string, len(ids))
	for i, id := range ids {
		keys[i] = prefix + strconv.FormatInt(id, 10)
	}
	titles, err := s.db.ManagedRequestTitles(ctx, c, keys)
	if err != nil {
		s.log.Error().Err(err).Str("connectionId", c.ID).Msg("Cached title ownership unavailable")
		return nil, errors.New("managed titles unavailable")
	}
	found := make(map[int64]bool, len(titles))
	for i, k := range keys {
		found[ids[i]] = titles[k]
	}
	return found, nil
}

func (s *Service) liveManaged(ctx context.Context, c store.Connection, key string, ids []int64) (map[int64]bool, error) {
	endpoint, param := "/api/v3/movie", "tmdbId"
	if c.Kind == "sonarr" {
		endpoint, param = "/api/v3/series", "tvdbId"
	}
	found := make(map[int64]bool, len(ids))
	for _, id := range ids {
		var rows []struct {
			ID     int64 `json:"id"`
			TMDBID int64 `json:"tmdbId"`
			TVDBID int64 `json:"tvdbId"`
		}
		if err := s.exchange(ctx, c, key, "GET", endpoint, url.Values{param: {strconv.FormatInt(id, 10)}}, nil, &rows); err != nil {
			return nil, err
		}
		if rows == nil {
			return nil, errors.New("invalid managed title response")
		}
		for _, row := range rows {
			if row.ID <= 0 || c.Kind == "sonarr" && row.TVDBID != id || c.Kind == "radarr" && row.TMDBID != id {
				return nil, errors.New("unexpected managed title response")
			}
		}
		found[id] = len(rows) > 0
	}
	return found, nil
}
