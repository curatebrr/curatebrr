// SPDX-License-Identifier: GPL-2.0-or-later

package api_test

import (
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/api"
	"github.com/curatebrr/curatebrr/internal/auth"
	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
)

func chooseSources(t *testing.T, db *store.Store, enabled ...groups.Source) {
	t.Helper()
	snap, err := db.GroupSettings(t.Context(), groups.Providers{})
	require.NoError(t, err)
	next := snap.Settings
	for source := range next.Sources {
		next.Sources[source] = false
	}
	for _, source := range enabled {
		next.Sources[source] = true
	}
	require.NoError(t, db.SaveGroupSettings(t.Context(), snap, next))
}

func TestIndependentDiscoverySources(t *testing.T) {
	var tmdb, config, calendar atomic.Int32
	f := newMovieAPI(t, requestTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host == "api.themoviedb.org" {
			tmdb.Add(1)
		}
		switch r.URL.Path {
		case "/3/configuration":
			config.Add(1)
			return radarrResponse(200, `{"images":{"secure_base_url":"https://image.tmdb.org/t/p/","poster_sizes":["w342"]}}`), nil
		case "/3/trending/movie/day", "/3/movie/upcoming":
			return radarrResponse(200, `{"results":[{"id":12,"title":"Arrival","poster_path":"/film.jpg"}]}`), nil
		case "/3/trending/tv/day":
			return radarrResponse(200, `{"results":[]}`), nil
		case "/3/movie/12":
			return radarrResponse(200, `{"id":12,"title":"Arrival","poster_path":"/film.jpg"}`), nil
		case "/api/v1/calendar":
			calendar.Add(1)
			return radarrResponse(200, `[{"id":1,"title":"Record","posterUrl":"https://coverartarchive.org/release/a","artist":{"artistName":"Artist","posterUrl":"https://unknown.invalid/a"}}]`), nil
		case "/base/api/v3/movie":
			return radarrResponse(200, "[]"), nil
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
			return radarrResponse(500, "{}"), nil
		}
	}))
	ctx := t.Context()
	require.NoError(t, f.db.SaveTMDBKey(ctx, "configured"))
	music, err := f.db.CreateConnection(ctx, store.Connection{Uses: &groups.Uses{Requests: true}, Kind: "lidarr", Name: "Music", URL: "http://lidarr.invalid"}, "music")
	require.NoError(t, err)
	f.router, err = api.NewRouter(auth.New(f.db, false), nil, api.WithRequests(f.requests.Routes()), api.WithDiscover(f.requests.Discovery()))
	require.NoError(t, err)
	for _, tt := range []struct {
		name                 string
		sources              []groups.Source
		video, images, album bool
	}{
		{"album only", nil, false, false, true},
		{"enabled metadata", []groups.Source{groups.TMDBAPI}, true, false, true},
		{"enabled metadata and images", []groups.Source{groups.TMDBAPI, groups.TMDBImages}, true, true, true},
		{"movie only", []groups.Source{groups.TMDBAPI}, true, false, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if !tt.album {
				require.NoError(t, f.db.DeleteConnection(ctx, music.ID))
			}
			chooseSources(t, f.db, tt.sources...)
			tmdb.Store(0)
			calendar.Store(0)
			config.Store(0)
			result := f.call("GET", "/api/discover", nil, true)
			require.Equal(t, 200, result.Code, result.Body.String())
			body := result.Body.String()
			require.Equal(t, tt.video, strings.Contains(body, "Arrival"), body)
			require.Equal(t, tt.album, strings.Contains(body, "Record"), body)
			require.Equal(t, tt.images, strings.Contains(body, "image.tmdb.org"), body)
			require.NotContains(t, body, "coverartarchive.org")
			require.NotContains(t, body, "unknown.invalid")
			detail := f.call("GET", "/api/requests/details?kind=movie&id=12", nil, true)
			require.Equal(t, tt.video, strings.Contains(detail.Body.String(), "Arrival"), detail.Body.String())
			require.Equal(t, tt.images, strings.Contains(detail.Body.String(), "image.tmdb.org"))
			require.Equal(t, tt.images, config.Load() > 0)
			require.Equal(t, tt.video, tmdb.Load() > 0)
			require.Equal(t, tt.album, calendar.Load() > 0)
		})
	}
}

func TestLookupAndSavedPostersFollowCurrentSources(t *testing.T) {
	ctx := t.Context()
	const movie = `{"tmdbId":42,"title":"Snow","images":[{"coverType":"poster","remoteUrl":"https://image.tmdb.org/snow.jpg"}]}`
	const series = `{"tvdbId":23,"title":"Show","posterUrl":"https://artworks.thetvdb.com/show.jpg"}`
	const artist = `{"artistName":"Artist","foreignArtistId":"band","posterUrl":"https://other.invalid/band.jpg"}`
	const album = `{"title":"Record","foreignAlbumId":"record","posterUrl":"https://coverartarchive.org/release/a","artist":` + artist + `}`
	f := newMovieAPI(t, requestTransport(func(r *http.Request) (*http.Response, error) {
		switch r.URL.Path {
		case "/base/api/v3/movie/lookup":
			return radarrResponse(200, "["+movie+"]"), nil
		case "/api/v3/series/lookup":
			return radarrResponse(200, "["+series+"]"), nil
		case "/api/v1/artist/lookup":
			return radarrResponse(200, "["+artist+"]"), nil
		case "/api/v1/album/lookup":
			return radarrResponse(200, "["+album+"]"), nil
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
			return radarrResponse(500, "{}"), nil
		}
	}))
	tv, err := f.db.CreateConnection(ctx, store.Connection{Uses: &groups.Uses{Requests: true}, Kind: "sonarr", Name: "TV", URL: "http://sonarr.invalid"}, "tv")
	require.NoError(t, err)
	music, err := f.db.CreateConnection(ctx, store.Connection{Uses: &groups.Uses{Requests: true}, Kind: "lidarr", Name: "Music", URL: "http://lidarr.invalid"}, "music")
	require.NoError(t, err)
	m, _, err := f.db.BeginMovieRequest(ctx, store.MovieRequest{OwnerID: "owner", ConnectionID: f.connection.ID, ArrGeneration: f.connection.ArrGeneration, TMDBID: 42})
	require.NoError(t, err)
	m.Movie = []byte(movie)
	_, err = f.db.SaveMovieRequest(ctx, m)
	require.NoError(t, err)
	show, err := f.db.BeginSeriesRequest(ctx, store.SeriesRequest{OwnerID: "owner", ConnectionID: tv.ID, ArrGeneration: tv.ArrGeneration, TVDBID: 23})
	require.NoError(t, err)
	show.Series = []byte(series)
	_, err = f.db.SaveSeriesRequest(ctx, show)
	require.NoError(t, err)
	release, err := f.db.BeginMusicRequest(ctx, store.MusicRequest{OwnerID: "owner", ConnectionID: music.ID, ArrGeneration: music.ArrGeneration, ArtistMbid: "band", ReleaseGroupID: "record"})
	require.NoError(t, err)
	release.Artist, release.Album = []byte(artist), []byte(album)
	_, err = f.db.SaveMusicRequest(ctx, release)
	require.NoError(t, err)
	sources := map[groups.Source]string{groups.TMDBImages: "image.tmdb.org", groups.TVDBImages: "artworks.thetvdb.com", groups.CoverArtArchive: "coverartarchive.org", groups.RemotePosters: "other.invalid"}
	for source := range sources {
		t.Run(string(source), func(t *testing.T) {
			chooseSources(t, f.db, source)
			f.restart()
			get := func(path string) string {
				w := f.call("GET", "/api/requests"+path, nil, true)
				require.Equal(t, 200, w.Code, w.Body.String())
				return w.Body.String()
			}
			saved := get("")
			var lookup strings.Builder
			for _, c := range []store.Connection{f.connection, tv, music} {
				lookup.WriteString(get("/search?term=music&connectionId=" + c.ID))
			}
			for _, body := range []string{saved, lookup.String()} {
				for other, host := range sources {
					require.Equal(t, source == other, strings.Contains(body, host), body)
				}
			}
		})
	}
}

func TestMusicBrainzOptOut(t *testing.T) {
	var calls int
	f := newMovieAPI(t, requestTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host == "musicbrainz.org" {
			calls++
			return radarrResponse(200, `{"release-groups":[]}`), nil
		}
		if strings.HasSuffix(r.URL.Path, "/artist/lookup") {
			return radarrResponse(200, `[{"artistName":"Artist","foreignArtistId":"band"}]`), nil
		}
		return radarrResponse(200, "[]"), nil
	}))
	c, err := f.db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Requests: true}, Kind: "lidarr", Name: "Music", URL: "http://lidarr.invalid"}, "music")
	require.NoError(t, err)
	search := "/api/requests/search?connectionId=" + c.ID + "&term="
	chooseSources(t, f.db)
	w := f.call("GET", search+"Artist", nil, true)
	require.Equal(t, 200, w.Code)
	require.Contains(t, w.Body.String(), "Artist")
	require.NotContains(t, w.Body.String(), "musicbrainz")
	w = f.call("GET", search+"https://musicbrainz.org/release/"+musicReleaseID, nil, true)
	require.NotEqual(t, 200, w.Code)
	require.Zero(t, calls)
	chooseSources(t, f.db, groups.MusicBrainz)
	w = f.call("GET", search+"Artist", nil, true)
	require.Equal(t, 200, w.Code)
	require.Equal(t, 1, calls)
}

func TestRoutingWithoutTMDBUsesArrFallback(t *testing.T) {
	f := newMovieRouting(t)
	require.Equal(t, f.second.ID, f.previewRoute(f.input).ConnectionID)
	chooseSources(t, f.db)
	require.Equal(t, f.connection.ID, f.previewRoute(f.input).ConnectionID)
	w := f.call("GET", "/api/requests/collection?connectionId="+f.connection.ID+"&id=1", nil, true)
	require.Equal(t, 200, w.Code)
	require.Contains(t, w.Body.String(), `"status":"unavailable"`)
}

func TestOptOutWhileDetailsAreInFlight(t *testing.T) {
	configured := make(chan struct{})
	resume := make(chan struct{})
	f := newMovieAPI(t, requestTransport(func(r *http.Request) (*http.Response, error) {
		switch r.URL.Path {
		case "/3/configuration":
			close(configured)
			return radarrResponse(200, `{"images":{"secure_base_url":"https://image.tmdb.org/t/p/","poster_sizes":["w342"],"backdrop_sizes":["w1280"]}}`), nil
		case "/3/movie/12":
			<-resume
			return radarrResponse(200, `{"id":12,"title":"Arrival","poster_path":"/film.jpg","backdrop_path":"/banner.jpg"}`), nil
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
			return radarrResponse(500, "{}"), nil
		}
	}))
	require.NoError(t, f.db.SaveTMDBKey(t.Context(), "configured"))
	chooseSources(t, f.db, groups.TMDBAPI, groups.TMDBImages)
	done := make(chan struct{})
	go func() {
		defer close(done)
		w := f.call("GET", "/api/requests/details?kind=movie&id=12", nil, true)
		if w.Code != 200 || !strings.Contains(w.Body.String(), "Arrival") || strings.Contains(w.Body.String(), "image.tmdb.org") || w.Header().Get("Curatebrr-Sources") != "selected,tmdbApi" {
			t.Errorf("expected metadata alone, got %d %s %s", w.Code, w.Header(), w.Body.String())
		}
	}()
	<-configured
	chooseSources(t, f.db, groups.TMDBAPI)
	close(resume)
	<-done
}

func TestFanartReadinessAcrossRestart(t *testing.T) {
	const poster = "https://assets.fanart.tv/movie/snow.jpg"
	f := newMovieAPI(t, requestTransport(func(r *http.Request) (*http.Response, error) {
		require.Equal(t, "/base/api/v3/movie/lookup", r.URL.Path)
		return radarrResponse(200, `[{"tmdbId":42,"title":"Snow","posterUrl":"`+poster+`"}]`), nil
	}))
	for _, tt := range []struct {
		name                   string
		key, selected, visible bool
	}{
		{"missing key", false, true, false},
		{"configured", true, true, true},
		{"opted out with key", true, false, false},
		{"key removed", false, true, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if tt.selected {
				chooseSources(t, f.db, groups.Fanart, groups.RemotePosters)
			} else {
				chooseSources(t, f.db, groups.RemotePosters)
			}
			f.restart(store.WithProviders(groups.Providers{Fanart: tt.key}))
			w := f.call("GET", "/api/requests/search?term=Snow&connectionId="+f.connection.ID, nil, true)
			require.Equal(t, 200, w.Code, w.Body.String())
			require.Contains(t, w.Body.String(), "Snow")
			require.Equal(t, tt.visible, strings.Contains(w.Header().Get("Curatebrr-Sources"), "fanart"))
			require.Equal(t, tt.visible, strings.Contains(w.Body.String(), poster))
		})
	}
}
