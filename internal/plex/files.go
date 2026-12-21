// SPDX-License-Identifier: GPL-2.0-or-later

package plex

import (
	"context"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/curatebrr/curatebrr/internal/store"
)

// Title uses the media-server path first, then the external GUID reported by
// Plex, such as mbid://<MusicBrainz ID>. It never carries a ratingKey.
type Title struct {
	Path       string
	ExternalID string
	Series     bool
}

// VideoFiles uses the same selected-library reads and pagination as Files.
// Movie/episode parts are matched by path first. External-ID fallback resolves
// movies directly or a series' leaves; ratingKeys never become stored identity.
// An empty successful listing is readable absence. API errors remain errors.
func (c *Client) VideoFiles(ctx context.Context, title Title, oldPaths []string) ([]File, []store.PlexGUID, error) {
	provider, id, ok := strings.Cut(title.ExternalID, ":")
	guid := ""
	if ok {
		guid = provider + "://" + id
	}
	observed := guidRead{}
	kind := "1"
	if title.Series {
		kind = "4"
	}
	pathFiles := []File{}
	idFiles := []File{}
	for _, library := range c.connection.Libraries {
		if !slices.Contains(c.connection.SelectedLibraries, library.ID) {
			continue
		}
		query := url.Values{"type": {kind}, "includeGuids": {"1"}}
		err := c.readMetadata(ctx, "/library/sections/"+url.PathEscape(library.ID)+"/all", query, func(item metadata) error {
			if !title.Series && item.matches(guid) {
				observed.add(library.ID, title.ExternalID, item.RatingKey, item.GUID)
			}
			parts, err := item.files(title.Path)
			if err != nil {
				return err
			}
			pathFiles = append(pathFiles, parts...)
			matchesPath := len(parts) > 0
			for _, old := range oldPaths {
				parts, err := item.files(old)
				if err != nil {
					return err
				}
				matchesPath = matchesPath || len(parts) > 0
				pathFiles = append(pathFiles, parts...)
			}
			if title.Series && matchesPath {
				observed.add(library.ID, title.ExternalID, item.GrandparentRatingKey, item.GrandparentGUID)
			}
			// Keep every version of a path-matched title, including an old
			// folder left behind by a move. Removal confirmation needs both.
			if matchesPath || item.matches(guid) {
				parts, err := item.files("")
				if err != nil {
					return err
				}
				idFiles = append(idFiles, parts...)
			}
			return nil
		})
		if err != nil {
			return nil, nil, err
		}
	}
	if len(pathFiles) > 0 {
		return idFiles, observed.observations, nil
	}
	if len(idFiles) > 0 {
		return idFiles, observed.observations, nil
	}
	if !title.Series || guid == "" {
		return pathFiles, observed.observations, nil
	}
	for _, library := range c.connection.Libraries {
		if !slices.Contains(c.connection.SelectedLibraries, library.ID) {
			continue
		}
		err := c.readMetadata(ctx, "/library/sections/"+url.PathEscape(library.ID)+"/all", url.Values{"type": {"2"}, "includeGuids": {"1"}}, func(item metadata) error {
			if !item.matches(guid) {
				return nil
			}
			observed.add(library.ID, title.ExternalID, item.RatingKey, item.GUID)
			if item.RatingKey == "" {
				return &Error{Kind: ErrResponse}
			}
			return c.readMetadata(ctx, "/library/metadata/"+url.PathEscape(item.RatingKey)+"/allLeaves", url.Values{"includeGuids": {"1"}}, func(leaf metadata) error {
				parts, err := leaf.files("")
				idFiles = append(idFiles, parts...)
				return err
			})
		})
		if err != nil {
			return nil, nil, err
		}
	}
	return idFiles, observed.observations, nil
}

// File is a path and size observation returned by Plex.
type File struct {
	Path string
	Size int64
}

type metadata struct {
	GrandparentGUID      string `json:"grandparentGuid"`
	GrandparentRatingKey string `json:"grandparentRatingKey"`
	RatingKey            string `json:"ratingKey"`
	GUID                 string `json:"guid"`
	GUIDs                []struct {
		ID string `json:"id"`
	} `json:"Guid"`
	Media []struct {
		Parts []struct {
			Path string `json:"file"`
			Size *int64 `json:"size"`
		} `json:"Part"`
	} `json:"Media"`
}

func (m metadata) matches(id string) bool {
	if id == "" {
		return false
	}
	if m.GUID == id {
		return true
	}
	for _, guid := range m.GUIDs {
		if guid.ID == id {
			return true
		}
	}
	return false
}

func (m metadata) files(name string) ([]File, error) {
	files := []File{}
	for _, media := range m.Media {
		for _, part := range media.Parts {
			if name != "" && path.Clean(part.Path) != path.Clean(name) && !within(part.Path, name) {
				continue
			}
			if part.Path == "" || part.Size == nil {
				return nil, &Error{Kind: ErrResponse}
			}
			files = append(files, File{Path: part.Path, Size: *part.Size})
		}
	}
	return files, nil
}

// readMetadata follows the server's pagination. The first request adds no page
// size; subsequent requests use the size Plex actually returned.
func (c *Client) readMetadata(ctx context.Context, endpoint string, query url.Values, visit func(metadata) error) error {
	start := 0
	pageSize := 0
	for {
		var response struct {
			Container *struct {
				Size   *int       `json:"size"`
				Offset *int       `json:"offset"`
				Total  *int       `json:"totalSize"`
				Items  []metadata `json:"Metadata"`
			} `json:"MediaContainer"`
		}
		if err := c.request(ctx, http.MethodGet, endpoint, query, &response); err != nil {
			return err
		}
		page := response.Container
		if page == nil || (page.Size != nil && *page.Size != len(page.Items)) || (page.Offset != nil && *page.Offset != start) || (start > 0 && page.Offset == nil) || (page.Total != nil && *page.Total < start+len(page.Items)) {
			return &Error{Kind: ErrResponse}
		}
		for _, item := range page.Items {
			if err := visit(item); err != nil {
				return err
			}
		}
		start += len(page.Items)
		if page.Total != nil {
			if start >= *page.Total {
				return nil
			}
			if len(page.Items) == 0 {
				return &Error{Kind: ErrResponse}
			}
		} else if page.Size != nil || len(page.Items) == 0 || (pageSize > 0 && len(page.Items) < pageSize) {
			return nil
		}
		pageSize = len(page.Items)
		query.Set("X-Plex-Container-Start", strconv.Itoa(start))
		query.Set("X-Plex-Container-Size", strconv.Itoa(len(page.Items)))
	}
}

func (c *Client) music(ctx context.Context, libraries []store.Library, kind string, visit func(metadata) error) error {
	for _, library := range libraries {
		if library.Type != "artist" || !slices.Contains(c.connection.SelectedLibraries, library.ID) {
			continue
		}
		query := url.Values{"type": {kind}, "includeGuids": {"1"}}
		if err := c.readMetadata(ctx, "/library/sections/"+url.PathEscape(library.ID)+"/all", query, visit); err != nil {
			return err
		}
	}
	return nil
}

func libraryRoot(name string, libraries []store.Library) bool {
	if name == "" {
		return false
	}
	name = path.Clean(name)
	if name == "/" {
		return true
	}
	for _, library := range libraries {
		for _, root := range library.Paths {
			if root != "" && name == path.Clean(root) {
				return true
			}
		}
	}
	return false
}

// Files reads music metadata through the API, without touching media files or
// starting a scan. Root paths are refused, and only selected music libraries
// are read. Plex has no direct path lookup. External-ID fallback reads
// tracks, then albums and artists, resolving any ratingKey only within this call.
func (c *Client) Files(ctx context.Context, title Title) ([]File, error) {
	if libraryRoot(title.Path, c.connection.Libraries) {
		return nil, &Error{Kind: ErrLibraryRoot}
	}
	libraries, err := c.LibrariesWithTypes(ctx)
	if err != nil {
		return nil, err
	}
	if libraryRoot(title.Path, libraries) {
		return nil, &Error{Kind: ErrLibraryRoot}
	}
	pathFiles := []File{}
	idMatches := []metadata{}
	err = c.music(ctx, libraries, "10", func(item metadata) error {
		if title.Path != "" {
			files, err := item.files(title.Path)
			if err != nil {
				return err
			}
			pathFiles = append(pathFiles, files...)
		}
		if item.matches(title.ExternalID) {
			idMatches = append(idMatches, item)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if len(pathFiles) > 0 {
		return pathFiles, nil
	}
	if len(idMatches) > 0 {
		files := []File{}
		for _, item := range idMatches {
			parts, err := item.files("")
			if err != nil {
				return nil, err
			}
			files = append(files, parts...)
		}
		return files, nil
	}
	if title.ExternalID != "" {
		for _, kind := range []string{"9", "8"} {
			files, found := []File{}, false
			err := c.music(ctx, libraries, kind, func(item metadata) error {
				if !item.matches(title.ExternalID) {
					return nil
				}
				if item.RatingKey == "" {
					return &Error{Kind: ErrResponse}
				}
				found = true
				return c.readMetadata(ctx, "/library/metadata/"+url.PathEscape(item.RatingKey)+"/allLeaves", url.Values{"includeGuids": {"1"}}, func(leaf metadata) error {
					parts, err := leaf.files("")
					if err != nil {
						return err
					}
					files = append(files, parts...)
					return nil
				})
			})
			if err != nil {
				return nil, err
			}
			if found {
				return files, nil
			}
		}
	}
	return nil, &Error{Kind: ErrNotFound}
}
