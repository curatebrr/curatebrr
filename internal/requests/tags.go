// SPDX-License-Identifier: GPL-2.0-or-later

package requests

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
)

const changedTags = "A tag was removed or renamed. Update the rule or choose tags again."

const movieEditorPath = "/api/v3/movie/editor"

func mergeTags(first, second []store.RequestTag) ([]store.RequestTag, error) {
	tags := slices.Concat(first, second)
	slices.SortFunc(tags, func(a, b store.RequestTag) int { return cmp.Compare(a.ID, b.ID) })
	for i, tag := range tags {
		if tag.ID <= 0 || strings.TrimSpace(tag.Label) == "" || i > 0 && tags[i-1].ID == tag.ID && tags[i-1].Label != tag.Label {
			return nil, errors.New("choose existing tags with matching labels")
		}
	}
	return slices.Compact(tags), nil
}

func (s *Service) arrTags(ctx context.Context, c store.Connection, key string) ([]store.RequestTag, error) {
	rt, err := s.db.Runtime(ctx)
	if err != nil {
		return nil, err
	}
	if !rt.Option(groups.Requests, groups.Tags) || !currentRequest(ctx, rt) {
		return nil, store.ErrPaused
	}
	ctx = pinRequest(ctx, rt)
	path := "/api/v3/tag"
	if c.Kind == "lidarr" {
		path = "/api/v1/tag"
	}
	var tags []store.RequestTag
	if err := s.readArr(ctx, c, key, path, nil, &tags); err != nil {
		return nil, err
	}
	if tags == nil {
		return nil, errors.New("invalid tag response")
	}
	if len(tags) == 0 {
		return tags, nil
	}
	return mergeTags(tags, nil)
}

func (s *Service) tags(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	c, key, ok := s.connection(w, r, r.URL.Query().Get("connectionId"))
	if !ok {
		return
	}
	tags, err := s.arrTags(r.Context(), c, key)
	if err != nil {
		s.log.Warn().Err(err).Str("connectionId", c.ID).Msg("Request tags unavailable")
		fail(w, 502, errors.New("could not read tags from the selected connection"))
		return
	}
	respond(w, 200, map[string]any{"arrGeneration": c.ArrGeneration, "tags": tags})
}

func tagsAvailable(catalog, wanted []store.RequestTag) bool {
	for _, tag := range wanted {
		if !slices.Contains(catalog, tag) {
			return false
		}
	}
	return true
}

func (s *Service) resolveTags(ctx context.Context, c store.Connection, key string, input submission, result *preview) string {
	if len(input.Tags) > 0 && (input.TagConnectionID != c.ID || input.TagGeneration == nil || *input.TagGeneration != c.ArrGeneration) {
		return "The tag destination changed. Choose tags again."
	}
	tags, err := mergeTags(result.Tags, input.Tags)
	if err != nil {
		return changedTags
	}
	result.Tags = tags
	for i := range result.Parts {
		part := &result.Parts[i]
		part.Tags, err = mergeTags(part.Tags, input.Tags)
		if err != nil || !slices.Equal(part.Tags, tags) {
			return "Collection tags differ. Choose one destination and tag set for the whole collection."
		}
	}
	if len(tags) == 0 {
		return ""
	}
	catalog, err := s.arrTags(ctx, c, key)
	if err != nil {
		s.log.Warn().Err(err).Str("connectionId", c.ID).Msg("Request tags unavailable")
		return "Could not check tags on the selected connection. Try again."
	}
	if !tagsAvailable(catalog, tags) {
		return changedTags
	}
	return ""
}

func missingTags(existing, wanted []int64) []int64 {
	var missing []int64
	for _, id := range wanted {
		if !slices.Contains(existing, id) {
			missing = append(missing, id)
		}
	}
	return missing
}

var errTagUpdate = errors.New("could not apply tags")

func (op requestOperation) appendTags(ctx context.Context, id int64, existing, wanted []int64) error {
	c := op.connection
	missing := missingTags(existing, wanted)
	if len(missing) == 0 {
		return nil
	}
	path, field := movieEditorPath, "movieIds"
	if c.Kind == "sonarr" {
		path, field = "/api/v3/series/editor", "seriesIds"
	}
	if c.Kind == "lidarr" {
		path, field = "/api/v1/artist/editor", "artistIds"
	}
	if err := op.write(ctx, arrWrite{method: "PUT", endpoint: path, body: map[string]any{field: []int64{id}, "tags": missing, "applyTags": "add"}, effects: op.approvalEffects("tag", missing)}); err != nil {
		return fmt.Errorf("%w: %w", errTagUpdate, err)
	}
	return nil
}
