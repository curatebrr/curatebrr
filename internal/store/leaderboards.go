// SPDX-License-Identifier: GPL-2.0-or-later

package store

import (
	"cmp"
	"database/sql"
	"maps"
	"slices"
	"strconv"
	"strings"
)

const leaderboardSize = 5

// StatsLeaderboards ranks up to five titles per media type and five libraries.
type StatsLeaderboards struct {
	Played    map[string][]StatsTitle `json:"played"`
	Popular   map[string][]StatsTitle `json:"popular"`
	Libraries []StatsLibrary          `json:"libraries"`
}

// StatsLibrary counts plays in one media server's library.
type StatsLibrary struct {
	ServerKind string  `json:"serverKind"`
	ServerID   string  `json:"serverId"`
	LibraryID  *string `json:"libraryId"`
	Name       *string `json:"name"`
	StatsCount
}

type titleTotal struct {
	key       string
	latest    *statsGroup
	boardName *string
	lastNamed int64
	count     tally
	people    map[string]struct{}
}

func (g *statsGroup) titleKey() string {
	kind := "unknown"
	if g.mediaType != nil {
		kind = *g.mediaType
	}
	if g.titleID != nil {
		if kind == "episode" {
			kind = "series"
		}
		return kind + ":" + strconv.FormatInt(*g.titleID, 10)
	}
	switch kind {
	case "episode":
		if g.missingSeries() {
			kind = "episode:unmatched"
		}
	case "track":
		kind = "artist"
	case "movie":
		kind = "movie:name"
	}
	if g.title == nil {
		return kind + ":"
	}
	return kind + ":" + strings.ToLower(*g.title)
}

func (t *titleTotal) title() StatsTitle {
	g := t.latest
	title := StatsTitle{MediaType: g.mediaType, Name: g.title, People: len(t.people), StatsCount: t.count.count()}
	if g.titleID != nil {
		if *g.mediaType == "movie" {
			title.TMDBID = g.titleID
		} else {
			title.TVDBID = g.titleID
		}
	}
	return title
}

func (t *titleTotal) add(g *statsGroup) {
	if t.latest == nil || g.lastEnded > t.latest.lastEnded {
		t.latest = g
	}
	name := g.title
	if g.mediaType != nil && *g.mediaType == "episode" {
		name = g.series
	}
	if name != nil && (t.boardName == nil || g.lastEnded > t.lastNamed) {
		t.boardName, t.lastNamed = name, g.lastEnded
	}
	t.count.add(g.count)
	t.people[g.viewer] = struct{}{}
}

type statsLibraryKey struct {
	kind, server string
	id, fallback sql.NullString
}

func (g *statsGroup) libraryKey() statsLibraryKey {
	key := statsLibraryKey{kind: g.serverKind, server: g.serverID, id: g.libraryID}
	if !key.id.Valid {
		key.fallback = g.libraryName
	}
	return key
}

type libraryTotal struct {
	tally
	name      sql.NullString
	lastNamed int64
}

func (stats *WatchStats) rank(groups []statsGroup) {
	libraries := map[statsLibraryKey]libraryTotal{}
	titles := map[string]*titleTotal{}
	unknownSeries := &titleTotal{key: "series:unknown", people: map[string]struct{}{}}
	for i := range groups {
		g := &groups[i]
		lib := g.libraryKey()
		total := libraries[lib]
		total.add(g.count)
		if g.libraryName.Valid && (!total.name.Valid || g.lastEnded > total.lastNamed) {
			total.name, total.lastNamed = g.libraryName, g.lastEnded
		}
		libraries[lib] = total

		key := g.titleKey()
		t := titles[key]
		if t == nil {
			t = &titleTotal{key: key, people: map[string]struct{}{}}
			titles[key] = t
		}
		t.add(g)
		if g.missingSeries() {
			unknownSeries.add(g)
		}
	}
	boards := &stats.Leaderboards
	boards.Libraries = rankLibraries(libraries, stats.Show)

	ranked := slices.Collect(maps.Values(titles))
	byPlays := func(a, b *titleTotal) int {
		return cmp.Or(cmp.Compare(b.count.Plays, a.count.Plays), cmp.Compare(b.count.WatchedSeconds, a.count.WatchedSeconds), cmp.Compare(a.key, b.key))
	}
	slices.SortFunc(ranked, byPlays)
	for _, t := range ranked[:min(len(ranked), topTitleCount)] {
		stats.TopTitles = append(stats.TopTitles, t.title())
	}
	if unknownSeries.latest != nil {
		ranked = slices.DeleteFunc(ranked, func(t *titleTotal) bool { return t.latest.missingSeries() })
		ranked = append(ranked, unknownSeries)
		slices.SortFunc(ranked, byPlays)
	}
	if stats.Show == "hours" {
		slices.SortFunc(ranked, func(a, b *titleTotal) int {
			return cmp.Or(cmp.Compare(b.count.duration(), a.count.duration()), byPlays(a, b))
		})
	}
	boards.Played = titleBoards(ranked)
	slices.SortFunc(ranked, func(a, b *titleTotal) int {
		return cmp.Or(cmp.Compare(len(b.people), len(a.people)), byPlays(a, b))
	})
	boards.Popular = titleBoards(ranked)
}

func (g *statsGroup) missingSeries() bool {
	return g.mediaType != nil && *g.mediaType == "episode" && g.series == nil && g.titleID == nil
}

func (c tally) duration() float64 {
	if c.Plays == c.UnknownWatched {
		return -1
	}
	return c.WatchedSeconds
}

func titleBoards(ranked []*titleTotal) map[string][]StatsTitle {
	boards := map[string][]StatsTitle{}
	for _, t := range ranked {
		kind := t.latest.mediaType
		if kind == nil || *kind == "other" || len(boards[*kind]) == leaderboardSize {
			continue
		}
		title := t.title()
		title.Name = t.boardName
		boards[*kind] = append(boards[*kind], title)
	}
	return boards
}

func rankLibraries(libraries map[statsLibraryKey]libraryTotal, show string) []StatsLibrary {
	keys := slices.Collect(maps.Keys(libraries))
	slices.SortFunc(keys, func(a, b statsLibraryKey) int {
		first, second := libraries[a], libraries[b]
		if show == "hours" && first.duration() != second.duration() {
			return cmp.Compare(second.duration(), first.duration())
		}
		return cmp.Or(
			cmp.Compare(second.Plays, first.Plays),
			cmp.Compare(second.duration(), first.duration()),
			cmp.Compare(a.kind, b.kind),
			cmp.Compare(a.server, b.server),
			cmp.Compare(first.name.String, second.name.String),
			cmp.Compare(a.id.String, b.id.String),
		)
	})
	rows := make([]StatsLibrary, min(len(keys), leaderboardSize))
	for i := range rows {
		key := keys[i]
		rows[i] = StatsLibrary{ServerKind: key.kind, ServerID: key.server, StatsCount: libraries[key].count()}
		if key.id.Valid {
			rows[i].LibraryID = &key.id.String
		}
		if name := libraries[key].name; name.Valid {
			rows[i].Name = &name.String
		}
	}
	return rows
}
