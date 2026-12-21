// SPDX-License-Identifier: GPL-2.0-or-later

// Package compare reconciles API catalogs without scanning storage or libraries.
package compare

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/rs/zerolog"

	"github.com/curatebrr/curatebrr/internal/arr"
	"github.com/curatebrr/curatebrr/internal/discord"
	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/plex"
	"github.com/curatebrr/curatebrr/internal/silo"
	"github.com/curatebrr/curatebrr/internal/store"
)

// ErrScanWindow reports that manual comparison falls inside the configured scan window.
var ErrScanWindow = errors.New("library compare is unavailable between 02:00 and 05:00 in the configured time zone")

// Schedule is local wall time. Persisted compare timestamps remain UTC.
type Schedule struct {
	Hour, Minute int
	Location     *time.Location
}

// ParseSchedule parses local compare time and its IANA time zone.
func ParseSchedule(clock, zone string) (Schedule, error) {
	t, err := time.Parse("15:04", clock)
	if err != nil {
		return Schedule{}, fmt.Errorf("invalid compareTime: %w", err)
	}
	loc, err := time.LoadLocation(zone)
	if err != nil {
		return Schedule{}, fmt.Errorf("invalid timeZone: %w", err)
	}
	s := Schedule{t.Hour(), t.Minute(), loc}
	if s.Hour >= 2 && s.Hour < 5 {
		return Schedule{}, ErrScanWindow
	}
	return s, nil
}
func (s Schedule) blocked(now time.Time) bool {
	hour := now.In(s.Location).Hour()
	return hour >= 2 && hour < 5
}

// Walk real clock minutes so skipped and repeated local hours at DST changes
// resolve to the first actual instant in the protected window.
func (s Schedule) nextWindow(now time.Time) time.Time {
	next := now.Truncate(time.Minute).Add(time.Minute)
	for !s.blocked(next) {
		next = next.Add(time.Minute)
	}
	return next
}

func (s Schedule) due(now time.Time, previous *store.LibraryCompare) bool {
	local := now.In(s.Location)
	return !s.blocked(now) && (local.Hour()*60+local.Minute() >= s.Hour*60+s.Minute) && (previous == nil || previous.LocalDate != local.Format(time.DateOnly))
}

// Service coordinates API catalog comparisons and persisted agreement state.
type Service struct {
	db        *store.Store
	log       zerolog.Logger
	transport http.RoundTripper
	schedule  Schedule
	now       func() time.Time
	mu        sync.Mutex
	pending   bool
	wake      chan struct{}
	notifiers map[string]*discord.Notifier
	publicURL string
}

// Option configures the comparison service.
type Option func(*Service)

// WithPublicURL supplies the application URL used in summary links.
func WithPublicURL(publicURL string) Option {
	return func(s *Service) { s.publicURL = publicURL }
}

// New constructs the comparison service with its store, schedule and HTTP transport.
func New(db *store.Store, schedule Schedule, log zerolog.Logger, transport http.RoundTripper, options ...Option) *Service {
	if transport == nil {
		transport = http.DefaultTransport
	}
	s := &Service{db: db, schedule: schedule, log: log, transport: transport, now: time.Now, wake: make(chan struct{}, 1), notifiers: map[string]*discord.Notifier{}}
	for _, option := range options {
		option(s)
	}
	return s
}

// Wake requests discovery of newly saved servers without scheduling a manual compare.
func (s *Service) Wake() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// CheckNow queues a manual comparison and returns its acceptance status.
func (s *Service) CheckNow(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	if err := s.RequestNow(); err != nil {
		w.WriteHeader(http.StatusConflict)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
		return
	}
	w.WriteHeader(http.StatusAccepted)
	_ = json.NewEncoder(w).Encode(map[string]string{"status": "queued"})
}

// RequestNow queues a manual comparison unless the scan window is active.
func (s *Service) RequestNow() error {
	if s.schedule.blocked(s.now()) {
		return ErrScanWindow
	}
	s.mu.Lock()
	s.pending = true
	s.mu.Unlock()
	select {
	case s.wake <- struct{}{}:
	default:
	}
	return nil
}

// Run also discovers unfinished first compares and newly completed backfills
// after restart. One worker owns comparison and notification state.
func (s *Service) Run(ctx context.Context) error {
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for {
		if err := s.Tick(ctx); err != nil && ctx.Err() == nil {
			s.log.Warn().Err(err).Msg("Library compare failed")
		}
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		case <-s.wake:
		}
	}
}

// Tick performs eligible comparisons for the current schedule.
func (s *Service) Tick(ctx context.Context) error {
	now := s.now()
	if s.schedule.blocked(now) {
		return nil
	}
	s.mu.Lock()
	requested := s.pending
	s.pending = false
	s.mu.Unlock()
	rt, err := s.db.Runtime(ctx)
	if err != nil || !rt.Option(groups.Refreshes, groups.Comparison) {
		return err
	}
	connections, err := s.db.Connections(ctx)
	if err != nil {
		return err
	}
	var result error
	for _, c := range connections {
		if !rt.Allows(groups.Refreshes, c.ID) || c.Kind != "silo" && c.Kind != "plex" {
			continue
		}
		previous, err := s.db.LibraryCompare(ctx, c.ID)
		if err != nil {
			result = errors.Join(result, err)
			continue
		}
		changed := previous == nil || previous.ServerRevision != c.Revision
		for _, source := range connections {
			if rt.Allows(groups.Refreshes, source.ID) && (source.Kind == "radarr" || source.Kind == "sonarr") {
				generation, ok := int64(0), false
				if previous != nil {
					generation, ok = previous.Sources[source.ID]
				}
				changed = changed || !ok || generation != source.ArrGeneration
			}
		}
		attempt, interrupted, err := s.db.LibraryCompareAttempt(ctx, c)
		if err != nil {
			result = errors.Join(result, err)
			continue
		}
		if requested || changed || !attempt.IsZero() || s.schedule.due(now, previous) {
			attemptedAt := s.now()
			if s.schedule.blocked(attemptedAt) {
				break
			}
			if !requested && !interrupted && !attempt.IsZero() && attemptedAt.Before(attempt.Add(time.Hour)) {
				continue
			}
			if err := s.db.RecordLibraryCompareAttempt(ctx, c, attemptedAt); err != nil {
				result = errors.Join(result, err)
				continue
			}
			if err := s.server(ctx, c.ID, s.schedule.due(now, previous)); err != nil {
				result = errors.Join(result, err)
			} else {
				result = errors.Join(result, s.db.CompleteLibraryCompareAttempt(ctx, c, attemptedAt))
			}
		}
	}
	return errors.Join(result, s.deliverSummaries(ctx))
}

type guardedTransport struct{ service *Service }

func (g guardedTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if g.service.schedule.blocked(g.service.now()) {
		return nil, ErrScanWindow
	}
	return g.service.transport.RoundTrip(r)
}

// Server reads complete catalogs before making any state changes. A deadline at
// the next 02:00 cancels in-flight API work; the runner retries unfinished work
// after the window. Each request also checks the local clock before HTTP.
func (s *Service) Server(ctx context.Context, serverID string) error {
	return s.server(ctx, serverID, false)
}

func (s *Service) server(ctx context.Context, serverID string, scheduled bool) error {
	now := s.now()
	if s.schedule.blocked(now) {
		return ErrScanWindow
	}
	next := s.schedule.nextWindow(now)
	ctx, cancel := context.WithTimeout(ctx, next.Sub(now))
	defer cancel()
	rt, err := s.db.Runtime(ctx)
	if err != nil || !rt.Allows(groups.Refreshes, serverID) || !rt.Option(groups.Refreshes, groups.Comparison) {
		return err
	}
	ctx = rt.PinRefresh(ctx)
	transport := store.Guard(s.db, guardedTransport{s}, func(current store.Runtime) bool {
		return current.Revisions[groups.Refreshes] == rt.Revisions[groups.Refreshes] && current.Allows(groups.Refreshes, serverID) && current.Option(groups.Refreshes, groups.Comparison)
	})
	server, secret, err := s.db.ConnectionWithCredential(ctx, serverID)
	if !rt.Option(groups.Refreshes, groups.Mapping) {
		server.Mapping = store.PathMapping{}
	}
	if err != nil {
		return err
	}
	if server.Kind != "silo" && server.Kind != "plex" {
		return errors.New("compare requires a media server")
	}
	previous, err := s.db.LibraryCompare(ctx, server.ID)
	if err != nil {
		return err
	}
	all, err := s.db.Connections(ctx)
	if err != nil {
		return err
	}
	var sources []store.CompareSource
	first := previous == nil
	var events []string
	if first {
		events = append(events, "first-run")
	}
	for _, source := range all {
		if !rt.Allows(groups.Refreshes, source.ID) || source.Kind != "radarr" && source.Kind != "sonarr" {
			continue
		}
		// Backfill belongs to the existing poller, and remains state-only.
		if _, ready, err := s.db.ArrCursor(ctx, source.ID); err != nil {
			return err
		} else if !ready {
			return errors.New("compare waiting for arr backfill")
		}
		source, err = s.db.Connection(ctx, source.ID)
		if err != nil {
			return err
		}
		before, err := s.db.ArrTitles(ctx, source.ID)
		if err != nil {
			return err
		}
		// CurrentTitles uses the same arr adapter, with the compare window guard.
		reader := arr.New(s.db, s.log, transport)
		titles, err := reader.CurrentTitles(ctx, source)
		if err != nil {
			return err
		}
		sources = append(sources, store.CompareSource{Connection: source, Titles: titles, Before: before})
		if previous != nil {
			generation, ok := previous.Sources[source.ID]
			if !ok || generation != source.ArrGeneration {
				first = true
				events = append(events, fmt.Sprintf("backfill:%s:%d", source.ID, source.ArrGeneration))
			}
		}
	}
	files := []store.LibraryFile{}
	if server.Kind == "silo" {
		client, err := silo.New(server, secret, 15*time.Second, s.log, transport, silo.WithRateLimitRetry(), silo.WithRequestInterval(silo.CompareReadInterval))
		if err != nil {
			return err
		}
		seen, err := client.LibraryFiles(ctx)
		if err != nil {
			return err
		}
		for _, f := range seen {
			files = append(files, store.LibraryFile{LibraryID: f.LibraryID, Path: f.Path, Size: f.Size, ServerTitleID: f.TitleID, Series: f.Series, Identities: f.Identities})
		}
	} else {
		client, err := plex.New(server, secret, 15*time.Second, s.log, transport)
		if err != nil {
			return err
		}
		seen, guids, err := client.LibraryFiles(ctx)
		if err != nil {
			return err
		}
		if err := s.db.RecordPlexGUIDs(ctx, server.ID, guids, s.now()); err != nil {
			return err
		}
		for _, f := range seen {
			files = append(files, store.LibraryFile{LibraryID: f.LibraryID, Path: f.Path, Size: f.Size, ServerTitleID: f.TitleID, Series: f.Series, Identities: f.Identities})
		}
	}
	if s.schedule.blocked(s.now()) {
		return ErrScanWindow
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	observations, summary := reconcile(server, sources, files, s.now())
	var data json.RawMessage
	eventID := strings.Join(events, ";")
	if first && rt.Option(groups.Refreshes, groups.Discord) {
		summary.EventID = eventID
		data, err = json.Marshal(summary)
		if err != nil {
			return err
		}
	}
	dailyDate := ""
	if previous != nil {
		dailyDate = previous.LocalDate
	}
	if scheduled {
		dailyDate = s.now().In(s.schedule.Location).Format(time.DateOnly)
	}
	return s.db.SaveLibraryCompare(ctx, server, sources, files, observations, first, s.now(), dailyDate, data, eventID)
}

func libraryFor(c store.Connection, name string) string {
	best, kind, match := "", "", 0
	for _, l := range c.Libraries {
		for _, root := range l.Paths {
			root = path.Clean(root)
			if path.IsAbs(root) && strings.HasPrefix(path.Clean(name), strings.TrimRight(root, "/")+"/") && len(root) > match {
				best, kind, match = l.ID, l.Type, len(root)
			}
		}
	}
	if !slices.Contains(c.SelectedLibraries, best) || (kind != "" && kind != "movie" && kind != "show" && kind != "movies" && kind != "series" && kind != "mixed") {
		return ""
	}
	return best
}
func mappedPath(c store.Connection, name string) string {
	name = path.Clean(name)
	from := path.Clean(c.Mapping.From)
	if c.Mapping.From != "" && c.Mapping.To != "" && (name == from || strings.HasPrefix(name, strings.TrimRight(from, "/")+"/")) {
		return path.Join(c.Mapping.To, strings.TrimPrefix(name, from))
	}
	return name
}

func reconcile(server store.Connection, sources []store.CompareSource, files []store.LibraryFile, now time.Time) ([]store.RefreshConfirmation, discord.Summary) {
	summary := discord.Summary{Server: discord.MediaServer{ID: server.ID, Name: server.Name}}
	seen := map[string]store.LibraryFile{}
	for _, f := range files {
		seen[f.LibraryID+"\x00"+path.Clean(f.Path)] = f
	}
	known := map[string]bool{}
	var unavailableFolders []string
	records := map[string]store.RefreshConfirmation{}
	example := func(text string) {
		if len(summary.Examples) < 20 {
			summary.Examples = append(summary.Examples, text)
		}
	}
	for _, source := range sources {
		for _, title := range source.Titles {
			if title.FilesUnavailable {
				unavailableFolders = append(unavailableFolders, mappedPath(server, title.Path))
				for _, before := range source.Before {
					if before.ID == title.ID && before.Path != title.Path {
						unavailableFolders = append(unavailableFolders, mappedPath(server, before.Path))
					}
				}
				continue
			}
			if title.Removed {
				continue
			}
			for _, wanted := range title.Files {
				name := mappedPath(server, wanted.Path)
				library := libraryFor(server, name)
				if library == "" {
					continue
				}
				key := library + "\x00" + name
				known[key] = true
				actual, exists := seen[key]
				if exists && actual.Size == wanted.Size {
					summary.Agreeing++
					continue
				}
				difference := "missing on server"
				summary.Missing++
				if exists {
					difference = "size differs"
					summary.Missing--
					summary.SizeDiffers++
				}
				example(difference + ": " + name)
				folder := path.Dir(wanted.Path)
				recordKey := fmt.Sprintf("%s:%d:%s", source.Connection.ID, title.ID, folder)
				r, ok := records[recordKey]
				if !ok {
					r = store.RefreshConfirmation{Origin: "compare", LibraryID: library, Difference: difference, ServerID: server.ID, ServerRevision: server.Revision, ConnectionID: source.Connection.ID, SourceKind: source.Connection.Kind, TitleID: title.ID, Title: title, Folder: folder, State: store.ConfirmationMismatch, FinishedAt: now.UTC(), TargetRevision: "compare"}
				}
				r.Expected = append(r.Expected, wanted)
				if exists {
					r.Seen = append(r.Seen, store.ArrFile{Path: actual.Path, Size: actual.Size})
				}
				records[recordKey] = r
			}
		}
	}
	// Stable ordering makes the top 20 reproducible.
	sort.Slice(files, func(i, j int) bool { return files[i].Path < files[j].Path })
	for _, f := range files {
		if slices.ContainsFunc(unavailableFolders, func(folder string) bool {
			return path.Clean(f.Path) == folder || strings.HasPrefix(path.Clean(f.Path), strings.TrimRight(folder, "/")+"/")
		}) {
			continue
		}
		if libraryFor(server, f.Path) != f.LibraryID || known[f.LibraryID+"\x00"+path.Clean(f.Path)] {
			continue
		}
		summary.Unknown++
		example("unknown to arr: " + f.Path)
		hash := sha256.Sum256([]byte(f.LibraryID + "\x00" + f.Path))
		id := int64(binary.BigEndian.Uint64(hash[:8]) & 0x7fffffffffffffff)
		arrPath := mappedPath(store.Connection{Mapping: store.PathMapping{From: server.Mapping.To, To: server.Mapping.From}}, f.Path)
		sourceKind := "radarr"
		if f.Series {
			sourceKind = "sonarr"
		}
		r := store.RefreshConfirmation{Origin: "compare", LibraryID: f.LibraryID, Difference: "unknown to arr", ServerID: server.ID, ServerRevision: server.Revision, ServerTitleID: f.ServerTitleID, SourceKind: sourceKind, ConnectionID: server.ID, TitleID: id, Title: store.ArrTitle{ID: id, Key: arrPath, Name: path.Base(f.Path), Path: path.Dir(arrPath)}, Folder: path.Dir(arrPath), Absent: []string{arrPath}, Removal: true, State: store.ConfirmationMismatch, FinishedAt: now.UTC(), TargetRevision: "compare", Seen: []store.ArrFile{{Path: f.Path, Size: f.Size}}}
		records["unknown:"+f.LibraryID+":"+f.Path] = r
	}
	keys := make([]string, 0, len(records))
	for key := range records {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	observations := make([]store.RefreshConfirmation, 0, len(keys))
	for _, key := range keys {
		observations = append(observations, records[key])
	}
	summary.Titles = summary.Agreeing + summary.Missing + summary.SizeDiffers
	summary.Mismatches = summary.Missing + summary.SizeDiffers + summary.Unknown
	return observations, summary
}
func (s *Service) deliverSummaries(ctx context.Context) error {
	rt, err := s.db.Runtime(ctx)
	if err != nil || !rt.Option(groups.Refreshes, groups.Discord) {
		return err
	}
	all, err := s.db.Connections(ctx)
	if err != nil {
		return err
	}
	var result error
	for _, c := range all {
		if c.Kind != "discord" || !rt.Allows(groups.Refreshes, c.ID) {
			continue
		}
		pending, err := s.db.PendingCompareSummaries(ctx, c.ID)
		if err != nil {
			result = errors.Join(result, err)
			continue
		}
		n := s.notifiers[c.ID]
		if n == nil {
			n = discord.New(s.db, c.ID, store.Guard(s.db, s.transport, func(rt store.Runtime) bool {
				return rt.Allows(groups.Refreshes, c.ID) && rt.Option(groups.Refreshes, groups.Comparison)
			}), discord.WithPublicURL(s.publicURL))
			s.notifiers[c.ID] = n
		}
		for _, item := range pending {
			if !rt.Allows(groups.Refreshes, item.ServerID) {
				continue
			}
			var summary discord.Summary
			if err := json.Unmarshal(item.Data, &summary); err != nil {
				result = errors.Join(result, err)
				continue
			}
			if err := n.FirstRun(rt.PinRefresh(ctx), summary); err != nil {
				result = errors.Join(result, err)
				continue
			}
			result = errors.Join(result, s.db.RecordCompareSummary(ctx, item.ServerID, item.EventID, c.ID))
		}
	}
	return result
}
