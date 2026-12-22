// SPDX-License-Identifier: GPL-2.0-or-later

package tmdb_test

import (
	"context"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/tmdb"
)

func fixtureClient(t *testing.T, responses map[string]string) *tmdb.Client {
	t.Helper()
	return testClient(transport(func(r *http.Request) (*http.Response, error) {
		path := r.URL.Path
		require.Contains(t, responses, path)
		body := responses[path]
		delete(responses, path)
		switch {
		case strings.HasPrefix(path, "/3/find/"):
			require.Equal(t, "tvdb_id", r.URL.Query().Get("external_source"))
		case strings.HasPrefix(path, "/3/tv/"):
			require.Equal(t, "external_ids", r.URL.Query().Get("append_to_response"))
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
	}))
}

func TestMovieOriginalLanguage(t *testing.T) {
	for _, tt := range []struct {
		name, language, want string
	}{
		{"normalized", `" EN "`, "en"},
		{"Cantonese", `"cn"`, "cn"},
		{"unassigned", `"zz"`, ""},
		{"null", `null`, ""},
		{"blank", `"  "`, ""},
		{"locale", `"en-US"`, ""},
		{"invalid", `"e1"`, ""},
		{"wrong type", `["en"]`, ""},
		{"no language", `"xx"`, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			client := fixtureClient(t, map[string]string{
				"/3/movie/11": `{"id":11,"title":"Star Wars","imdb_id":"tt0076759","release_date":"1977-05-25",
					"spoken_languages":[{"iso_639_1":"en"}],"original_language":` + tt.language + `}`,
			})
			movie, err := client.Movie(t.Context(), 11)
			require.NoError(t, err)
			require.Equal(t, "Star Wars", movie.Title)
			require.Equal(t, tt.want, movie.OriginalLanguage)
		})
	}
}

func TestSeriesOriginalLanguageRequiresBothIdentities(t *testing.T) {
	for _, tt := range []struct {
		name, response, want string
		missing              bool
	}{
		{"exact", `{"id":1399,"name":"Game of Thrones","original_language":" EN ","external_ids":{"id":1399,"tvdb_id":121361,"imdb_id":"tt0944947"}}`, "en", false},
		{"no language", `{"id":1399,"external_ids":{"tvdb_id":121361}}`, "", false},
		{"wrong TMDB", `{"id":1400,"original_language":"fr","external_ids":{"tvdb_id":121361}}`, "", true},
		{"wrong TVDB", `{"id":1399,"original_language":"fr","external_ids":{"tvdb_id":1}}`, "", true},
		{"missing TMDB", `{"original_language":"fr","external_ids":{"tvdb_id":121361}}`, "", true},
		{"missing TVDB", `{"id":1399,"original_language":"fr"}`, "", true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			client := fixtureClient(t, map[string]string{
				"/3/find/121361": `{"tv_results":[{"id":1399,"name":"Game of Thrones","original_language":"fr"}]}`,
				"/3/tv/1399":     tt.response,
			})
			series, err := client.SeriesByTVDB(t.Context(), 121361)
			if tt.missing {
				require.ErrorIs(t, err, tmdb.ErrNotFound)
			} else {
				require.NoError(t, err)
				require.EqualValues(t, 1399, series.ID)
			}
			require.Equal(t, tt.want, series.OriginalLanguage)
		})
	}
}

func TestMovieAndCollectionRequireExactIdentity(t *testing.T) {
	for _, tt := range []struct {
		name string
		id   int64
		body string
	}{
		{"missing", 11, `{}`},
		{"mismatch", 11, `{"id":12,"original_language":"fr"}`},
		{"nonpositive", -1, `{"id":-1,"original_language":"fr"}`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			id := strconv.FormatInt(tt.id, 10)
			client := fixtureClient(t, map[string]string{"/3/movie/" + id: tt.body, "/3/collection/" + id: tt.body})
			_, err := client.Movie(t.Context(), tt.id)
			require.ErrorIs(t, err, tmdb.ErrNotFound)
			_, err = client.Collection(t.Context(), tt.id)
			require.ErrorIs(t, err, tmdb.ErrNotFound)
		})
	}
}

func testClient(rt http.RoundTripper) *tmdb.Client {
	return tmdb.New("secret", rt, func(context.Context) groups.SourceAccess {
		return groups.SourceAccess{Resolution: groups.Resolution{Sources: map[groups.Source]groups.State{groups.TMDBAPI: groups.Ready, groups.TMDBImages: groups.Ready}}}
	})
}
