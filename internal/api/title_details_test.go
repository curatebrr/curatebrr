// SPDX-License-Identifier: GPL-2.0-or-later

package api_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/api"
	"github.com/curatebrr/curatebrr/internal/auth"
	"github.com/curatebrr/curatebrr/internal/connections"
)

type titleDetails struct {
	Status        string   `json:"status"`
	Reason        string   `json:"reason"`
	TMDBID        int64    `json:"tmdbId"`
	IMDBID        string   `json:"imdbId"`
	Title         string   `json:"title"`
	Year          int      `json:"year"`
	Overview      string   `json:"overview"`
	Tagline       string   `json:"tagline"`
	Runtime       int      `json:"runtime"`
	Genres        []string `json:"genres"`
	Score         int      `json:"score"`
	ReleaseStatus string   `json:"releaseStatus"`
	ReleaseDate   string   `json:"releaseDate"`
	Seasons       int      `json:"seasons"`
	PosterURL     string   `json:"posterUrl"`
	BackdropURL   string   `json:"backdropUrl"`
}

func TestReadTitleDetailsFromTMDB(t *testing.T) {
	const movie = `{"id":329865,"imdb_id":"tt2543164","title":"Arrival","tagline":"Why are they here?","overview":"Linguist meets visitors.","runtime":116,"genres":[{"name":"Drama"},{"name":"Science Fiction"}],"vote_average":7.64,"status":"Released","release_date":"2016-11-10","poster_path":"/arrival.jpg","backdrop_path":"/arrival-wide.jpg"}`
	const series = `{"id":77,"name":"Signal lost","tagline":"","overview":"A crew follows a signal.","episode_run_time":[52,48],"genres":[{"name":"Drama"}],"vote_average":8.1,"status":"Returning Series","first_air_date":"2024-03-01","number_of_seasons":3,"poster_path":"/signal.jpg","backdrop_path":"/signal-wide.jpg","external_ids":{"imdb_id":"tt0000077","tvdb_id":1234}}`
	const otherSeries = `{"id":88,"name":"Another show","external_ids":{"imdb_id":"tt0000088","tvdb_id":9999}}`
	const images = `{"images":{"secure_base_url":"https://image.tmdb.org/t/p/","poster_sizes":["w185","w342","original"],"backdrop_sizes":["w300","w780","w1280","original"]}}`
	for _, row := range []struct {
		name, target string
		missingKey   bool
		tmdb         map[string]string
		tmdbStatus   int
		wantCode     int
		want         titleDetails
	}{
		{
			name:   "Movie details",
			target: "/api/requests/details?kind=movie&id=329865",
			tmdb:   map[string]string{"/3/movie/329865": movie, "/3/configuration": images},
			want: titleDetails{
				Status: "available", TMDBID: 329865, IMDBID: "tt2543164", Title: "Arrival", Year: 2016,
				Overview: "Linguist meets visitors.", Tagline: "Why are they here?", Runtime: 116,
				Genres: []string{"Drama", "Science Fiction"}, Score: 76, ReleaseStatus: "Released", ReleaseDate: "2016-11-10",
				PosterURL: "https://image.tmdb.org/t/p/w342/arrival.jpg", BackdropURL: "https://image.tmdb.org/t/p/w1280/arrival-wide.jpg",
			},
		},
		{
			name:   "TV found by its TVDB id",
			target: "/api/requests/details?kind=tv&id=1234",
			tmdb:   map[string]string{"/3/find/1234": `{"tv_results":[{"id":77}]}`, "/3/tv/77": series, "/3/configuration": images},
			want: titleDetails{
				Status: "available", TMDBID: 77, IMDBID: "tt0000077", Title: "Signal lost", Year: 2024,
				Overview: "A crew follows a signal.", Runtime: 52, Genres: []string{"Drama"}, Score: 81,
				ReleaseStatus: "Returning Series", ReleaseDate: "2024-03-01", Seasons: 3,
				PosterURL: "https://image.tmdb.org/t/p/w342/signal.jpg", BackdropURL: "https://image.tmdb.org/t/p/w1280/signal-wide.jpg",
			},
		},
		{
			name:       "No application credential",
			target:     "/api/requests/details?kind=movie&id=329865",
			missingKey: true,
			want:       titleDetails{Status: "unavailable"},
		},
		{
			name:       "TMDB fails",
			target:     "/api/requests/details?kind=movie&id=329865",
			tmdbStatus: http.StatusServiceUnavailable,
			want:       titleDetails{Status: "unavailable"},
		},
		{
			name:   "No TMDB movie",
			target: "/api/requests/details?kind=movie&id=329865",
			tmdb:   map[string]string{"/3/configuration": images},
			want:   titleDetails{Status: "unavailable"},
		},
		{
			name:   "Several TMDB series for one TVDB id picks the exact match",
			target: "/api/requests/details?kind=tv&id=1234",
			tmdb:   map[string]string{"/3/find/1234": `{"tv_results":[{"id":88},{"id":77}]}`, "/3/tv/88": otherSeries, "/3/tv/77": series, "/3/configuration": images},
			want: titleDetails{
				Status: "available", TMDBID: 77, IMDBID: "tt0000077", Title: "Signal lost", Year: 2024,
				Overview: "A crew follows a signal.", Runtime: 52, Genres: []string{"Drama"}, Score: 81,
				ReleaseStatus: "Returning Series", ReleaseDate: "2024-03-01", Seasons: 3,
				PosterURL: "https://image.tmdb.org/t/p/w342/signal.jpg", BackdropURL: "https://image.tmdb.org/t/p/w1280/signal-wide.jpg",
			},
		},
		{
			name:   "TMDB series with a different TVDB id",
			target: "/api/requests/details?kind=tv&id=1234",
			tmdb:   map[string]string{"/3/find/1234": `{"tv_results":[{"id":88}]}`, "/3/tv/88": otherSeries, "/3/configuration": images},
			want:   titleDetails{Status: "unavailable"},
		},
		{
			name:   "No TMDB series for the TVDB id",
			target: "/api/requests/details?kind=tv&id=1234",
			tmdb:   map[string]string{"/3/find/1234": `{"tv_results":[]}`, "/3/configuration": images},
			want:   titleDetails{Status: "unavailable"},
		},
		{
			name:   "Image host outside TMDB",
			target: "/api/requests/details?kind=movie&id=329865",
			tmdb: map[string]string{
				"/3/movie/329865":  movie,
				"/3/configuration": `{"images":{"secure_base_url":"https://images.example/t/p/","poster_sizes":["w342"],"backdrop_sizes":["w1280"]}}`,
			},
			want: titleDetails{
				Status: "available", TMDBID: 329865, IMDBID: "tt2543164", Title: "Arrival", Year: 2016,
				Overview: "Linguist meets visitors.", Tagline: "Why are they here?", Runtime: 116,
				Genres: []string{"Drama", "Science Fiction"}, Score: 76, ReleaseStatus: "Released", ReleaseDate: "2016-11-10",
			},
		},
		{
			name:   "Unsafe image paths",
			target: "/api/requests/details?kind=movie&id=329865",
			tmdb: map[string]string{
				"/3/movie/329865":  `{"id":329865,"title":"Arrival","poster_path":"/../secret.jpg","backdrop_path":"/wide.jpg?x=1"}`,
				"/3/configuration": images,
			},
			want: titleDetails{Status: "available", TMDBID: 329865, Title: "Arrival", Genres: []string{}},
		},
		{
			name:   "Largest backdrop under w1280",
			target: "/api/requests/details?kind=movie&id=329865",
			tmdb: map[string]string{
				"/3/movie/329865":  `{"id":329865,"title":"Arrival","backdrop_path":"/wide.jpg"}`,
				"/3/configuration": `{"images":{"secure_base_url":"https://image.tmdb.org/t/p/","poster_sizes":["w342"],"backdrop_sizes":["w300","w780","w1920","original"]}}`,
			},
			want: titleDetails{Status: "available", TMDBID: 329865, Title: "Arrival", Genres: []string{}, BackdropURL: "https://image.tmdb.org/t/p/w780/wide.jpg"},
		},
		{
			name:   "Backdrop sizes without a usable width",
			target: "/api/requests/details?kind=movie&id=329865",
			tmdb: map[string]string{
				"/3/movie/329865":  movie,
				"/3/configuration": `{"images":{"secure_base_url":"https://image.tmdb.org/t/p/","poster_sizes":["w342"],"backdrop_sizes":["original"]}}`,
			},
			want: titleDetails{
				Status: "available", TMDBID: 329865, IMDBID: "tt2543164", Title: "Arrival", Year: 2016,
				Overview: "Linguist meets visitors.", Tagline: "Why are they here?", Runtime: 116,
				Genres: []string{"Drama", "Science Fiction"}, Score: 76, ReleaseStatus: "Released", ReleaseDate: "2016-11-10",
				PosterURL: "https://image.tmdb.org/t/p/w342/arrival.jpg",
			},
		},
		{name: "Unknown kind", target: "/api/requests/details?kind=album&id=1", wantCode: http.StatusBadRequest},
		{name: "Missing id", target: "/api/requests/details?kind=movie", wantCode: http.StatusBadRequest},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newMovieAPI(t, requestTransport(func(r *http.Request) (*http.Response, error) {
				if r.URL.Host != "api.themoviedb.org" {
					t.Errorf("title details must not read %s", r.URL)
					return radarrResponse(404, `{}`), nil
				}
				assert.Equal(t, "fixture-tmdb-key", r.URL.Query().Get("api_key"))
				switch r.URL.Path {
				case "/3/find/1234":
					assert.Equal(t, "tvdb_id", r.URL.Query().Get("external_source"))
				case "/3/tv/77", "/3/tv/88":
					assert.Equal(t, "external_ids", r.URL.Query().Get("append_to_response"))
				}
				if row.tmdbStatus != 0 {
					return radarrResponse(row.tmdbStatus, `{}`), nil
				}
				body, ok := row.tmdb[r.URL.Path]
				if !ok {
					return radarrResponse(404, `{"status_code":34}`), nil
				}
				return radarrResponse(200, body), nil
			}))
			if !row.missingKey {
				require.NoError(t, f.db.SaveTMDBKey(t.Context(), "fixture-tmdb-key"))
			}
			var err error
			f.router, err = api.NewRouter(auth.New(f.db, false), connections.New(f.db, nil, zerolog.Nop()), api.WithRequests(f.requests.Routes()))
			require.NoError(t, err)
			w := f.call("GET", row.target, nil, true)
			require.NotContains(t, w.Body.String(), "fixture-tmdb-key")
			want := row.wantCode
			if want == 0 {
				want = http.StatusOK
			}
			require.Equal(t, want, w.Code, w.Body.String())
			if want != http.StatusOK {
				return
			}
			var got titleDetails
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &got))
			if row.want.Status == "unavailable" {
				require.NotEmpty(t, got.Reason, "an unavailable title says why")
				got.Reason = ""
			}
			require.Equal(t, row.want, got)
		})
	}
}
