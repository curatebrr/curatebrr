// SPDX-License-Identifier: GPL-2.0-or-later

package plex

import (
	"context"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/curatebrr/curatebrr/internal/store"
)

// LibraryFile associates a Plex catalog file with its library and provider identities.
type LibraryFile struct {
	Identities []string
	LibraryID  string
	TitleID    string
	Series     bool
	Path       string
	Size       int64
}

// LibrariesWithTypes resolves connections saved before library types were
// stored. Discovery reads library metadata, never the libraries' media.
func (c *Client) LibrariesWithTypes(ctx context.Context) ([]store.Library, error) {
	libraries := c.connection.Libraries
	for _, library := range libraries {
		if slices.Contains(c.connection.SelectedLibraries, library.ID) && library.Type == "" {
			var err error
			libraries, err = c.Libraries(ctx)
			if err != nil {
				return nil, err
			}
			for _, selected := range c.connection.SelectedLibraries {
				if !slices.ContainsFunc(libraries, func(entry store.Library) bool { return entry.ID == selected && entry.Type != "" }) {
					return nil, &Error{Kind: ErrResponse}
				}
			}
			break
		}
	}
	return libraries, nil
}

// LibraryFiles enumerates each selected movie/show section once, following
// Plex's actual page size. It never reads music or requests a refresh.
func (c *Client) LibraryFiles(ctx context.Context) ([]LibraryFile, []store.PlexGUID, error) {
	libraries, err := c.LibrariesWithTypes(ctx)
	if err != nil {
		return nil, nil, err
	}
	files := []LibraryFile{}
	observed := guidRead{}
	seen := map[string]int64{}
	for _, library := range libraries {
		if !slices.Contains(c.connection.SelectedLibraries, library.ID) {
			continue
		}
		parents := map[string][]string{}
		kind := ""
		switch library.Type {
		case "movie":
			kind = "1"
		case "show":
			kind = "4"
		case "":
			return nil, nil, &Error{Kind: ErrResponse}
		default:
			continue
		}
		if err := c.readMetadata(ctx, "/library/sections/"+url.PathEscape(library.ID)+"/all", url.Values{"type": {kind}, "includeGuids": {"1"}}, func(item metadata) error {
			identities := videoIdentities(item)
			if library.Type == "movie" {
				for _, identity := range identities {
					observed.add(library.ID, identity, item.RatingKey, item.GUID)
				}
			}
			if library.Type == "show" {
				identities = nil
				if item.GrandparentRatingKey != "" {
					var known bool
					identities, known = parents[item.GrandparentRatingKey]
					if !known {
						if err := c.readMetadata(ctx, "/library/metadata/"+url.PathEscape(item.GrandparentRatingKey), url.Values{"includeGuids": {"1"}}, func(parent metadata) error {
							identities = videoIdentities(parent)
							for _, identity := range identities {
								observed.add(library.ID, identity, item.GrandparentRatingKey, parent.GUID)
							}
							return nil
						}); err != nil {
							return err
						}
						parents[item.GrandparentRatingKey] = identities
					}
				}
			}
			parts, err := item.files("")
			if err != nil {
				return err
			}
			for _, part := range parts {
				if part.Size < 0 || !path.IsAbs(part.Path) {
					return &Error{Kind: ErrResponse}
				}
				if inLibrary(part.Path, library, libraries) {
					name := path.Clean(part.Path)
					key := library.ID + "\x00" + name
					if size, exists := seen[key]; exists {
						if size != part.Size {
							return &Error{Kind: ErrResponse}
						}
						continue
					}
					seen[key] = part.Size
					files = append(files, LibraryFile{LibraryID: library.ID, Series: library.Type == "show", Path: name, Size: part.Size, Identities: identities})
				}
			}
			return nil
		}); err != nil {
			return nil, nil, err
		}
	}
	return files, observed.observations, nil
}

func videoIdentities(item metadata) []string {
	var identities []string
	values := make([]string, 0, 1+len(item.GUIDs))
	values = append(values, item.GUID)
	for _, guid := range item.GUIDs {
		values = append(values, guid.ID)
	}
	for _, value := range values {
		provider, id, ok := strings.Cut(value, "://")
		if !ok || (provider != "tmdb" && provider != "tvdb") {
			continue
		}
		if number, err := strconv.ParseInt(id, 10, 64); err == nil && number > 0 {
			identities = append(identities, provider+":"+id)
		}
	}
	return identities
}

func inLibrary(name string, library store.Library, libraries []store.Library) bool {
	longest := 0
	for _, root := range library.Paths {
		if within(name, root) && len(path.Clean(root)) > longest {
			longest = len(path.Clean(root))
		}
	}
	if longest == 0 {
		return false
	}
	for _, other := range libraries {
		if other.ID == library.ID {
			continue
		}
		for _, root := range other.Paths {
			if len(path.Clean(root)) > longest && within(name, root) {
				return false
			}
		}
	}
	return true
}

// MusicLibrary selects the library covering a refreshed folder, recovering
// types for connections saved before migration 0010 without changing the connection.
func (c *Client) MusicLibrary(ctx context.Context, folder string) (store.Library, error) {
	library, err := RefreshLibrary(c.connection, folder)
	if err != nil {
		return store.Library{}, err
	}
	if library.Type == "" {
		selected := *c
		selected.connection.SelectedLibraries = []string{library.ID}
		libraries, err := selected.LibrariesWithTypes(ctx)
		if err != nil {
			return store.Library{}, err
		}
		selected.connection.Libraries = libraries
		library, err = RefreshLibrary(selected.connection, folder)
		if err != nil {
			return store.Library{}, err
		}
	}
	if library.Type != "artist" {
		return store.Library{}, &Error{Kind: ErrOutsideLibrary}
	}
	return library, nil
}
