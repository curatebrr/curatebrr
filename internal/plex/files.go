// SPDX-License-Identifier: GPL-2.0-or-later

package plex

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/curatebrr/curatebrr/internal/store"
)

// Title uses the media-server path first, then the external GUID reported by
// Plex, such as mbid://<MusicBrainz ID>. It never carries a ratingKey.
type Title struct {
	Path       string
	ExternalID string
	Series     bool
}

// VideoCatalog shares complete Plex listings within one confirmation pass on one connection.
type VideoCatalog struct {
	client   *Client
	observe  func(context.Context, error) error
	mu       sync.Mutex
	listings map[videoListing]func() ([]metadata, error)
}

type videoListing struct {
	endpoint, kind string
}

// VideoCatalog reports each upstream listing once, including failed reads.
func (c *Client) VideoCatalog(observe func(context.Context, error) error) *VideoCatalog {
	return &VideoCatalog{client: c, observe: observe, listings: make(map[videoListing]func() ([]metadata, error))}
}

func (v *VideoCatalog) visit(ctx context.Context, endpoint, kind string, visit func(metadata) error) error {
	key := videoListing{endpoint, kind}
	v.mu.Lock()
	read := v.listings[key]
	if read == nil {
		read = sync.OnceValues(func() ([]metadata, error) {
			query := url.Values{"includeGuids": {"1"}}
			if kind != "" {
				query.Set("type", kind)
			}
			var items []metadata
			err := v.client.readMetadata(ctx, endpoint, query, func(item metadata) error {
				items = append(items, item)
				return nil
			})
			if err = errors.Join(err, v.observe(ctx, err)); err != nil {
				return nil, err
			}
			return items, nil
		})
		v.listings[key] = read
	}
	v.mu.Unlock()
	items, err := read()
	if err != nil {
		return err
	}
	for _, item := range items {
		if err := visit(item); err != nil {
			return err
		}
	}
	return ctx.Err()
}

// VideoFiles returns path and size evidence from selected libraries. An empty
// successful listing is readable absence. A failed listing supplies no evidence.
// Rating keys are local to the pass and never become stored identity.
func (v *VideoCatalog) VideoFiles(ctx context.Context, title Title, oldPaths []string) ([]File, []store.PlexGUID, error) {
	c := v.client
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
	var libraries []store.Library
	for _, name := range append([]string{title.Path}, oldPaths...) {
		library, err := RefreshLibrary(c.connection, name)
		if err != nil {
			return nil, nil, err
		}
		if library.Type == "artist" || title.Series && library.Type == "movie" || !title.Series && library.Type == "show" {
			return nil, nil, &Error{Kind: ErrOutsideLibrary}
		}
		if !slices.ContainsFunc(libraries, func(other store.Library) bool { return other.ID == library.ID }) {
			libraries = append(libraries, library)
		}
	}
	idFiles := []File{}
	for _, library := range libraries {
		err := v.visit(ctx, "/library/sections/"+url.PathEscape(library.ID)+"/all", kind, func(item metadata) error {
			if !title.Series && item.matches(guid) {
				observed.add(library.ID, title.ExternalID, item.RatingKey, item.GUID)
			}
			parts, err := item.files(title.Path)
			if err != nil {
				return err
			}
			matchesPath := len(parts) > 0
			for _, old := range oldPaths {
				parts, err := item.files(old)
				if err != nil {
					return err
				}
				matchesPath = matchesPath || len(parts) > 0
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
	if len(idFiles) > 0 || !title.Series || guid == "" {
		return idFiles, observed.observations, nil
	}
	for _, library := range libraries {
		err := v.visit(ctx, "/library/sections/"+url.PathEscape(library.ID)+"/all", "2", func(item metadata) error {
			if !item.matches(guid) {
				return nil
			}
			observed.add(library.ID, title.ExternalID, item.RatingKey, item.GUID)
			if item.RatingKey == "" {
				return &Error{Kind: ErrResponse}
			}
			return v.visit(ctx, "/library/metadata/"+url.PathEscape(item.RatingKey)+"/allLeaves", "", func(leaf metadata) error {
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
