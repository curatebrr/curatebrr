// SPDX-License-Identifier: GPL-2.0-or-later

package mediafile_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/mediafile"
)

func TestLookupRequiresUniqueFreshSourceForEachPath(t *testing.T) {
	const (
		primary   = "/movies/A.mkv"
		alternate = "/movies/B.mkv"
		movie     = `{"Id":"7","ServerId":"server","IsFolder":false,"Type":"Movie","Path":"/movies/A.mkv","MediaSources":[{"Path":"/movies/A.mkv","Size":1},{"Path":"/movies/B.mkv","Size":2}]}`
	)
	for _, tc := range []struct {
		name, detail  string
		overlap, fail bool
	}{
		{"fresh alternate", strings.Replace(movie, `"Size":2`, `"Size":3`, 1), false, false},
		{"alternate disappeared", strings.Replace(movie, alternate, "/movies/C.mkv", 1), false, true},
		{"ambiguous source", strings.Replace(movie, primary, alternate, 2), false, true},
		{"item ID was reused for a folder", strings.Replace(movie, "false", "true", 1), false, true},
		{"another selected library covers the same file", movie, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			catalog := mediafile.Catalog{
				ServerID: "server", Views: map[string]string{"one": "1", "two": "2"},
				ValidID: func(id string) bool { return id != "" }, Invalid: errors.New("invalid response"), Items: "Items",
				Read: func(_ context.Context, endpoint string, q url.Values, target any) error {
					if endpoint == "Items/7" {
						return json.Unmarshal([]byte(tc.detail), target)
					}
					require.Equal(t, "Items", endpoint)
					switch q.Get("ParentId") {
					case "1":
						return json.Unmarshal([]byte(`{"TotalRecordCount":1,"Items":[`+movie+`]}`), target)
					case "2":
						return json.Unmarshal([]byte(`{"TotalRecordCount":1,"Items":[{"Id":"8","ServerId":"server","IsFolder":true,"Path":"/movies","Type":"Folder"}]}`), target)
					default:
						return json.Unmarshal([]byte(`{"TotalRecordCount":0,"Items":[]}`), target)
					}
				},
			}
			selected := []string{"one"}
			if tc.overlap {
				selected = append(selected, "two")
			}
			got, err := catalog.Lookup(t.Context(), selected, []string{alternate, primary, alternate, "/movies/C.mkv"})
			if tc.fail {
				require.ErrorIs(t, err, catalog.Invalid)
				require.Nil(t, got)
				return
			}
			require.NoError(t, err)
			require.Equal(t, []mediafile.Match{
				{LibraryID: "one", Path: alternate, ItemID: "7", Size: 3},
				{LibraryID: "one", Path: primary, ItemID: "7", Size: 1},
			}, got)
		})
	}
}
