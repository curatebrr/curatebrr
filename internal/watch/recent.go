// SPDX-License-Identifier: GPL-2.0-or-later

package watch

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/curatebrr/curatebrr/internal/plex"
	"github.com/curatebrr/curatebrr/internal/silo"
	"github.com/curatebrr/curatebrr/internal/store"
)

const recentLimit = 20

// Addition is a movie, episode or album and the servers reporting it.
type Addition struct {
	ID            string     `json:"id"`
	MediaType     string     `json:"mediaType"`
	Title         *string    `json:"title"`
	SeriesTitle   *string    `json:"seriesTitle"`
	Artist        *string    `json:"artist"`
	TMDBID        *int64     `json:"tmdbId"`
	TVDBID        *int64     `json:"tvdbId"`
	SeasonNumber  *int64     `json:"seasonNumber"`
	EpisodeNumber *int64     `json:"episodeNumber"`
	AddedAt       *time.Time `json:"addedAt"`
	Servers       []string   `json:"servers"`
}

type recentPage struct {
	items    []Addition
	err      error
	server   string
	serverID string
	library  string
	kind     string
	full     bool
	plex     *plex.Client
	series   map[string]string
	silo     *silo.Client
}

// RecentlyAdded merges one page per selected library and media type. A failed page leaves the others visible.
func (s *Service) RecentlyAdded(ctx context.Context, filter string) ([]Addition, []string, error) {
	connections, err := s.db.Connections(ctx)
	if err != nil {
		return nil, nil, err
	}
	rt, err := s.db.Runtime(ctx)
	if err != nil {
		return nil, nil, err
	}
	var pages []*recentPage
	var wg sync.WaitGroup
	for _, source := range connections {
		if (source.Kind != "plex" && source.Kind != "silo") || rt.Chosen && !rt.Resolution.RecentlyAdded[source.ID] {
			continue
		}
		c, key, err := s.db.ConnectionWithCredential(ctx, source.ID)
		if err != nil {
			pages = append(pages, &recentPage{server: source.Kind, err: err})
			continue
		}
		for _, library := range c.Libraries {
			if !slices.Contains(c.SelectedLibraries, library.ID) {
				continue
			}
			for _, kind := range recentTypes(c.Kind, library.Type) {
				if filter != "" && kind != "" && kind != filter {
					continue
				}
				page := &recentPage{server: c.Kind, serverID: c.ID, library: library.ID, kind: cmp.Or(kind, filter)}
				pages = append(pages, page)
				wg.Go(func() {
					if c.Kind == "plex" {
						page.items, page.err = s.plexAdditions(ctx, c, key, page)
					} else {
						page.items, page.err = s.siloAdditions(ctx, c, key, page)
					}
				})
			}
		}
	}
	wg.Wait()
	var items []Addition
	var unavailable []string
	for _, page := range pages {
		if page.err != nil {
			s.log.Warn().Err(page.err).Str("server", page.server).Msg("Recently added library unavailable")
			if !slices.Contains(unavailable, page.server) {
				unavailable = append(unavailable, page.server)
			}
			continue
		}
		items = append(items, page.items...)
	}
	merged := mergeAdditions(items)
	s.completeServerMarks(ctx, merged, pages)
	current, err := s.db.Runtime(ctx)
	if err != nil {
		return nil, nil, err
	}
	if current.Chosen && (!rt.Chosen || !maps.Equal(rt.Resolution.RecentlyAdded, current.Resolution.RecentlyAdded)) {
		return nil, nil, store.ErrPaused
	}
	return merged, unavailable, nil
}

func (s *Service) completeServerMarks(ctx context.Context, items []Addition, pages []*recentPage) {
	for i := range items {
		item := &items[i]
		if len(item.Servers) != 1 || item.videoID() == "" {
			continue
		}
		candidates, guid, err := s.otherPages(ctx, *item, pages)
		if err != nil {
			s.log.Warn().Err(err).Str("item", item.ID).Msg("Reading Plex title identity failed")
			continue
		}
		if len(candidates) == 0 {
			continue
		}
		page := candidates[0]
		var found bool
		if page.silo != nil {
			found, err = page.silo.HasVideo(ctx, item.MediaType+"-"+strings.ReplaceAll(item.ID, ":", "-"))
		} else {
			found, err = s.onPlex(ctx, candidates, *item, guid)
		}
		if err != nil {
			s.log.Warn().Err(err).Str("server", page.server).Str("item", item.ID).Msg("Checking addition availability failed")
		} else if found {
			item.Servers = append(item.Servers, page.server)
		}
	}
}

func (s *Service) otherPages(ctx context.Context, item Addition, pages []*recentPage) ([]*recentPage, string, error) {
	var candidates []*recentPage
	for _, page := range pages {
		if page.err != nil || !page.full || page.server == item.Servers[0] || (page.kind != "" && page.kind != item.MediaType) {
			continue
		}
		if page.silo != nil {
			return []*recentPage{page}, "", nil
		}
		identity := item.ID
		if item.TVDBID != nil {
			identity = fmt.Sprintf("tvdb:%d", *item.TVDBID)
		}
		guid, err := s.db.PlexGUID(ctx, page.serverID, page.library, identity)
		if err != nil || guid != "" {
			return []*recentPage{page}, guid, err
		}
		if len(candidates) == 0 || page.serverID == candidates[0].serverID {
			candidates = append(candidates, page)
		}
	}
	return candidates, "", nil
}

func (s *Service) onPlex(ctx context.Context, pages []*recentPage, item Addition, guid string) (bool, error) {
	title := item.Title
	if item.MediaType == "episode" {
		title = item.SeriesTitle
	}
	var name string
	if title != nil {
		name = *title
	}
	if guid == "" && name == "" {
		if item.TMDBID != nil {
			guid = fmt.Sprintf("tmdb://%d", *item.TMDBID)
		} else {
			guid = fmt.Sprintf("tvdb://%d", *item.TVDBID)
		}
	}
	library := pages[0].library
	if len(pages) > 1 {
		library = ""
	}
	rows, err := pages[0].plex.AdditionCandidates(ctx, library, guid, name, item.SeasonNumber, item.EpisodeNumber)
	if err != nil {
		return false, err
	}
	for _, row := range rows {
		for _, page := range pages {
			if (library == "" || row.LibrarySectionID != "") && row.LibrarySectionID.String() != page.library {
				continue
			}
			candidates, err := s.plexCards(ctx, page, []plex.Addition{row})
			if err != nil {
				return false, err
			}
			if len(candidates) > 0 && candidates[0].videoID() == item.ID {
				return true, nil
			}
		}
	}
	return false, nil
}

func (item Addition) videoID() string {
	switch {
	case item.TMDBID != nil:
		return fmt.Sprintf("tmdb:%d", *item.TMDBID)
	case item.TVDBID != nil && item.SeasonNumber != nil && item.EpisodeNumber != nil:
		return fmt.Sprintf("tvdb:%d:%d:%d", *item.TVDBID, *item.SeasonNumber, *item.EpisodeNumber)
	}
	return ""
}

func recentTypes(server, library string) []string {
	switch library {
	case "movie", "movies":
		return []string{"movie"}
	case "series", "show":
		return []string{"episode"}
	case "artist":
		return []string{"album"}
	case "mixed", "":
		if server == "silo" {
			return []string{"movie", "episode"}
		}
		return []string{""}
	}
	return nil
}

func (s *Service) siloAdditions(ctx context.Context, c store.Connection, key string, page *recentPage) ([]Addition, error) {
	library, kind := page.library, page.kind
	client, err := silo.New(c, key, 15*time.Second, s.log, s.recentTransport(c.ID))
	if err != nil {
		return nil, err
	}
	rows, err := client.RecentlyAdded(ctx, library, kind, recentLimit)
	if err != nil {
		return nil, err
	}
	page.full = len(rows) == recentLimit
	page.silo = client
	items := make([]Addition, 0, len(rows))
	for _, row := range rows {
		if row.Type != kind || row.ID == "" {
			continue
		}
		identity, _ := titleIdentity(row.ID, kind)
		item := Addition{ID: c.ID + ":" + row.ID, MediaType: kind, Title: optional(row.Title), AddedAt: row.AddedAt, Servers: []string{"silo"}}
		if kind == "movie" {
			item.TMDBID = cmp.Or(identity.TMDBID, positiveID(row.TMDBID))
		} else {
			parent, _ := titleIdentity(row.SeriesID, "series")
			item.TVDBID = cmp.Or(parent.TVDBID, identity.TVDBID)
			item.SeriesTitle = optional(row.SeriesTitle)
			item.SeasonNumber = cmp.Or(row.SeasonNumber, identity.SeasonNumber)
			item.EpisodeNumber = cmp.Or(row.EpisodeNumber, identity.EpisodeNumber)
		}
		items = append(items, item)
	}
	return items, nil
}

func positiveID(id string) *int64 {
	n, err := strconv.ParseInt(id, 10, 64)
	if err != nil || n <= 0 {
		return nil
	}
	return &n
}

func (s *Service) plexAdditions(ctx context.Context, c store.Connection, key string, page *recentPage) ([]Addition, error) {
	library, kind := page.library, page.kind
	client, err := plex.New(c, key, 15*time.Second, s.log, s.recentTransport(c.ID))
	if err != nil {
		return nil, err
	}
	rows, err := client.RecentlyAdded(ctx, library, kind, recentLimit)
	if err != nil {
		return nil, err
	}
	page.full = len(rows) == recentLimit
	page.plex = client
	return s.plexCards(ctx, page, rows)
}

func (s *Service) plexCards(ctx context.Context, page *recentPage, rows []plex.Addition) ([]Addition, error) {
	series, err := s.recentSeries(ctx, page, rows)
	if err != nil {
		return nil, err
	}
	items := make([]Addition, 0, len(rows))
	for _, row := range rows {
		if (page.kind != "" && row.Type != page.kind) || (row.RatingKey == "" && row.GUID == "") {
			continue
		}
		identity := plexIdentity(row.WatchItem, plex.WatchItem{GUID: row.GrandparentGUID})
		item := Addition{ID: page.serverID + ":" + cmp.Or(row.RatingKey, row.GUID), MediaType: row.Type, Title: identity.Title, Servers: []string{"plex"}}
		switch row.Type {
		case "movie":
			item.TMDBID = identity.TMDBID
		case "episode":
			item.SeriesTitle = identity.SeriesTitle
			item.TVDBID = cmp.Or(identity.TVDBID, positiveID(series[cmp.Or(row.GrandparentGUID, row.GrandparentRatingKey)]))
			item.SeasonNumber, item.EpisodeNumber = identity.SeasonNumber, identity.EpisodeNumber
		case "album":
			item.Artist = optional(row.ParentTitle)
		default:
			continue
		}
		if row.AddedAt != nil && *row.AddedAt > 0 {
			item.AddedAt = new(time.Unix(*row.AddedAt, 0).UTC())
		}
		items = append(items, item)
	}
	return items, nil
}

func (s *Service) recentSeries(ctx context.Context, page *recentPage, rows []plex.Addition) (map[string]string, error) {
	serverID, library := page.serverID, page.library
	var guids []string
	for _, row := range rows {
		if _, known := page.series[row.GrandparentGUID]; !known && strings.HasPrefix(row.GrandparentGUID, "plex://show/") {
			guids = append(guids, row.GrandparentGUID)
		}
	}
	series, err := s.db.PlexSeriesIDs(ctx, serverID, library, guids)
	if err != nil {
		return nil, err
	}
	maps.Copy(series, page.series)
	page.series = series
	var seen []store.PlexGUID
	for _, row := range rows {
		key := row.GrandparentRatingKey
		guid := row.GrandparentGUID
		if row.Type != "episode" || key == "" || (guid != "" && !strings.HasPrefix(guid, "plex://show/")) {
			continue
		}
		lookup := cmp.Or(guid, key)
		if _, known := series[lookup]; known {
			continue
		}
		series[lookup] = ""
		show, err := page.plex.WatchMetadata(ctx, key)
		if err != nil {
			s.log.Warn().Err(err).Str("ratingKey", key).Msg("Plex series identity unavailable")
			continue
		}
		if show.Type != "show" || show.RatingKey != key || (guid != "" && show.GUID != "" && guid != show.GUID) {
			continue
		}
		id := showTVDBID(show)
		if id == "" {
			continue
		}
		if guid == "" && strings.HasPrefix(show.GUID, "plex://show/") {
			stored, err := s.db.PlexSeriesIDs(ctx, serverID, library, []string{show.GUID})
			if err != nil {
				return nil, err
			}
			if old, known := stored[show.GUID]; known && old != id {
				continue
			}
		}
		series[lookup] = id
		guid = cmp.Or(guid, show.GUID)
		if strings.HasPrefix(guid, "plex://show/") {
			series[guid] = id
			seen = append(seen, store.PlexGUID{LibraryID: library, Identity: "tvdb:" + id, GUID: guid})
		}
	}
	if err := s.db.RecordPlexGUIDs(ctx, serverID, seen, s.now()); err != nil {
		s.log.Warn().Err(err).Str("library", library).Msg("Saving Plex show identities failed")
	}
	return series, nil
}

func showTVDBID(show plex.WatchItem) string {
	var id string
	for _, guid := range append(guidStrings(show), show.GUID) {
		var p store.Play
		applyGUID(&p, "episode", guid, true)
		if p.TVDBID == nil {
			continue
		}
		value := strconv.FormatInt(*p.TVDBID, 10)
		if id != "" && value != id {
			return ""
		}
		id = value
	}
	return id
}

func mergeAdditions(items []Addition) []Addition {
	slices.SortStableFunc(items, func(a, b Addition) int {
		if a.AddedAt == nil && b.AddedAt == nil {
			return 0
		}
		if a.AddedAt == nil {
			return 1
		}
		if b.AddedAt == nil {
			return -1
		}
		return b.AddedAt.Compare(*a.AddedAt)
	})
	positions := map[string]int{}
	merged := make([]Addition, 0, recentLimit)
	for _, item := range items {
		item.ID = cmp.Or(item.videoID(), item.ID)
		if i, ok := positions[item.ID]; ok {
			first := &merged[i]
			if !slices.Contains(first.Servers, item.Servers[0]) {
				first.Servers = append(first.Servers, item.Servers[0])
			}
			first.Title = cmp.Or(first.Title, item.Title)
			first.SeriesTitle = cmp.Or(first.SeriesTitle, item.SeriesTitle)
		} else if len(merged) < recentLimit {
			positions[item.ID] = len(merged)
			merged = append(merged, item)
		}
	}
	return merged
}
