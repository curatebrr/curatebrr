// SPDX-License-Identifier: GPL-2.0-or-later

package store

import (
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// playRows reads every stored play column, so a test can show joining changed none.
func playRows(t *testing.T, s *Store) [][]any {
	t.Helper()
	rows, err := s.db.QueryContext(t.Context(), `SELECT * FROM watch_plays ORDER BY id`)
	require.NoError(t, err)
	defer func() { require.NoError(t, rows.Close()) }()
	columns, err := rows.Columns()
	require.NoError(t, err)
	var all [][]any
	for rows.Next() {
		row := make([]any, len(columns))
		pointers := make([]any, len(columns))
		for i := range row {
			pointers[i] = &row[i]
		}
		require.NoError(t, rows.Scan(pointers...))
		all = append(all, row)
	}
	require.NoError(t, rows.Err())
	require.NotEmpty(t, all)
	return all
}

func personOf(t *testing.T, s *Store, viewer int64) *int64 {
	t.Helper()
	var person *int64
	require.NoError(t, s.db.QueryRowContext(t.Context(), `SELECT person_id FROM watch_viewers WHERE id = ?`, viewer).Scan(&person))
	return person
}

func TestJoinAndSeparateLeavePlaysUntouched(t *testing.T) {
	s := statsStore(t, "silo", "plex")
	before := playRows(t, s)

	person, err := s.JoinViewers(t.Context(), "", []int64{3, 2})
	require.NoError(t, err)
	assert.Equal(t, "Lu", person.Name, "an empty name takes the first viewer's")
	require.Len(t, person.Viewers, 2)
	assert.Equal(t, []string{"Lu", "Soren"}, []string{person.Viewers[0].Name, person.Viewers[1].Name})
	assert.Equal(t, before, playRows(t, s), "joining changes no play")

	people, err := s.People(t.Context())
	require.NoError(t, err)
	assert.Equal(t, []Person{person}, people)

	require.NoError(t, s.SeparatePerson(t.Context(), person.ID))
	assert.Equal(t, before, playRows(t, s), "separating changes no play")
	assert.Nil(t, personOf(t, s, 2), "separating restores each viewer")
	assert.Nil(t, personOf(t, s, 3))
	people, err = s.People(t.Context())
	require.NoError(t, err)
	assert.Empty(t, people)
	assert.ErrorIs(t, s.SeparatePerson(t.Context(), person.ID), ErrPersonNotFound)
}

func TestJoinViewersRules(t *testing.T) {
	s := statsStore(t, "silo", "plex")
	_, err := s.JoinViewers(t.Context(), "Soren", []int64{2})
	require.ErrorIs(t, err, ErrTooFewViewers)
	_, err = s.JoinViewers(t.Context(), "Soren", []int64{2, 2})
	require.ErrorIs(t, err, ErrTooFewViewers, "the same viewer twice is one viewer")
	_, err = s.JoinViewers(t.Context(), "Soren", []int64{2, 99})
	require.ErrorIs(t, err, ErrViewerNotFound)

	person, err := s.JoinViewers(t.Context(), "Soren", []int64{2, 3})
	require.NoError(t, err)
	_, err = s.JoinViewers(t.Context(), "Mara", []int64{1, 3})
	require.ErrorIs(t, err, ErrViewerJoined, "a viewer belongs to one person")
	assert.Nil(t, personOf(t, s, 1), "a refused join joins nothing")

	_, err = s.AddPersonViewer(t.Context(), person.ID, 99)
	require.ErrorIs(t, err, ErrViewerNotFound)
	_, err = s.AddPersonViewer(t.Context(), 99, 1)
	require.ErrorIs(t, err, ErrPersonNotFound)
	person, err = s.AddPersonViewer(t.Context(), person.ID, 4)
	require.NoError(t, err)
	assert.Len(t, person.Viewers, 3)
	person, err = s.AddPersonViewer(t.Context(), person.ID, 4)
	require.NoError(t, err, "adding a viewer the person holds changes nothing")
	assert.Len(t, person.Viewers, 3)
	other, err := s.JoinViewers(t.Context(), "Mara", []int64{1, 5})
	require.NoError(t, err)
	_, err = s.AddPersonViewer(t.Context(), other.ID, 4)
	require.ErrorIs(t, err, ErrViewerJoined)

	_, err = s.RemovePersonViewer(t.Context(), person.ID, 1)
	require.ErrorIs(t, err, ErrViewerNotFound, "Mara is not in Soren")
	separated, err := s.RemovePersonViewer(t.Context(), person.ID, 4)
	require.NoError(t, err)
	assert.False(t, separated)
	assert.Nil(t, personOf(t, s, 4))
	separated, err = s.RemovePersonViewer(t.Context(), person.ID, 3)
	require.NoError(t, err)
	assert.True(t, separated, "a person never holds one viewer")
	assert.Nil(t, personOf(t, s, 2), "the last viewer is restored too")
	people, err := s.People(t.Context())
	require.NoError(t, err)
	assert.Equal(t, []Person{other}, people)
}

func TestPersonSuggestionsMatchNamesAndNeverJoin(t *testing.T) {
	s := statsStore(t, "silo", "plex")
	recordServer(t, s, "plex", "plex-2")
	_, err := s.db.ExecContext(t.Context(), `INSERT INTO watch_viewers(id,server_kind,server_id,native_id,name,first_seen_at,last_seen_at) VALUES
 (7,'silo','silo-1','soren','SOREN','2026-01-01','2026-12-11'),(8,'plex','plex-1','mara','Ma ra','2026-01-01','2026-12-11'),
 (9,'silo','silo-1','lu-2','Lu','2026-01-01','2026-12-11'),(10,'plex','plex-2','soren','soren','2026-01-01','2026-12-11')`)
	require.NoError(t, err)

	suggestions, err := s.PersonSuggestions(t.Context())
	require.NoError(t, err)
	got := map[string][]int64{}
	for _, suggestion := range suggestions {
		for _, v := range suggestion.Viewers {
			got[suggestion.Name] = append(got[suggestion.Name], v.ID)
		}
	}
	assert.Equal(t, map[string][]int64{"Ma ra": {8, 1}, "Soren": {2, 10, 7}}, got,
		"case and spaces are ignored; two Lus on one media server are not a match")
	for _, id := range []int64{1, 2, 7, 8, 10} {
		assert.Nil(t, personOf(t, s, id), "a suggestion joins nothing")
	}

	_, err = s.JoinViewers(t.Context(), "Mara", []int64{1, 8})
	require.NoError(t, err)
	suggestions, err = s.PersonSuggestions(t.Context())
	require.NoError(t, err)
	require.Len(t, suggestions, 1, "a match one person holds is not suggested")
	assert.Equal(t, "Soren", suggestions[0].Name)
}

func TestWatchStatsCountAPersonOnce(t *testing.T) {
	s := statsStore(t, "silo", "plex")
	person, err := s.JoinViewers(t.Context(), "Soren", []int64{2, 3})
	require.NoError(t, err)

	stats, err := s.WatchStats(t.Context(), StatsQuery{Period: "7d", Show: "plays", SplitBy: "viewer", Location: chicago(t)})
	require.NoError(t, err)
	assert.Equal(t, 6, stats.Plays, "plays are unchanged")
	assert.Equal(t, 2, stats.Viewers, "Soren on Plex and Lu on Silo count once")
	viewers := map[string]StatsViewer{}
	for _, v := range stats.TopViewers {
		viewers[v.Key] = v
	}
	require.Len(t, viewers, 2)
	soren := viewers["person:"+itoa(person.ID)]
	assert.Equal(t, "Soren", soren.Name)
	assert.Nil(t, soren.ServerKind, "a person spans media servers")
	assert.Equal(t, 5, soren.Plays, "three of Lu's and two of Soren's")
	assert.Equal(t, "silo", *viewers["viewer:1"].ServerKind)
	series := map[string]string{}
	for _, s := range stats.Chart.Series {
		series[s.Key] = *s.Name
	}
	assert.Equal(t, map[string]string{"person:" + itoa(person.ID): "Soren", "viewer:1": "Mara"}, series, "the split stacks a person once")

	filtered, err := s.WatchStats(t.Context(), StatsQuery{Period: "7d", Show: "plays", SplitBy: "viewer", PersonID: person.ID, Location: chicago(t)})
	require.NoError(t, err)
	assert.Equal(t, 5, filtered.Plays, "the filter reads every viewer of the person")
	assert.Equal(t, 1, filtered.Viewers)
	assert.Equal(t, "none", filtered.SplitBy, "the viewer split is off under a person filter")

	gone, err := s.WatchStats(t.Context(), StatsQuery{Period: "7d", Show: "plays", PersonID: 99, Location: chicago(t)})
	require.NoError(t, err)
	assert.Zero(t, gone.Plays, "a separated person matches no play")

	require.NoError(t, s.SeparatePerson(t.Context(), person.ID))
	stats, err = s.WatchStats(t.Context(), StatsQuery{Period: "7d", Show: "plays", Location: chicago(t)})
	require.NoError(t, err)
	assert.Equal(t, 3, stats.Viewers, "separating counts each viewer again")
}

func TestHistoryFiltersByPerson(t *testing.T) {
	s := statsStore(t, "silo", "plex")
	person, err := s.JoinViewers(t.Context(), "Soren", []int64{2, 3})
	require.NoError(t, err)
	filter := PlayFilter{PersonID: person.ID, ShowShort: true}
	plays, err := s.FilteredPlays(t.Context(), filter, 50, nil)
	require.NoError(t, err)
	viewers := map[int64]int{}
	names := map[int64]string{2: "Soren", 3: "Lu"}
	for _, p := range plays {
		viewers[p.ViewerID]++
		assert.Equal(t, names[p.ViewerID], p.ViewerName)
	}
	assert.Equal(t, map[int64]int{2: 3, 3: 3}, viewers)
	total, _, err := s.PlayCount(t.Context(), filter)
	require.NoError(t, err)
	assert.Equal(t, 6, total)
}

func TestSeparatedPersonIDIsNeverReused(t *testing.T) {
	s := statsStore(t, "silo", "plex")
	old, err := s.JoinViewers(t.Context(), "Soren", []int64{2, 3})
	require.NoError(t, err)
	require.NoError(t, s.SeparatePerson(t.Context(), old.ID))
	fresh, err := s.JoinViewers(t.Context(), "Mara", []int64{1, 4})
	require.NoError(t, err)
	assert.NotEqual(t, old.ID, fresh.ID, "a new person never takes a separated person's id")

	stats, err := s.WatchStats(t.Context(), StatsQuery{Period: "all", Show: "plays", PersonID: old.ID, Location: chicago(t)})
	require.NoError(t, err)
	assert.Zero(t, stats.Plays, "a stale person filter matches no play")
	plays, err := s.FilteredPlays(t.Context(), PlayFilter{PersonID: old.ID, ShowShort: true}, 50, nil)
	require.NoError(t, err)
	assert.Empty(t, plays)
	require.ErrorIs(t, s.SeparatePerson(t.Context(), old.ID), ErrPersonNotFound, "a repeated separation reaches no one")
	assert.Equal(t, fresh.ID, *personOf(t, s, 1), "the new person keeps its viewers")
}

func TestCommonNameTieKeepsTheFirstInOrder(t *testing.T) {
	viewers := func(names ...string) []WatchViewer {
		all := make([]WatchViewer, len(names))
		for i, name := range names {
			all[i] = WatchViewer{Name: name}
		}
		return all
	}
	assert.Equal(t, "Soren", commonName(viewers("Soren", "SOREN", "SOREN", "Soren")))
	assert.Equal(t, "SOREN", commonName(viewers("Soren", "SOREN", "SOREN")), "the most common name wins")
	assert.Equal(t, "Soren", commonName(viewers(" Soren ", "SOREN")), "names are trimmed")
}

func TestHistoryPagesAPersonInPlayOrder(t *testing.T) {
	s := statsStore(t, "silo", "plex")
	_, err := s.db.ExecContext(t.Context(), `INSERT INTO watch_plays(server_kind,server_id,native_id,source,viewer_id,title,started_at,ended_at) VALUES('silo','silo-1','tie','silo',3,'Tie','2026-12-10T03:00:00.000000000Z','2026-12-10T03:30:00.000000000Z')`)
	require.NoError(t, err)
	require.NoError(t, s.syncPlayTimes(t.Context()))
	person, err := s.JoinViewers(t.Context(), "Soren", []int64{2, 3})
	require.NoError(t, err)

	all, err := s.FilteredPlays(t.Context(), PlayFilter{ShowShort: true}, 100, nil)
	require.NoError(t, err)
	var want []int64
	for _, p := range all {
		if p.ViewerID == 2 || p.ViewerID == 3 {
			want = append(want, p.ID)
		}
	}
	require.Len(t, want, 7)

	for limit := 1; limit <= 4; limit++ {
		var got []int64
		var before *PlayBefore
		for range len(want) + 1 {
			plays, err := s.FilteredPlays(t.Context(), PlayFilter{PersonID: person.ID, ShowShort: true}, limit+1, before)
			require.NoError(t, err)
			more := len(plays) > limit
			plays = plays[:min(len(plays), limit)]
			for _, p := range plays {
				got = append(got, p.ID)
			}
			if !more {
				break
			}
			last := plays[len(plays)-1]
			before = &PlayBefore{EndedAt: last.EndedAt, ID: last.ID}
		}
		assert.Equal(t, want, got, "limit %d", limit)
	}
}

func TestWatchStatsShowAJoinedViewerAsItselfUnderItsFilter(t *testing.T) {
	s := statsStore(t, "silo", "plex")
	_, err := s.JoinViewers(t.Context(), "Lu and Soren", []int64{2, 3})
	require.NoError(t, err)
	stats, err := s.WatchStats(t.Context(), StatsQuery{Period: "7d", Show: "plays", ViewerID: 3, Location: chicago(t)})
	require.NoError(t, err)
	require.Len(t, stats.TopViewers, 1)
	assert.Equal(t, "viewer:3", stats.TopViewers[0].Key)
	assert.Equal(t, "Lu", stats.TopViewers[0].Name)
	assert.Equal(t, "silo", *stats.TopViewers[0].ServerKind)
	assert.Equal(t, 3, stats.TopViewers[0].Plays)
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }
