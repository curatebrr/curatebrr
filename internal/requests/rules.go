// SPDX-License-Identifier: GPL-2.0-or-later

package requests

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"

	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
	"github.com/curatebrr/curatebrr/internal/tmdb"
)

func (s *Service) ruleSnapshot(w http.ResponseWriter, r *http.Request, load func(context.Context) ([]store.RequestRule, error)) ([]store.RequestRule, string, bool) {
	rules, err := load(r.Context())
	if err != nil {
		s.log.Error().Err(err).Msg("Request rules unavailable")
		fail(w, 500, errors.New("request rules unavailable"))
		return nil, "", false
	}
	data, err := json.Marshal(rules)
	if err != nil {
		s.log.Error().Err(err).Msg("Could not encode request rules")
		fail(w, 500, errors.New("request rules unavailable"))
		return nil, "", false
	}
	return rules, fmt.Sprintf("%x", sha256.Sum256(data)), true
}

func (s *Service) rules(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	rules, revision, ok := s.ruleSnapshot(w, r, s.db.RequestRules)
	if !ok {
		return
	}
	type listedRule struct {
		store.RequestRule
		DestinationChanged bool `json:"destinationChanged,omitempty"`
	}
	connections, err := s.db.Connections(r.Context())
	if err != nil {
		s.log.Error().Err(err).Msg("Request rule connections unavailable")
		fail(w, 500, errors.New("connections unavailable"))
		return
	}
	result := make([]listedRule, 0, len(rules))
	for _, rule := range rules {
		found := slices.ContainsFunc(connections, func(c store.Connection) bool {
			return c.ID == rule.ConnectionID && c.ArrGeneration == rule.ArrGeneration && c.Kind == arrKind(rule.Kind)
		})
		result = append(result, listedRule{rule, !found})
	}
	w.Header().Set("Request-Rules-Revision", revision)
	respond(w, 200, result)
}

func (s *Service) saveRules(w http.ResponseWriter, r *http.Request) {
	var input []struct {
		store.RequestRule
		Generation *int64 `json:"arrGeneration"`
	}
	if !decode(w, r, &input) {
		return
	}
	if input == nil {
		fail(w, 400, errors.New("supply a list of rules"))
		return
	}
	rt, err := s.db.Runtime(r.Context())
	if err != nil || !rt.Option(groups.Requests, groups.Rules) {
		fail(w, 409, store.ErrPaused)
		return
	}
	var saved []store.RequestRule
	catalogs := make(map[string][]store.RequestTag)
	rules := make([]store.RequestRule, len(input))
	for i := range input {
		rule := &input[i]
		rule.Name = strings.TrimSpace(rule.Name)
		rule.Choice = strings.TrimSpace(rule.Choice)
		rule.OriginalLanguage = strings.ToLower(strings.TrimSpace(rule.OriginalLanguage))
		if rule.Name == "" || rule.ConnectionID == "" || rule.QualityProfileID < 0 ||
			arrKind(rule.Kind) == "" || (rule.Kind != "tv" && rule.Anime != nil) || (rule.Kind == "music" && rule.OriginalLanguage != "") {
			fail(w, 400, errors.New("choose a rule name, media type and compatible destination"))
			return
		}
		if code := rule.OriginalLanguage; code != "" && !tmdb.KnownLanguage(code) {
			fail(w, 400, errors.New("use a recognized two-letter TMDB language code"))
			return
		}
		c, err := s.db.Connection(r.Context(), rule.ConnectionID)
		if err != nil && !errors.Is(err, store.ErrConnectionNotFound) {
			s.log.Error().Err(err).Str("connectionId", rule.ConnectionID).Msg("Request rule destination unavailable")
			fail(w, 500, errors.New("connections unavailable"))
			return
		}
		if err != nil || c.Kind != arrKind(rule.Kind) || !rt.Allows(groups.Requests, c.ID) {
			fail(w, 400, errors.New("choose an available Radarr for movies, Sonarr for TV or Lidarr for music"))
			return
		}
		if (len(rule.Tags) > 0 && rule.Generation == nil) || (rule.Generation != nil && *rule.Generation != c.ArrGeneration) {
			fail(w, 409, errors.New("the destination changed. Choose it again"))
			return
		}
		rule.ArrGeneration = c.ArrGeneration
		if len(rule.Tags) > 0 {
			rule.Tags, err = mergeTags(rule.Tags, nil)
			if err != nil {
				fail(w, 400, err)
				return
			}
			if saved == nil {
				var ok bool
				saved, _, ok = s.ruleSnapshot(w, r, s.db.RequestRules)
				if !ok {
					return
				}
			}
			if index := slices.IndexFunc(saved, func(old store.RequestRule) bool {
				return reflect.DeepEqual(old, rule.RequestRule)
			}); index >= 0 {
				saved = slices.Delete(saved, index, index+1)
				rules[i] = rule.RequestRule
				continue
			}
			if !rt.Option(groups.Requests, groups.Tags) {
				fail(w, 409, store.ErrPaused)
				return
			}
			catalog, loaded := catalogs[c.ID]
			if !loaded {
				current, key, err := s.requestConnection(r.Context(), c.ID)
				if err != nil || current.ArrGeneration != c.ArrGeneration {
					fail(w, 409, store.ErrRuleDestinationChanged)
					return
				}
				catalog, err = s.arrTags(r.Context(), current, key)
				if err != nil {
					s.log.Warn().Err(err).Str("connectionId", c.ID).Msg("Rule tags unavailable")
					fail(w, 502, fmt.Errorf("could not check tags for rule %d", i+1))
					return
				}
				catalogs[c.ID] = catalog
			}
			if !tagsAvailable(catalog, rule.Tags) {
				fail(w, 409, fmt.Errorf("a tag on rule %d was removed or renamed. Choose it again", i+1))
				return
			}
		}
		rules[i] = rule.RequestRule
	}
	s.rulesMu.Lock()
	defer s.rulesMu.Unlock()
	if expected := r.Header.Get("Request-Rules-Revision"); expected != "" {
		_, revision, ok := s.ruleSnapshot(w, r, s.db.RequestRules)
		if !ok {
			return
		}
		if expected != revision {
			fail(w, 412, errors.New("request rules changed in another tab. Discard changes to load the latest rules"))
			return
		}
	}
	if err := s.db.SaveRequestRules(r.Context(), rules); err != nil {
		if errors.Is(err, store.ErrRuleDestinationChanged) {
			fail(w, 409, err)
			return
		}
		s.log.Error().Err(err).Msg("Could not save request rules")
		fail(w, 500, errors.New("could not save request rules"))
		return
	}
	respond(w, 200, rules)
}

func arrKind(kind string) string {
	switch kind {
	case "tv":
		return "sonarr"
	case "movie":
		return "radarr"
	case "music":
		return "lidarr"
	}
	return ""
}

func (o destinationOptions) problem(target store.RequestTarget) string {
	if target.QualityProfileID != 0 && !slices.ContainsFunc(o.Profiles, func(p qualityProfile) bool { return p.ID == target.QualityProfileID }) {
		return "The quality profile is no longer available."
	}
	if target.RootFolderPath != "" && !slices.ContainsFunc(o.Roots, func(r rootFolder) bool { return r.Path == target.RootFolderPath }) {
		return "The root folder is no longer available."
	}
	return ""
}
