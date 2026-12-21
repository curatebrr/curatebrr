// SPDX-License-Identifier: GPL-2.0-or-later

// Package tmdb reads video browsing data and exact external identities, never text search.
package tmdb

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/curatebrr/curatebrr/internal/groups"
)

// ErrNotFound reports that TMDB has no title for the requested identity.
var ErrNotFound = errors.New("TMDB title not found")

// Client keeps the application credential on backend requests only.
type Client struct {
	key       string
	transport http.RoundTripper
	sources   func(context.Context) groups.SourceAccess
}

// New constructs the backend client with the application's HTTP transport.
func New(key string, transport http.RoundTripper, sources func(context.Context) groups.SourceAccess) *Client {
	return &Client{key: key, transport: transport, sources: sources}
}

// Card contains public TMDB metadata and an external identity when available.
type Card struct {
	ID           int64  `json:"id"`
	Title        string `json:"title"`
	Name         string `json:"name"`
	Overview     string `json:"overview"`
	PosterPath   string `json:"poster_path"`
	ReleaseDate  string `json:"release_date"`
	FirstAirDate string `json:"first_air_date"`
}

func (c *Client) read(ctx context.Context, endpoint string, query url.Values, result any) error {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if query == nil {
		query = url.Values{}
	}
	query.Set("api_key", c.key)
	r, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://api.themoviedb.org/3"+endpoint+"?"+query.Encode(), nil)
	if err != nil {
		return errors.New("TMDB request unavailable")
	}
	access := c.sources(ctx)
	if !access.Enabled(groups.TMDBAPI) || endpoint == "/configuration" && !access.Enabled(groups.TMDBImages) {
		return errors.New("TMDB source unavailable")
	}
	response, err := c.transport.RoundTrip(r)
	if err != nil {
		return errors.New("TMDB request unavailable")
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode == http.StatusNotFound {
		return ErrNotFound
	}
	if response.StatusCode != http.StatusOK {
		return errors.New("TMDB request unavailable")
	}
	if err := json.NewDecoder(response.Body).Decode(result); err != nil {
		return errors.New("TMDB response unavailable")
	}
	return nil
}

// Row reads one of the three supported lists with upstream language and region defaults.
func (c *Client) Row(ctx context.Context, kind, row, page string) ([]Card, error) {
	endpoint := "/trending/" + kind + "/day"
	if row == "upcoming" {
		endpoint = "/movie/upcoming"
	}
	var response struct {
		Results []Card `json:"results"`
	}
	if err := c.read(ctx, endpoint, url.Values{"page": {page}}, &response); err != nil {
		return nil, err
	}
	if response.Results == nil {
		return nil, errors.New("TMDB list unavailable")
	}
	return response.Results, nil
}

// TVDB translates a TMDB series to its exact TVDB identity.
func (c *Client) TVDB(ctx context.Context, id int64) (int64, error) {
	var response struct {
		TVDBID int64 `json:"tvdb_id"`
	}
	err := c.read(ctx, "/tv/"+strconv.FormatInt(id, 10)+"/external_ids", nil, &response)
	return response.TVDBID, err
}

// Images holds the upstream configuration's secure image URL prefixes. Backdrop is empty when TMDB offers no usable backdrop width.
type Images struct {
	Poster   string
	Backdrop string
}

// Images reads the upstream configuration's secure poster and backdrop URL prefixes.
func (c *Client) Images(ctx context.Context) (Images, error) {
	var response struct {
		Images struct {
			Base      string   `json:"secure_base_url"`
			Posters   []string `json:"poster_sizes"`
			Backdrops []string `json:"backdrop_sizes"`
		} `json:"images"`
	}
	if err := c.read(ctx, "/configuration", nil, &response); err != nil {
		return Images{}, err
	}
	base, err := url.Parse(response.Images.Base)
	if err != nil || base.Scheme != "https" || base.Host != "image.tmdb.org" || base.User != nil || base.RawQuery != "" || base.Fragment != "" || len(response.Images.Posters) == 0 {
		return Images{}, errors.New("TMDB images unavailable")
	}
	prefix := strings.TrimRight(base.String(), "/") + "/"
	size := response.Images.Posters[0]
	for _, candidate := range response.Images.Posters {
		if candidate == "w342" {
			size = candidate
		}
	}
	if _, ok := width(size); !ok && size != "original" {
		return Images{}, errors.New("TMDB images unavailable")
	}
	images := Images{Poster: prefix + size}
	best := 0
	for _, candidate := range response.Images.Backdrops {
		if w, ok := width(candidate); ok && w <= 1280 && w > best {
			best, images.Backdrop = w, prefix+candidate
		}
	}
	return images, nil
}

func width(size string) (int, bool) {
	if !strings.HasPrefix(size, "w") {
		return 0, false
	}
	w, err := strconv.Atoi(strings.TrimPrefix(size, "w"))
	return w, err == nil && w > 0
}

// URL joins a prefix from Images with a TMDB image path, or returns empty when either is unusable.
func URL(prefix, path string) string {
	if prefix == "" || !strings.HasPrefix(path, "/") || strings.ContainsAny(path, "?#\\") || strings.Contains(path, "..") {
		return ""
	}
	return prefix + path
}

// CollectionRef identifies the TMDB franchise a movie belongs to.
type CollectionRef struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

// Collection contains a TMDB franchise and its release-ordered movies.
type Collection struct {
	ID           int64  `json:"id"`
	Name         string `json:"name"`
	PosterPath   string `json:"poster_path"`
	BackdropPath string `json:"backdrop_path"`
	Parts        []Part `json:"parts"`
}

// Part holds the public metadata of one movie in a collection.
type Part struct {
	OriginalLanguage string `json:"original_language"`

	ID          int64  `json:"id"`
	Title       string `json:"title"`
	ReleaseDate string `json:"release_date"`
	PosterPath  string `json:"poster_path"`
}

// UnmarshalJSON keeps a movie requestable when TMDB supplies an invalid language.
func (p *Part) UnmarshalJSON(data []byte) error {
	type fields Part
	var row struct {
		fields
		Language json.RawMessage `json:"original_language"`
	}
	if err := json.Unmarshal(data, &row); err != nil {
		return err
	}
	*p = Part(row.fields)
	p.OriginalLanguage = originalLanguage(row.Language)
	return nil
}

// Collection reads a franchise, omitting invalid parts and placing undated movies last.
func (c *Client) Collection(ctx context.Context, id int64) (Collection, error) {
	var collection Collection
	if err := c.read(ctx, "/collection/"+strconv.FormatInt(id, 10), nil, &collection); err != nil {
		return Collection{}, err
	}
	if collection.ID <= 0 || collection.ID != id {
		return Collection{}, ErrNotFound
	}
	collection.Parts = slices.DeleteFunc(collection.Parts, func(p Part) bool { return p.ID <= 0 })
	slices.SortFunc(collection.Parts, func(a, b Part) int {
		if a.ReleaseDate == "" && b.ReleaseDate != "" {
			return 1
		}
		if b.ReleaseDate == "" && a.ReleaseDate != "" {
			return -1
		}
		return cmp.Or(cmp.Compare(a.ReleaseDate, b.ReleaseDate), cmp.Compare(a.ID, b.ID))
	})
	return collection, nil
}

func originalLanguage(raw json.RawMessage) string {
	var code string
	if len(raw) == 0 || json.Unmarshal(raw, &code) != nil {
		return ""
	}
	code = strings.ToLower(strings.TrimSpace(code))
	if !KnownLanguage(code) {
		return ""
	}
	return code
}

// KnownLanguage reports whether TMDB recognizes a normalized original language code.
func KnownLanguage(code string) bool {
	// TMDB /configuration/languages includes Cantonese (cn) and marks No Language as xx.
	const languages = " aa ab ae af ak am an ar as av ay az ba be bg bi bm bn bo br bs ca ce ch cn co cr cs cu cv cy da " +
		"de dv dz ee el en eo es et eu fa ff fi fj fo fr fy ga gd gl gn gu gv ha he hi ho hr ht hu hy hz " +
		"ia id ie ig ii ik io is it iu ja jv ka kg ki kj kk kl km kn ko kr ks ku kv kw ky la lb lg li ln " +
		"lo lt lu lv mg mh mi mk ml mn mo mr ms mt my na nb nd ne ng nl nn no nr nv ny oc oj om or os pa " +
		"pi pl ps pt qu rm rn ro ru rw sa sc sd se sg sh si sk sl sm sn so sq sr ss st su sv sw ta te tg " +
		"th ti tk tl tn to tr ts tt tw ty ug uk ur uz ve vi vo wa wo xh yi yo za zh zu "
	return len(code) == 2 && strings.Contains(languages, " "+code+" ")
}

// Details holds the title facts a title page shows.
type Details struct {
	OriginalLanguage string

	Collection   *CollectionRef
	ID           int64
	IMDBID       string
	Title        string
	Overview     string
	Tagline      string
	Runtime      int
	Genres       []string
	Score        float64
	Status       string
	Date         string
	Seasons      int
	PosterPath   string
	BackdropPath string
}

type genre struct {
	Name string `json:"name"`
}

func names(genres []genre) []string {
	result := make([]string, 0, len(genres))
	for _, g := range genres {
		if g.Name != "" {
			result = append(result, g.Name)
		}
	}
	return result
}

// Movie reads one movie by its TMDB identity.
func (c *Client) Movie(ctx context.Context, id int64) (Details, error) {
	var m struct {
		Language json.RawMessage `json:"original_language"`

		Collection   *CollectionRef `json:"belongs_to_collection"`
		ID           int64          `json:"id"`
		IMDBID       string         `json:"imdb_id"`
		Title        string         `json:"title"`
		Overview     string         `json:"overview"`
		Tagline      string         `json:"tagline"`
		Runtime      int            `json:"runtime"`
		Genres       []genre        `json:"genres"`
		Score        float64        `json:"vote_average"`
		Status       string         `json:"status"`
		ReleaseDate  string         `json:"release_date"`
		PosterPath   string         `json:"poster_path"`
		BackdropPath string         `json:"backdrop_path"`
	}
	if err := c.read(ctx, "/movie/"+strconv.FormatInt(id, 10), nil, &m); err != nil {
		return Details{}, err
	}
	if m.ID <= 0 || m.ID != id {
		return Details{}, ErrNotFound
	}
	if m.Collection != nil && m.Collection.ID <= 0 {
		m.Collection = nil
	}
	return Details{
		OriginalLanguage: originalLanguage(m.Language),

		Collection: m.Collection,
		ID:         m.ID, IMDBID: m.IMDBID, Title: m.Title, Overview: m.Overview, Tagline: m.Tagline, Runtime: m.Runtime,
		Genres: names(m.Genres), Score: m.Score, Status: m.Status, Date: m.ReleaseDate, PosterPath: m.PosterPath, BackdropPath: m.BackdropPath,
	}, nil
}

// SeriesByTVDB finds a series by its exact TVDB identity and reads its details.
func (c *Client) SeriesByTVDB(ctx context.Context, tvdbID int64) (Details, error) {
	var found struct {
		TV []struct {
			ID int64 `json:"id"`
		} `json:"tv_results"`
	}
	if err := c.read(ctx, "/find/"+strconv.FormatInt(tvdbID, 10), url.Values{"external_source": {"tvdb_id"}}, &found); err != nil {
		return Details{}, err
	}
	for _, result := range found.TV {
		if result.ID <= 0 {
			continue
		}
		details, matched, err := c.series(ctx, result.ID, tvdbID)
		if err != nil || matched {
			return details, err
		}
	}
	return Details{}, ErrNotFound
}

func (c *Client) series(ctx context.Context, id, tvdbID int64) (Details, bool, error) {
	var s struct {
		Language json.RawMessage `json:"original_language"`

		ID           int64   `json:"id"`
		Name         string  `json:"name"`
		Overview     string  `json:"overview"`
		Tagline      string  `json:"tagline"`
		RunTimes     []int   `json:"episode_run_time"`
		Genres       []genre `json:"genres"`
		Score        float64 `json:"vote_average"`
		Status       string  `json:"status"`
		FirstAirDate string  `json:"first_air_date"`
		Seasons      int     `json:"number_of_seasons"`
		PosterPath   string  `json:"poster_path"`
		BackdropPath string  `json:"backdrop_path"`
		External     struct {
			IMDBID string `json:"imdb_id"`
			TVDBID int64  `json:"tvdb_id"`
		} `json:"external_ids"`
	}
	if err := c.read(ctx, "/tv/"+strconv.FormatInt(id, 10), url.Values{"append_to_response": {"external_ids"}}, &s); err != nil {
		return Details{}, false, err
	}
	if s.ID <= 0 || s.ID != id || s.External.TVDBID != tvdbID {
		return Details{}, false, nil
	}
	details := Details{
		OriginalLanguage: originalLanguage(s.Language),

		ID: s.ID, IMDBID: s.External.IMDBID, Title: s.Name, Overview: s.Overview, Tagline: s.Tagline, Genres: names(s.Genres),
		Score: s.Score, Status: s.Status, Date: s.FirstAirDate, Seasons: s.Seasons, PosterPath: s.PosterPath, BackdropPath: s.BackdropPath,
	}
	if len(s.RunTimes) > 0 {
		details.Runtime = s.RunTimes[0]
	}
	return details, true, nil
}
