// SPDX-License-Identifier: GPL-2.0-or-later

package store

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"
)

// StatsQuery scopes Watch stats. An empty GroupBy asks for the period's default.
type StatsQuery struct {
	Period    string // "7d", "30d", "90d", "1y" or "all"
	MediaType string
	ViewerID  int64
	PersonID  int64
	GroupBy   string // "day", "week" or "month"
	Show      string // "plays" or "hours"
	SplitBy   string // "none", "type", "server" or "viewer"
	Location  *time.Location
	viewers   []int64 // the person's viewers, read with the plays
}

// StatsPeriods lists every period in the order the page offers them.
var StatsPeriods = []string{"7d", "30d", "90d", "1y", "all"}

// periodDays is how many local days a period counts back, today included; 0 is all time.
var periodDays = map[string]int{"7d": 7, "30d": 30, "90d": 90, "1y": 365, "all": 0}

// groupRules says which periods each bucket works for: a day bar needs a short period and
// a month bar a long one, so a chart never has a handful or hundreds of bars.
var groupRules = []struct {
	value    string
	min, max int // period days; max 0 means no upper limit
}{
	{"day", 0, 90},
	{"week", 30, 365},
	{"month", 90, 0},
}

var defaultGroup = map[string]string{"7d": "day", "30d": "day", "90d": "week", "1y": "month", "all": "month"}

// StatsSplits lists every split the chart offers.
var StatsSplits = []string{"none", "type", "server", "viewer"}

// StatsOption is a chart option; Off names why it is unavailable, or is empty.
type StatsOption struct {
	Value string `json:"value"`
	Off   string `json:"off,omitzero"` // "period", "filtered" or "one-server"
}

// StatsCount totals plays; WatchedSeconds sums only the plays that reported a watched time,
// and is nil when every play counted lacks one.
type StatsCount struct {
	Plays          int      `json:"plays"`
	WatchedSeconds *float64 `json:"watchedSeconds"`
	UnknownWatched int      `json:"unknownWatched"`
}

type tally struct {
	Plays          int
	WatchedSeconds float64
	UnknownWatched int
}

func (c tally) count() StatsCount {
	result := StatsCount{Plays: c.Plays, UnknownWatched: c.UnknownWatched}
	if c.Plays == 0 || c.UnknownWatched < c.Plays {
		result.WatchedSeconds = new(c.WatchedSeconds)
	}
	return result
}

// StatsPeak is the most streams open at once and the latest start that reached it.
type StatsPeak struct {
	Streams    int    `json:"streams"`
	DirectPlay *int   `json:"directPlay"`
	Transcode  *int   `json:"transcode"`
	At         string `json:"at"`
}

// StatsSeries is one stacked series of the chart. Key is a media type, a media server
// kind, a viewer key or "others"; "unknown" holds plays whose media type was not reported.
// A nil Total is hours that no play in the series reported.
type StatsSeries struct {
	Key   string   `json:"key"`
	Name  *string  `json:"name"`
	Total *float64 `json:"total"`
}

// StatsBucket is one bar: Values follows the series order, in plays or watched seconds;
// a nil value is hours that none of that series' plays in the bar reported.
type StatsBucket struct {
	Start          string     `json:"start"`
	Values         []*float64 `json:"values"`
	Plays          int        `json:"plays"`
	UnknownWatched int        `json:"unknownWatched"`
}

// StatsChart is the period's plays or hours over time.
type StatsChart struct {
	Series  []StatsSeries `json:"series"`
	Buckets []StatsBucket `json:"buckets"`
}

// StatsTitle is a movie, a series, an artist or an unmatched name.
type StatsTitle struct {
	MediaType *string `json:"mediaType"`
	TMDBID    *int64  `json:"tmdbId"`
	TVDBID    *int64  `json:"tvdbId"`
	Name      *string `json:"name"`
	ArtistID  *string `json:"artistId"`
	People    int     `json:"people"`
	StatsCount
}

// StatsViewer is one viewer's or one person's plays in the period. Key is "viewer:<id>" or
// "person:<id>"; a person spans media servers, so its ServerKind is nil.
type StatsViewer struct {
	Key        string  `json:"key"`
	Name       string  `json:"name"`
	ServerKind *string `json:"serverKind"`
	StatsCount
}

// viewerKey names a viewer as Watch stats count it: the person it is joined into, or itself.
func viewerKey(viewerID int64, people map[int64]int64) string {
	if person, ok := people[viewerID]; ok {
		return "person:" + strconv.FormatInt(person, 10)
	}
	return "viewer:" + strconv.FormatInt(viewerID, 10)
}

// StatsShare counts the plays with one platform or play method; a nil Value was not reported.
type StatsShare struct {
	Value *string `json:"value"`
	Plays int     `json:"plays"`
}

// WatchStats answers the Watch stats page for one period. A nil WatchedSeconds means
// no play in the period reported a watched time.
type WatchStats struct {
	Period         string            `json:"period"`
	From           *string           `json:"from"`
	GroupBy        string            `json:"groupBy"`
	Show           string            `json:"show"`
	SplitBy        string            `json:"splitBy"`
	GroupOptions   []StatsOption     `json:"groupOptions"`
	SplitOptions   []StatsOption     `json:"splitOptions"`
	Plays          int               `json:"plays"`
	WatchedSeconds *float64          `json:"watchedSeconds"`
	UnknownWatched int               `json:"unknownWatched"`
	Viewers        int               `json:"viewers"`
	Peak           *StatsPeak        `json:"peak"`
	LastPlayAt     *string           `json:"lastPlayAt"`
	Chart          StatsChart        `json:"chart"`
	Hours          [24]StatsCount    `json:"hours"`
	Weekdays       [7]StatsCount     `json:"weekdays"`
	Platforms      []StatsShare      `json:"platforms"`
	PlayMethods    []StatsShare      `json:"playMethods"`
	Leaderboards   StatsLeaderboards `json:"leaderboards"`
	TopTitles      []StatsTitle      `json:"topTitles"`
	TopViewers     []StatsViewer     `json:"topViewers"`
}

const (
	topTitleCount  = 6
	topViewerCount = 10
	splitViewers   = 4
)

// longPlay is NOT shortPlay written so most plays pass at the first term.
const longPlay = `(p.watched_seconds >= 120 OR p.watched_seconds IS NULL OR p.media_type = 'track' OR p.media_type IS NULL)`

// statsOptions applies the chart rules: a bucket needs a period it suits, and a split
// needs more than one value to show.
func statsOptions(q StatsQuery, mediaServers int) (groups, splits []StatsOption) {
	days := periodDays[q.Period]
	for _, rule := range groupRules {
		option := StatsOption{Value: rule.value}
		fits := (days == 0 && rule.max == 0) || (days != 0 && days >= rule.min && (rule.max == 0 || days <= rule.max))
		if !fits {
			option.Off = "period"
		}
		groups = append(groups, option)
	}
	for _, value := range StatsSplits {
		option := StatsOption{Value: value}
		switch {
		case value == "type" && q.MediaType != "", value == "viewer" && (q.ViewerID != 0 || q.PersonID != 0):
			option.Off = "filtered"
		case value == "server" && mediaServers < 2:
			option.Off = "one-server"
		}
		splits = append(splits, option)
	}
	return groups, splits
}

func available(options []StatsOption, value string) bool {
	return slices.ContainsFunc(options, func(o StatsOption) bool { return o.Value == value && o.Off == "" })
}

// WatchStats reads the period's plays without writing. Short video plays stay out, as History
// hides them by default. Days, hours and weekdays are local to q.Location.
func (s *Store) WatchStats(ctx context.Context, q StatsQuery) (_ WatchStats, err error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return WatchStats{}, err
	}
	defer func() { err = errors.Join(err, tx.Rollback()) }()

	var mediaServers int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(DISTINCT kind) FROM connections c WHERE kind IN ('plex','silo','jellyfin','emby') AND `+recordingConnection).Scan(&mediaServers); err != nil {
		return WatchStats{}, err
	}
	stats := WatchStats{Period: q.Period, Show: q.Show}
	stats.GroupOptions, stats.SplitOptions = statsOptions(q, mediaServers)
	stats.GroupBy = q.GroupBy
	if !available(stats.GroupOptions, stats.GroupBy) {
		stats.GroupBy = defaultGroup[q.Period]
	}
	stats.SplitBy = q.SplitBy
	if !available(stats.SplitOptions, stats.SplitBy) {
		stats.SplitBy = "none"
	}

	now := s.now().In(q.Location)
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, q.Location)
	var from time.Time
	var since *int64
	if days := periodDays[q.Period]; days != 0 {
		from = today.AddDate(0, 0, 1-days)
		stats.From, since = new(from.UTC().Format(WatchTimeFormat)), new(from.Unix())
	}
	people, err := joinedViewers(ctx, tx)
	if err != nil {
		return WatchStats{}, err
	}
	for viewer, person := range people {
		if person == q.PersonID {
			q.viewers = append(q.viewers, viewer)
		}
	}
	where, args := q.where(since)

	totals, plays, err := readPlays(ctx, tx, where, args)
	if err != nil {
		return WatchStats{}, err
	}
	// Under a single-viewer filter the viewer is shown as itself, not as its person.
	counted := people
	if q.ViewerID != 0 {
		counted = nil
	}
	names, err := watchLibraryNames(ctx, tx)
	if err != nil {
		return WatchStats{}, err
	}
	for i := range totals {
		if name, ok := names[totals[i].libraryKey()]; ok {
			totals[i].libraryName = sql.NullString{String: name, Valid: true}
		}
		totals[i].viewer = viewerKey(totals[i].viewerID, counted)
	}
	stats.apply(totals)
	if stats.Plays == 0 {
		for i := range stats.Hours {
			stats.Hours[i] = tally{}.count()
		}
		for i := range stats.Weekdays {
			stats.Weekdays[i] = tally{}.count()
		}
		var last string
		latest, latestArgs := q.where(nil)
		switch err := tx.QueryRowContext(ctx, `SELECT p.ended_at FROM watch_plays p`+latest+` ORDER BY p.ended_unix DESC LIMIT 1`, latestArgs...).Scan(&last); { //nolint:gosec // where joins constant fragments; every value is a bound argument.
		case err == nil:
			stats.LastPlayAt = &last
		case !errors.Is(err, sql.ErrNoRows):
			return WatchStats{}, err
		}
		return stats, stats.nameViewers(ctx, tx)
	}
	stats.rank(totals)
	series := stats.seriesKeys(totals)
	if from.IsZero() {
		from = time.Unix(plays.first, 0).In(q.Location)
	}
	stats.timeline(plays, totals, series, from, today, q.Location)
	return stats, stats.nameViewers(ctx, tx)
}

func (q StatsQuery) where(since *int64) (string, []any) {
	clauses := []string{longPlay, `p.started_unix IS NOT NULL`, `p.ended_unix IS NOT NULL`, eligiblePlay + " IS TRUE"}
	var args []any
	if since != nil {
		clauses[2] = `p.ended_unix + 0 >= ?`
		args = append(args, *since)
	}
	if q.MediaType != "" {
		clauses = append(clauses, `p.media_type || '' = ?`)
		args = append(args, q.MediaType)
	}
	if q.ViewerID != 0 {
		clauses = append(clauses, `p.viewer_id + 0 = ?`)
		args = append(args, q.ViewerID)
	}
	if q.PersonID != 0 {
		// A person no longer joined matches no play, as a viewer with none does.
		clauses = append(clauses, `p.viewer_id + 0 IN (NULL`+strings.Repeat(",?", len(q.viewers))+`)`)
		for _, id := range q.viewers {
			args = append(args, id)
		}
	}
	return ` WHERE ` + strings.Join(clauses, ` AND `), args
}

// statsGroup totals the plays sharing every reported dimension and title, with the end
// of the newest one. viewer is the viewer's key, its person's when it is joined into one.
type statsGroup struct {
	mediaType, playMethod, platform *string
	serverKind, serverID, viewer    string
	libraryID, libraryName          sql.NullString
	titleID                         *int64
	title, series                   *string
	viewerID, lastEnded             int64
	count                           tally
}

// joinedViewers maps each viewer joined into a person to that person.
func joinedViewers(ctx context.Context, tx *sql.Tx) (_ map[int64]int64, err error) {
	rows, err := tx.QueryContext(ctx, `SELECT id, person_id FROM watch_viewers WHERE person_id IS NOT NULL`)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, rows.Close()) }()
	people := map[int64]int64{}
	for rows.Next() {
		var viewer, person int64
		if err := rows.Scan(&viewer, &person); err != nil {
			return nil, err
		}
		people[viewer] = person
	}
	return people, rows.Err()
}

func (c *tally) add(o tally) {
	c.Plays += o.Plays
	c.WatchedSeconds += o.WatchedSeconds
	c.UnknownWatched += o.UnknownWatched
}

const playsGroupKey = `p.media_type, p.server_kind, p.viewer_id, p.play_method, p.platform, p.server_id, p.library_id, p.library_name,
 CASE WHEN p.media_type = 'movie' THEN p.tmdb_id WHEN p.media_type = 'episode' THEN p.tvdb_id END,
 p.series_title, CASE WHEN p.media_type = 'track' OR (p.media_type = 'episode' AND p.series_title IS NOT NULL) THEN NULL ELSE p.title END`

func playsQuery(where string) string {
	return `SELECT ` + playsGroupKey + `, string_agg(p.started_unix || ' ' || p.ended_unix || ' ' || COALESCE(CAST(CAST(p.watched_seconds * 1000 AS INTEGER) AS TEXT), '-'), ',') FROM watch_plays p` + where + ` GROUP BY ` + playsGroupKey
}

func readPlays(ctx context.Context, tx *sql.Tx, where string, args []any) (_ []statsGroup, _ playTimes, err error) {
	rows, err := tx.QueryContext(ctx, playsQuery(where), args...)
	if err != nil {
		return nil, playTimes{}, err
	}
	defer func() { err = errors.Join(err, rows.Close()) }()
	var groups []statsGroup
	var plays playTimes
	for rows.Next() {
		var g statsGroup
		var packed string
		if err := rows.Scan(&g.mediaType, &g.serverKind, &g.viewerID, &g.playMethod, &g.platform, &g.serverID, &g.libraryID, &g.libraryName, &g.titleID, &g.series, &g.title, &packed); err != nil {
			return nil, playTimes{}, err
		}
		if g.mediaType != nil && (*g.mediaType == "track" || *g.mediaType == "episode") {
			g.title = cmp.Or(g.series, g.title)
		}
		if err := plays.add(&g, len(groups), packed); err != nil {
			return nil, playTimes{}, err
		}
		groups = append(groups, g)
	}
	return groups, plays, rows.Err()
}

var playMethodOrder = []string{"direct_play", "direct_stream", "transcode"}

func (stats *WatchStats) apply(groups []statsGroup) {
	var total tally
	viewers := map[string]*tally{}
	platforms := map[string]int{}
	methods := map[string]int{}
	unknownPlatform, unknownMethod := 0, 0
	for _, g := range groups {
		total.add(g.count)
		v := viewers[g.viewer]
		if v == nil {
			v = &tally{}
			viewers[g.viewer] = v
		}
		v.add(g.count)
		if g.platform == nil {
			unknownPlatform += g.count.Plays
		} else {
			platforms[*g.platform] += g.count.Plays
		}
		if g.playMethod == nil {
			unknownMethod += g.count.Plays
		} else {
			methods[*g.playMethod] += g.count.Plays
		}
	}
	stats.Plays, stats.UnknownWatched, stats.Viewers = total.Plays, total.UnknownWatched, len(viewers)
	if total.Plays > total.UnknownWatched {
		stats.WatchedSeconds = &total.WatchedSeconds
	}
	keys := make([]string, 0, len(viewers))
	for key := range viewers {
		keys = append(keys, key)
	}
	slices.SortFunc(keys, func(a, b string) int {
		return cmp.Or(cmp.Compare(viewers[b].WatchedSeconds, viewers[a].WatchedSeconds), cmp.Compare(viewers[b].Plays, viewers[a].Plays), cmp.Compare(a, b))
	})
	for _, key := range keys {
		stats.TopViewers = append(stats.TopViewers, StatsViewer{Key: key, StatsCount: viewers[key].count()})
	}
	stats.Platforms = []StatsShare{}
	for name, plays := range platforms {
		stats.Platforms = append(stats.Platforms, StatsShare{Value: new(name), Plays: plays})
	}
	slices.SortFunc(stats.Platforms, func(a, b StatsShare) int {
		return cmp.Or(cmp.Compare(b.Plays, a.Plays), cmp.Compare(strings.ToLower(*a.Value), strings.ToLower(*b.Value)))
	})
	if unknownPlatform > 0 {
		stats.Platforms = append(stats.Platforms, StatsShare{Plays: unknownPlatform})
	}
	stats.PlayMethods = []StatsShare{}
	for _, method := range playMethodOrder {
		if methods[method] > 0 {
			stats.PlayMethods = append(stats.PlayMethods, StatsShare{Value: new(method), Plays: methods[method]})
		}
	}
	if unknownMethod > 0 {
		stats.PlayMethods = append(stats.PlayMethods, StatsShare{Plays: unknownMethod})
	}
}

func (stats *WatchStats) seriesKey(g statsGroup) string {
	switch stats.SplitBy {
	case "type":
		if g.mediaType != nil {
			return *g.mediaType
		}
		return "unknown"
	case "server":
		return g.serverKind
	case "viewer":
		return g.viewer
	}
	return "all"
}

// seriesKeys orders the chart's series by their period totals, so the largest sits at the
// bottom of each bar. A viewer split keeps the top four viewers and folds the rest into
// others, a person counting as one viewer. It returns each group's series.
func (stats *WatchStats) seriesKeys(groups []statsGroup) []int {
	counts := map[string]tally{}
	for _, g := range groups {
		c := counts[stats.seriesKey(g)]
		c.add(g.count)
		counts[stats.seriesKey(g)] = c
	}
	totals := map[string]float64{}
	for key, c := range counts {
		totals[key] = stats.measure(c)
	}
	keys := make([]string, 0, len(totals))
	for key := range totals {
		keys = append(keys, key)
	}
	last := func(key string) bool { return key == "unknown" }
	slices.SortFunc(keys, func(a, b string) int {
		if last(a) != last(b) {
			return map[bool]int{true: 1, false: -1}[last(a)]
		}
		return cmp.Or(cmp.Compare(totals[b], totals[a]), cmp.Compare(a, b))
	})
	if stats.SplitBy == "viewer" && len(keys) > splitViewers {
		var others tally
		for _, key := range keys[splitViewers:] {
			others.add(counts[key])
		}
		keys, counts["others"] = append(keys[:splitViewers:splitViewers], "others"), others
	}
	index := map[string]int{}
	stats.Chart.Series = make([]StatsSeries, len(keys))
	for i, key := range keys {
		index[key] = i
		stats.Chart.Series[i] = StatsSeries{Key: key, Total: stats.value(counts[key])}
	}
	series := make([]int, len(groups))
	for i, g := range groups {
		s, ok := index[stats.seriesKey(g)]
		if !ok {
			s = index["others"]
		}
		series[i] = s
	}
	return series
}

func (stats *WatchStats) value(c tally) *float64 {
	if stats.Show == "hours" && c.Plays > 0 && c.UnknownWatched == c.Plays {
		return nil
	}
	return new(stats.measure(c))
}

func (stats *WatchStats) measure(c tally) float64 {
	if stats.Show == "hours" {
		return c.WatchedSeconds
	}
	return float64(c.Plays)
}

type playTimes struct {
	started, ended []int64
	watched        []float64
	group          []int
	first          int64
}

func (plays *playTimes) add(g *statsGroup, group int, packed string) error {
	for rest := packed; rest != ""; {
		var record string
		record, rest, _ = strings.Cut(rest, ",")
		started, record, ok := strings.Cut(record, " ")
		ended, watched, ok2 := strings.Cut(record, " ")
		if !ok || !ok2 {
			return errors.New("stats: malformed play record")
		}
		s, err := strconv.ParseInt(started, 10, 64)
		if err != nil {
			return err
		}
		e, err := strconv.ParseInt(ended, 10, 64)
		if err != nil {
			return err
		}
		w := -1.0
		g.count.Plays++
		if watched == "-" {
			g.count.UnknownWatched++
		} else {
			millis, err := strconv.Atoi(watched)
			if err != nil {
				return err
			}
			w = float64(millis) / 1000
			g.count.WatchedSeconds += w
		}
		g.lastEnded = max(g.lastEnded, e)
		if len(plays.ended) == 0 || e < plays.first {
			plays.first = e
		}
		plays.started, plays.ended = append(plays.started, s), append(plays.ended, e)
		plays.watched, plays.group = append(plays.watched, w), append(plays.group, group)
	}
	return nil
}

// daysFromCivil and civilFromDays convert between proleptic Gregorian dates and days since
// 1970-01-01, after Howard Hinnant's chrono-compatible algorithms.
func daysFromCivil(year, month, day int) int64 {
	if month <= 2 {
		year--
	}
	era := floorDiv(int64(year), 400)
	yoe := int64(year) - era*400
	doy := (153*int64((month+9)%12)+2)/5 + int64(day) - 1
	doe := yoe*365 + yoe/4 - yoe/100 + doy
	return era*146097 + doe - 719468
}

func civilFromDays(days int64) (year, month int) {
	days += 719468
	era := floorDiv(days, 146097)
	doe := days - era*146097
	yoe := (doe - doe/1460 + doe/36524 - doe/146096) / 365
	doy := doe - (365*yoe + yoe/4 - yoe/100)
	mp := (5*doy + 2) / 153
	month = int(mp) + 3
	if month > 12 {
		month -= 12
	}
	year = int(yoe + era*400)
	if month <= 2 {
		year++
	}
	return year, month
}

func floorDiv(a, b int64) int64 {
	q := a / b
	if (a%b != 0) && ((a < 0) != (b < 0)) {
		q--
	}
	return q
}

type localClock struct {
	location           *time.Location
	start, end, offset int64
}

func (c *localClock) seconds(unix int64) int64 {
	if unix < c.start || unix >= c.end {
		at := time.Unix(unix, 0).In(c.location)
		_, offset := at.Zone()
		start, end := at.ZoneBounds()
		c.start, c.end, c.offset = math.MinInt64, math.MaxInt64, int64(offset)
		if !start.IsZero() {
			c.start = start.Unix()
		}
		if !end.IsZero() {
			c.end = end.Unix()
		}
	}
	return unix + c.offset
}

func (stats *WatchStats) timeline(plays playTimes, groups []statsGroup, series []int, from, today time.Time, location *time.Location) {
	var buckets []time.Time
	switch stats.GroupBy {
	case "week":
		from = from.AddDate(0, 0, -(int(from.Weekday())+6)%7)
		for at := from; !at.After(today); at = at.AddDate(0, 0, 7) {
			buckets = append(buckets, at)
		}
	case "month":
		from = time.Date(from.Year(), from.Month(), 1, 0, 0, 0, 0, location)
		for at := from; !at.After(today); at = at.AddDate(0, 1, 0) {
			buckets = append(buckets, at)
		}
	default:
		from = time.Date(from.Year(), from.Month(), from.Day(), 0, 0, 0, 0, location)
		for at := from; !at.After(today); at = at.AddDate(0, 0, 1) {
			buckets = append(buckets, at)
		}
	}
	stats.Chart.Buckets = make([]StatsBucket, len(buckets))
	cells := make([][]tally, len(buckets))
	for i, at := range buckets {
		stats.Chart.Buckets[i] = StatsBucket{Start: at.Format(time.DateOnly), Values: make([]*float64, len(stats.Chart.Series))}
		cells[i] = make([]tally, len(stats.Chart.Series))
	}
	firstDay := daysFromCivil(from.Year(), int(from.Month()), from.Day())
	bucket := func(day int64) int64 {
		switch stats.GroupBy {
		case "week":
			return floorDiv(day-firstDay, 7)
		case "month":
			year, month := civilFromDays(day)
			return int64((year-from.Year())*12 + month - int(from.Month()))
		default:
			return day - firstDay
		}
	}
	var hours [24]tally
	var weekdays [7]tally
	startClock, endClock := localClock{location: location}, localClock{location: location}
	events := make([]streamEvent, 0, 2*len(plays.started))
	for i := range plays.started {
		count := tally{Plays: 1, WatchedSeconds: plays.watched[i]}
		if count.WatchedSeconds < 0 {
			count.WatchedSeconds, count.UnknownWatched = 0, 1
		}
		started := startClock.seconds(plays.started[i])
		day := floorDiv(started, 86400)
		hours[(started-day*86400)/3600].add(count)
		weekdays[((day+3)%7+7)%7].add(count)
		if b := bucket(floorDiv(endClock.seconds(plays.ended[i]), 86400)); b >= 0 && b < int64(len(stats.Chart.Buckets)) {
			bar := &stats.Chart.Buckets[b]
			cells[b][series[plays.group[i]]].add(count)
			bar.Plays++
			bar.UnknownWatched += count.UnknownWatched
		}
		group := groups[plays.group[i]]
		start := plays.started[i]
		if group.serverKind == "emby" || group.serverKind == "jellyfin" {
			start = plays.ended[i]
		}
		events = appendStream(events, start, plays.ended[i], group.playMethod)
	}
	for b, row := range cells {
		for s, cell := range row {
			stats.Chart.Buckets[b].Values[s] = stats.value(cell)
		}
	}
	for i, hour := range hours {
		stats.Hours[i] = hour.count()
	}
	for i, day := range weekdays {
		stats.Weekdays[i] = day.count()
	}
	stats.Peak = peak(events)
}

type streamEvent struct {
	at     int64
	order  int
	method *string
}

const (
	streamEnd = iota
	streamStart
	instantEnd
)

func appendStream(events []streamEvent, start, end int64, method *string) []streamEvent {
	order := streamEnd
	if end <= start {
		end, order = start, instantEnd
	}
	return append(events, streamEvent{start, streamStart, method}, streamEvent{end, order, method})
}

func peak(events []streamEvent) *StatsPeak {
	slices.SortFunc(events, func(a, b streamEvent) int {
		if a.at != b.at {
			return cmp.Compare(a.at, b.at)
		}
		return cmp.Compare(a.order, b.order)
	})
	var open, direct, transcode, maxDirect, maxTranscode int
	var at int64
	var result StatsPeak
	reported := false
	for _, e := range events {
		delta := -1
		if e.order == streamStart {
			delta = 1
		}
		open += delta
		if open >= result.Streams {
			result.Streams, at = open, e.at
		}
		if e.method == nil {
			continue
		}
		reported = true
		switch *e.method {
		case "direct_play":
			direct += delta
			maxDirect = max(maxDirect, direct)
		case "transcode":
			transcode += delta
			maxTranscode = max(maxTranscode, transcode)
		}
	}
	if reported {
		result.DirectPlay, result.Transcode = &maxDirect, &maxTranscode
	}
	result.At = time.Unix(at, 0).UTC().Format(WatchTimeFormat)
	return &result
}

// nameViewers names the top viewers and the viewer series, then keeps the top viewers shown.
// A person takes its own name; a viewer its name and media server kind.
func (stats *WatchStats) nameViewers(ctx context.Context, tx *sql.Tx) error {
	if stats.TopViewers == nil {
		stats.TopViewers = []StatsViewer{}
	}
	if stats.TopTitles == nil {
		stats.TopTitles = []StatsTitle{}
	}
	if stats.Chart.Series == nil {
		stats.Chart.Series, stats.Chart.Buckets = []StatsSeries{}, []StatsBucket{}
	}
	if stats.Platforms == nil {
		stats.Platforms, stats.PlayMethods = []StatsShare{}, []StatsShare{}
	}
	stats.TopViewers = stats.TopViewers[:min(len(stats.TopViewers), topViewerCount)]
	keys := map[string][]any{}
	add := func(key string) {
		if kind, id, ok := strings.Cut(key, ":"); ok {
			if n, err := strconv.ParseInt(id, 10, 64); err == nil {
				keys[kind] = append(keys[kind], n)
			}
		}
	}
	for _, v := range stats.TopViewers {
		add(v.Key)
	}
	if stats.SplitBy == "viewer" {
		for _, s := range stats.Chart.Series {
			add(s.Key)
		}
	}
	type named struct {
		name string
		kind *string
	}
	names := map[string]named{}
	for kind, query := range map[string]string{
		"viewer": `SELECT id, name, server_kind FROM watch_viewers WHERE id IN (`,
		"person": `SELECT id, name, NULL FROM watch_people WHERE id IN (`,
	} {
		ids := keys[kind]
		if len(ids) == 0 {
			continue
		}
		if err := func() (err error) {
			rows, err := tx.QueryContext(ctx, query+strings.Repeat("?,", len(ids)-1)+`?)`, ids...) //nolint:gosec // only placeholders are joined.
			if err != nil {
				return err
			}
			defer func() { err = errors.Join(err, rows.Close()) }()
			for rows.Next() {
				var id int64
				var n named
				if err := rows.Scan(&id, &n.name, &n.kind); err != nil {
					return err
				}
				names[kind+":"+strconv.FormatInt(id, 10)] = n
			}
			return rows.Err()
		}(); err != nil {
			return err
		}
	}
	for i := range stats.TopViewers {
		n := names[stats.TopViewers[i].Key]
		stats.TopViewers[i].Name, stats.TopViewers[i].ServerKind = n.name, n.kind
	}
	if stats.SplitBy == "viewer" {
		for i := range stats.Chart.Series {
			if n, ok := names[stats.Chart.Series[i].Key]; ok {
				stats.Chart.Series[i].Name = new(n.name)
			}
		}
	}
	return nil
}
