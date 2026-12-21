// SPDX-License-Identifier: GPL-2.0-or-later

package silo

import (
	"context"
	"path"

	"github.com/curatebrr/curatebrr/internal/store"
)

// ItemLibrary reads only this catalog item. Its versions can span multiple libraries.
func (c *Client) ItemLibrary(ctx context.Context, id string) (store.Library, error) {
	title, err := c.title(ctx, id)
	if err != nil {
		return store.Library{}, err
	}
	folders := title.FolderPaths
	for _, version := range title.Versions {
		if version.Path != "" {
			folders = append(folders, path.Dir(version.Path))
		}
	}
	var match store.Library
	for _, name := range folders {
		if !path.IsAbs(name) {
			return store.Library{}, nil
		}
		folder := path.Clean(name) + "/"
		found := false
		for _, lib := range c.connection.Libraries {
			if !c.underLibraryRoot(folder, lib) {
				continue
			}
			if match.ID != "" && match.ID != lib.ID {
				return store.Library{}, nil
			}
			match = lib
			found = true
		}
		if !found {
			return store.Library{}, nil
		}
	}
	return match, nil
}
