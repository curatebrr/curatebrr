// SPDX-License-Identifier: GPL-2.0-or-later

package requests

import (
	"context"
	"net/http"
	"sync"

	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
	"github.com/curatebrr/curatebrr/internal/tmdb"
)

type discoveryCard struct {
	TMDBID    int64          `json:"tmdbId"`
	TVDBID    int64          `json:"tvdbId,omitempty"`
	Kind      string         `json:"kind"`
	Title     string         `json:"title"`
	Overview  string         `json:"overview"`
	PosterURL string         `json:"posterUrl,omitempty"`
	ManagedBy []discoveryArr `json:"managedBy"`
	Targets   []discoveryArr `json:"targets"`
	Reason    string         `json:"reason,omitempty"`
}

// discoveryArr names the connection so a card can say where it lives without a second read.
type discoveryArr struct {
	ConnectionID string `json:"connectionId"`
	Name         string `json:"name"`
}

type discoveryRow struct {
	Name     string          `json:"name"`
	Kind     string          `json:"kind"`
	Row      string          `json:"row"`
	Status   string          `json:"status"`
	Reason   string          `json:"reason,omitempty"`
	Cards    []discoveryCard `json:"cards"`
	Source   string          `json:"source,omitempty"`
	Coverage string          `json:"coverage,omitempty"`
	Window   string          `json:"window,omitempty"`
	Albums   []upcomingAlbum `json:"albums,omitempty"`
}

// Discovery shares the request permission decision and never handles typed search.
func (s *Service) Discovery() http.Handler {
	return s.authorize(http.HandlerFunc(s.discover))
}

func (s *Service) discover(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	ctx := r.Context()
	access := s.sources(ctx)
	var albums discoveryRow
	var wg sync.WaitGroup
	if access.AlbumDiscovery {
		wg.Go(func() { albums = s.upcomingAlbums(ctx) })
	}
	rows := []discoveryRow{}
	status := "available"
	if access.VideoDiscovery {
		rows, status = s.videoRows(ctx, access)
	}
	wg.Wait()
	current := s.responseSources(ctx, w, false)
	if !current.VideoDiscovery {
		rows, status = []discoveryRow{}, "available"
	} else if !current.Enabled(groups.TMDBImages) {
		for i := range rows {
			for j := range rows[i].Cards {
				rows[i].Cards[j].PosterURL = ""
			}
		}
	}
	if access.AlbumDiscovery && current.AlbumDiscovery {
		for i := range albums.Albums {
			albums.Albums[i].filterArt(current)
		}
		rows = append(rows, albums)
	}
	respond(w, 200, map[string]any{"status": status, "rows": rows})
}

func (s *Service) videoRows(ctx context.Context, access groups.SourceAccess) ([]discoveryRow, string) {
	rows := []discoveryRow{
		{Name: "Trending movies", Kind: "movie", Row: "trending", Status: "unknown", Cards: []discoveryCard{}},
		{Name: "Trending TV", Kind: "tv", Row: "trending", Status: "unknown", Cards: []discoveryCard{}},
		{Name: "Upcoming movies", Kind: "movie", Row: "upcoming", Status: "unknown", Cards: []discoveryCard{}},
	}
	var wg sync.WaitGroup
	client := s.videoClient(ctx)
	if client == nil {
		for i := range rows {
			rows[i].Reason = "TMDB application credential unavailable"
		}
		return rows, "unavailable"
	}
	var images tmdb.Images
	var imageErr error
	var arrs []arrTitles
	var arrErr error
	wg.Go(func() { images, imageErr = client.Images(ctx) })
	wg.Go(func() { arrs, arrErr = s.readArrTitles(ctx, access) })
	cards := make([][]tmdb.Card, len(rows))
	failures := make([]error, len(rows))
	for i := range rows {
		wg.Go(func() {
			cards[i], failures[i] = client.Row(ctx, rows[i].Kind, rows[i].Row, "1")
			if failures[i] == nil && rows[i].Kind == "tv" {
				mapTVDB(ctx, client, cards[i], &rows[i])
			}
		})
	}
	wg.Wait()
	status := "available"
	for i := range rows {
		row := &rows[i]
		if failures[i] != nil {
			row.Reason = "TMDB discovery unavailable"
			status = "unavailable"
			continue
		}
		row.Status = "available"
		if row.Kind == "movie" {
			for _, card := range cards[i] {
				if card.ID > 0 {
					row.Cards = append(row.Cards, discoveryCard{TMDBID: card.ID, Kind: row.Kind, Title: card.Title, Overview: card.Overview})
				}
			}
		}
		for j := range row.Cards {
			card := &row.Cards[j]
			card.PosterURL = posterURL(images, imageErr, cards[i], card.TMDBID)
			if arrErr != nil {
				card.Reason = "Connection list unavailable"
			}
			offer(card, arrs)
		}
	}
	return rows, status
}

func mapTVDB(ctx context.Context, client *tmdb.Client, cards []tmdb.Card, row *discoveryRow) {
	mapped := make([]discoveryCard, len(cards))
	var wg sync.WaitGroup
	for i, card := range cards {
		if card.ID <= 0 {
			continue
		}
		mapped[i] = discoveryCard{TMDBID: card.ID, Kind: "tv", Title: card.Name, Overview: card.Overview}
		wg.Go(func() {
			id, err := client.TVDB(ctx, card.ID)
			if err != nil || id <= 0 {
				mapped[i].Reason = "TVDB mapping unavailable; this title cannot yet be requested through Sonarr"
				return
			}
			mapped[i].TVDBID = id
		})
	}
	wg.Wait()
	for _, card := range mapped {
		if card.TMDBID > 0 {
			row.Cards = append(row.Cards, card)
		}
	}
}

func posterURL(images tmdb.Images, imageErr error, cards []tmdb.Card, id int64) string {
	if imageErr != nil {
		return ""
	}
	for _, card := range cards {
		if card.ID == id {
			return tmdb.URL(images.Poster, card.PosterPath)
		}
	}
	return ""
}

type arrTitles struct {
	connection store.Connection
	managed    map[int64]bool
}

func (s *Service) readArrTitles(ctx context.Context, access groups.SourceAccess) ([]arrTitles, error) {
	all, err := s.db.Connections(ctx)
	if err != nil {
		s.log.Error().Err(err).Msg("Discovery connection list unavailable")
		return nil, err
	}
	var arrs []arrTitles
	for _, c := range all {
		if (c.Kind == "radarr" || c.Kind == "sonarr") && access.Allows(groups.Requests, c.ID) {
			arrs = append(arrs, arrTitles{connection: c, managed: map[int64]bool{}})
		}
	}
	var wg sync.WaitGroup
	for i := range arrs {
		wg.Go(func() {
			c, key, err := s.db.ConnectionWithCredential(ctx, arrs[i].connection.ID)
			if err != nil {
				s.log.Error().Err(err).Str("connectionId", arrs[i].connection.ID).Msg("Discovery arr credential unavailable")
				return
			}
			var titles []struct {
				TMDBID int64 `json:"tmdbId"`
				TVDBID int64 `json:"tvdbId"`
			}
			endpoint := "/api/v3/movie"
			if c.Kind == "sonarr" {
				endpoint = "/api/v3/series"
			}
			if err := s.exchange(ctx, c, key, "GET", endpoint, nil, nil, &titles); err != nil {
				s.log.Error().Err(err).Str("connectionId", c.ID).Str("endpoint", endpoint).Msg("Discovery arr titles unavailable")
				return
			}
			for _, title := range titles {
				if c.Kind == "radarr" {
					arrs[i].managed[title.TMDBID] = true
				} else {
					arrs[i].managed[title.TVDBID] = true
				}
			}
		})
	}
	wg.Wait()
	return arrs, nil
}

func offer(card *discoveryCard, arrs []arrTitles) {
	card.ManagedBy, card.Targets = []discoveryArr{}, []discoveryArr{}
	kind, name, id := "radarr", "Radarr", card.TMDBID
	if card.Kind == "tv" {
		kind, name, id = "sonarr", "Sonarr", card.TVDBID
	}
	if id <= 0 {
		return
	}
	for _, arr := range arrs {
		if arr.connection.Kind != kind {
			continue
		}
		ref := discoveryArr{ConnectionID: arr.connection.ID, Name: arr.connection.Name}
		if arr.managed[id] {
			card.ManagedBy = append(card.ManagedBy, ref)
		} else {
			card.Targets = append(card.Targets, ref)
		}
	}
	if len(card.ManagedBy) == 0 && len(card.Targets) == 0 && card.Reason == "" {
		card.Reason = "No " + name + " connection to request through"
	}
}
