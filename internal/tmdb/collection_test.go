// SPDX-License-Identifier: GPL-2.0-or-later

package tmdb_test

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/tmdb"
)

type transport func(*http.Request) (*http.Response, error)

func (f transport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestCollectionReleaseOrder(t *testing.T) {
	client := tmdb.New("secret", transport(func(r *http.Request) (*http.Response, error) {
		require.Equal(t, "/3/collection/10", r.URL.Path)
		require.Equal(t, "secret", r.URL.Query().Get("api_key"))
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"id":10,"name":"Collection","poster_path":"/poster.jpg","backdrop_path":"/backdrop.jpg","parts":[{"id":9},{"id":3,"release_date":"2020-01-01"},{"id":1,"release_date":"2000-01-01"},{"id":2,"release_date":"2020-01-01"},{"id":8},{"id":0},{"id":-1}]}`))}, nil
	}))
	collection, err := client.Collection(t.Context(), 10)
	require.NoError(t, err)
	require.Equal(t, "/poster.jpg", collection.PosterPath)
	require.Equal(t, "/backdrop.jpg", collection.BackdropPath)
	ids := make([]int64, 0, len(collection.Parts))
	for _, part := range collection.Parts {
		ids = append(ids, part.ID)
	}
	require.Equal(t, []int64{1, 2, 3, 8, 9}, ids)
}

func TestMovieCollectionPresence(t *testing.T) {
	for _, value := range []string{`null`, `{"id":0}`, `{"id":-1}`, `{"id":10,"name":"Collection"}`} {
		t.Run(value, func(t *testing.T) {
			client := tmdb.New("secret", transport(func(*http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"id":1,"belongs_to_collection":` + value + `}`))}, nil
			}))
			details, err := client.Movie(t.Context(), 1)
			require.NoError(t, err)
			require.Empty(t, details.OriginalLanguage)
			if strings.Contains(value, `"id":10`) {
				require.NotNil(t, details.Collection)
				require.EqualValues(t, 10, details.Collection.ID)
			} else {
				require.Nil(t, details.Collection)
			}
		})
	}
	client := tmdb.New("secret", transport(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 404, Body: io.NopCloser(strings.NewReader(`{}`))}, nil
	}))
	_, err := client.Collection(t.Context(), 10)
	require.ErrorIs(t, err, tmdb.ErrNotFound)
}

func TestCollectionOriginalLanguagePerMovie(t *testing.T) {
	client := fixtureClient(t, map[string]string{
		"/3/collection/10": `{"id":10,"name":"Star Wars Collection","original_language":"en","parts":[
			{"id":1891,"media_type":"movie","release_date":"1980-05-17","original_language":" JA "},
			{"id":11,"media_type":"movie","release_date":"1977-05-25","original_language":"en"},
			{"id":1892,"media_type":"movie","release_date":"1983-05-25"},
			{"id":1893,"media_type":"movie","original_language":false}
		]}`,
	})
	collection, err := client.Collection(t.Context(), 10)
	require.NoError(t, err)
	require.Equal(t, []tmdb.Part{
		{ID: 11, ReleaseDate: "1977-05-25", OriginalLanguage: "en"},
		{ID: 1891, ReleaseDate: "1980-05-17", OriginalLanguage: "ja"},
		{ID: 1892, ReleaseDate: "1983-05-25"},
		{ID: 1893},
	}, collection.Parts)
}
