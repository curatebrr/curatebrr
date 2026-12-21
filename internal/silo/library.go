// SPDX-License-Identifier: GPL-2.0-or-later

package silo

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

// LibraryFile associates a native Silo catalog file with its title and provider identities.
type LibraryFile struct {
	Identities []string
	LibraryID  string
	TitleID    string
	Series     bool
	Path       string
	Size       int64
}

// LibraryFiles reads the selected video catalog, including titles absent from
// the arrs. Cards have no paths, so each card needs an item-detail read. Native
// catalog cursors and library_id are documented in Silo's v2 OpenAPI contract.
// Reads remain sequential; the compare service paces pages and item details.
func (c *Client) LibraryFiles(ctx context.Context) ([]LibraryFile, error) {
	files := []LibraryFile{}
	seen := map[string]int64{}
	parents := map[string]identityTitle{}
	for _, library := range c.connection.Libraries {
		if !slices.Contains(c.connection.SelectedLibraries, library.ID) {
			continue
		}
		kinds := []string{"movie", "episode"}
		switch library.Type {
		case "movies":
			kinds = []string{"movie"}
		case "series":
			kinds = []string{"episode"}
		case "", "mixed":
		default:
			continue
		}
		for _, kind := range kinds {
			query := url.Values{"library_id": {library.ID}, "type": {kind}, "sort": {"title"}}
			cursors := map[string]bool{}
			ids := map[string]bool{}
			for {
				var page struct {
					Items []struct {
						ID string `json:"content_id"`
					} `json:"items"`
					Page *struct {
						Next    string `json:"next_cursor"`
						HasMore *bool  `json:"has_more"`
					} `json:"page"`
				}
				if err := c.requestQuery(ctx, http.MethodGet, "/api/v2/catalog", query, nil, &page); err != nil {
					return nil, err
				}
				if page.Items == nil || page.Page == nil || page.Page.HasMore == nil || (*page.Page.HasMore && (len(page.Items) == 0 || page.Page.Next == "" || cursors[page.Page.Next])) {
					return nil, &Error{Kind: ErrResponse}
				}
				for _, item := range page.Items {
					if item.ID == "" || ids[item.ID] {
						return nil, &Error{Kind: ErrResponse}
					}
					ids[item.ID] = true
					var title identityTitle
					if err := c.requestQuery(ctx, http.MethodGet, "/api/v2/catalog/items/"+url.PathEscape(item.ID), url.Values{"library_id": {library.ID}}, nil, &title); err != nil {
						return nil, err
					}
					parts, err := title.files()
					if err != nil {
						return nil, err
					}
					identity := title
					if kind == "episode" && title.SeriesID != "" {
						parentKey := library.ID + "\x00" + title.SeriesID
						parent, ok := parents[parentKey]
						if !ok {
							if err := c.requestQuery(ctx, http.MethodGet, "/api/v2/catalog/items/"+url.PathEscape(title.SeriesID), url.Values{"library_id": {library.ID}}, nil, &parent); err != nil {
								return nil, err
							}
							parents[parentKey] = parent
						}
						identity = parent
					}
					for _, part := range parts {
						if part.Size < 0 || !path.IsAbs(part.Path) {
							return nil, &Error{Kind: ErrResponse}
						}
						if c.inLibrary(part.Path, library) {
							name := path.Clean(part.Path)
							key := library.ID + "\x00" + name
							if size, exists := seen[key]; exists {
								if size != part.Size {
									return nil, &Error{Kind: ErrResponse}
								}
								continue
							}
							// Multi-episode cards can share one file. Keep its first
							// native identity and store one path/size observation.
							seen[key] = part.Size
							files = append(files, LibraryFile{LibraryID: library.ID, TitleID: item.ID, Series: kind == "episode", Path: name, Size: part.Size, Identities: identity.identities()})
						}
					}
				}
				if !*page.Page.HasMore {
					break
				}
				cursors[page.Page.Next] = true
				query.Set("cursor", page.Page.Next)
			}
		}
	}
	return files, nil
}

type identityTitle struct {
	catalogTitle
	TMDBID   string `json:"tmdb_id"`
	TVDBID   string `json:"tvdb_id"`
	SeriesID string `json:"series_id"`
}

func (t identityTitle) identities() []string {
	var ids []string
	if id, err := strconv.ParseInt(t.TMDBID, 10, 64); err == nil && id > 0 {
		ids = append(ids, "tmdb:"+strconv.FormatInt(id, 10))
	}
	if id, err := strconv.ParseInt(t.TVDBID, 10, 64); err == nil && id > 0 {
		ids = append(ids, "tvdb:"+strconv.FormatInt(id, 10))
	}
	return ids
}

func (c *Client) inLibrary(name string, library store.Library) bool {
	return c.underLibraryRoot(path.Clean(name), library)
}

func (c *Client) underLibraryRoot(name string, library store.Library) bool {
	longest := 0
	for _, root := range library.Paths {
		if path.IsAbs(root) && strings.HasPrefix(name, strings.TrimRight(path.Clean(root), "/")+"/") && len(path.Clean(root)) > longest {
			longest = len(path.Clean(root))
		}
	}
	if longest == 0 {
		return false
	}
	for _, other := range c.connection.Libraries {
		if other.ID == library.ID {
			continue
		}
		for _, root := range other.Paths {
			if path.IsAbs(root) && len(path.Clean(root)) > longest && strings.HasPrefix(name, strings.TrimRight(path.Clean(root), "/")+"/") {
				return false
			}
		}
	}
	return true
}
