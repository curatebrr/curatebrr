// SPDX-License-Identifier: GPL-2.0-or-later

// Package mediafile matches mapped files within selected Jellyfin and Emby views.
package mediafile

import (
	"encoding/json"
	"errors"
	"net/url"
	"path"
	"strings"
)

// Match has no ItemID for an unindexed file and zero Size for an unknown size.
type Match struct {
	LibraryID, Path, ItemID string
	Size                    int64
}

// RefreshQuery requests missing metadata and images for one indexed leaf.
func RefreshQuery() url.Values {
	return url.Values{
		"Recursive":           {"false"},
		"MetadataRefreshMode": {"FullRefresh"},
		"ImageRefreshMode":    {"FullRefresh"},
		"ReplaceAllMetadata":  {"false"},
		"ReplaceAllImages":    {"false"},
		"RegenerateTrickplay": {"false"},
	}
}

func validPath(name string) bool {
	return path.IsAbs(name) && name != "/" && path.Clean(name) == name && !strings.ContainsRune(name, 0)
}

// ModifiedBody encodes exact file notifications for Library/Media/Updated.
func ModifiedBody(paths []string) ([]byte, error) {
	type update struct{ Path, UpdateType string }
	if len(paths) == 0 {
		return nil, errors.New("missing media paths")
	}
	updates := make([]update, len(paths))
	for i, name := range paths {
		if !validPath(name) {
			return nil, errors.New("invalid media path")
		}
		updates[i] = update{Path: name, UpdateType: "Modified"}
	}
	return json.Marshal(struct{ Updates []update }{updates})
}
