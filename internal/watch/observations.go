// SPDX-License-Identifier: GPL-2.0-or-later

package watch

import (
	"cmp"
	"context"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"uuid"

	"github.com/curatebrr/curatebrr/internal/emby"
	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/jellyfin"
	"github.com/curatebrr/curatebrr/internal/mediasession"
	"github.com/curatebrr/curatebrr/internal/store"
)

type observationPoll struct {
	revision string
	playback int64
	at       time.Time
	received time.Time // Receipt of the primary list, before any metadata lookup.
	failed   bool
	streams  []Stream
}

type observationDevice struct {
	viewer store.ViewerKey
	device string
}

func observedDevice(kind, server string, d mediasession.Device) observationDevice {
	return observationDevice{store.ViewerKey{ServerKind: kind, ServerID: server, NativeID: d.User}, d.ID}
}

// Multiple connections can observe the same device. Native sessions have
// no sample sequence. Once one report commits, suppress conflicting reports
// whose session read started before that snapshot was received. A later,
// non-overlapping read can still advance the device during metadata lookup.
type observationState struct {
	mu       sync.Mutex
	sequence uint64
	pending  []*observationRead
	polls    map[string]observationPoll
	live     map[observationDevice]Stream
}

type newerObservation struct {
	keep  string // Only this item can still be recorded by another connection.
	after bool   // The later read started after the earlier response was received.
}

// An ordered return seen only as an item ID cannot erase a prior stop
// or switch. A newly saved play (keep == "") already owns its own link.
func (newer newerObservation) preservesBreak(item string) bool {
	return newer.after && newer.keep != "" && item != newer.keep
}

type observationRead struct {
	start, through uint64
	superseded     map[observationDevice]newerObservation
	follow         *observationRead
	confirmed      map[observationDevice]string
	hints          map[observationDevice]string
	done           chan struct{}
}

func (state *observationState) begin() *observationRead {
	state.mu.Lock()
	defer state.mu.Unlock()
	if state.polls == nil {
		state.polls = make(map[string]observationPoll)
		state.live = make(map[observationDevice]Stream)
	}
	state.sequence++
	read := &observationRead{start: state.sequence, done: make(chan struct{}), superseded: make(map[observationDevice]newerObservation)}
	state.pending = append(state.pending, read)
	return read
}

// Raw device IDs can only delay a later commit. They never change a play
// until the earlier poll verifies its identity, scope and saved credentials.
func (state *observationState) sampled(read *observationRead, kind string, rows []mediasession.Session) {
	state.mu.Lock()
	defer state.mu.Unlock()
	read.through = state.sequence
	read.hints = make(map[observationDevice]string, len(rows))
	for _, row := range rows {
		if row.DeviceID == "" || row.UserID == "" || row.ServerID == "" {
			continue
		}
		key := observedDevice(kind, strings.ToLower(row.ServerID), row.Device())
		var item string
		if row.NowPlayingItem != nil {
			item = row.NowPlayingItem.ID
		}
		if prior, seen := read.hints[key]; seen && prior != item {
			item = ""
		}
		read.hints[key] = item
	}
}

func (state *observationState) publish(read *observationRead, id string, next observationPoll, devices map[observationDevice]Stream) {
	state.mu.Lock()
	defer state.mu.Unlock()
	close(read.done)
	if read.follow != nil {
		close(read.follow.done)
	}
	state.pending = slices.DeleteFunc(state.pending, func(p *observationRead) bool { return p == read || p == read.follow })
	for _, older := range state.pending {
		if older.start <= read.through {
			for key, stream := range devices {
				// Another connection may be authorized for this same item.
				keep := ""
				if stream.ID == "" {
					keep = stream.nativeItemID
				}
				older.supersede(key, keep, read.start)
			}
		}
		if devices != nil && read.follow != nil && older.start <= read.follow.through {
			for key, item := range read.confirmed {
				older.supersede(key, item, read.follow.start)
			}
		}
	}
	for key, stream := range devices {
		previous := state.live[key]
		if stream.ID != "" && stream.StartedAt == nil && previous.ConnectionID == id && previous.nativeItemID == stream.nativeItemID && state.polls[id].playback == next.playback {
			stream.ID = previous.ID
			devices[key] = stream
		}
	}
	state.polls[id] = next
	maps.DeleteFunc(state.live, func(_ observationDevice, stream Stream) bool { return stream.ConnectionID == id })
	for key, stream := range devices {
		if stream.ID != "" {
			state.live[key] = stream
		} else if stream.nativeItemID != state.live[key].nativeItemID {
			delete(state.live, key)
		}
	}
}

func (read *observationRead) supersede(key observationDevice, keep string, start uint64) {
	previous, ok := read.superseded[key]
	if ok && previous.keep != keep {
		keep = ""
	}
	read.superseded[key] = newerObservation{keep: keep, after: previous.after || read.through != 0 && read.through < start}
}

type previousObservation struct {
	stream  Stream
	elapsed time.Duration
}

// Require consecutive observations on both clocks. UTC timestamps alone
// cannot distinguish a clock correction from a missed recording interval.
func observedElapsed(elapsed, wall, interval time.Duration) time.Duration {
	if min(elapsed, wall) <= 0 || max(elapsed, wall) > interval+time.Second || max(elapsed, wall) >= 2*interval {
		return 0
	}
	return min(elapsed, wall)
}

func (state *observationState) accepted(read *observationRead, snap mediasession.Snapshot, c store.Connection, poll observationPoll, interval time.Duration) ([]mediasession.Session, map[string]previousObservation) {
	state.mu.Lock()
	defer state.mu.Unlock()
	prior := make(map[string]previousObservation)
	rows := snap.Sessions[:0]
	for _, row := range snap.Sessions {
		newer, stale := read.superseded[observedDevice(c.Kind, snap.Server, row.Device())]
		if stale && (row.NowPlayingItem == nil || row.NowPlayingItem.ID != newer.keep) {
			// A confirmation-only return cannot erase a verified earlier
			// stop or switch. Keep just the break, never stale metadata.
			if !newer.preservesBreak(row.ExcludedItemID) {
				continue
			}
			row = mediasession.Session{UserID: row.UserID, DeviceID: row.DeviceID}
		}
		rows = append(rows, row)
	}
	if len(snap.Confirmation) > 0 {
		rows = read.applyConfirmation(c.Kind, snap.Server, rows, snap.Confirmation)
	}
	for _, row := range rows {
		stream, ok := state.live[observedDevice(c.Kind, snap.Server, row.Device())]
		if !ok || row.Ended {
			continue
		}
		// Only adjacent, corroborated Jellyfin observations can measure
		// time, including a pause with no change in position.
		if c.Kind == "jellyfin" && (row.PlayState.PositionTicks == nil || stream.PositionSeconds == nil) {
			continue
		}
		last := state.polls[stream.ConnectionID]
		if stream.ConnectionID == c.ID && last.revision != c.CredentialRevision {
			continue
		}
		// A delayed response can hide a gap between samples, then
		// compress the next pair even when every poll starts on time.
		starts := observedElapsed(poll.at.Sub(last.at), poll.at.UTC().Sub(last.at.UTC()), interval)
		receipts := observedElapsed(poll.received.Sub(last.received), poll.received.UTC().Sub(last.received.UTC()), interval)
		elapsed := min(starts, receipts)
		prior[stream.ID] = previousObservation{stream, elapsed}
	}
	return rows, prior
}

// A second connection may have committed between reads. Keep a later
// stop or switch even when the original sighting is now stale. If the
// confirmation was already in flight, the order is unknown.
func (read *observationRead) applyConfirmation(kind, server string, rows []mediasession.Session, items map[mediasession.Device]string) []mediasession.Session {
	read.confirmed = make(map[observationDevice]string, len(items))
	for device, item := range items {
		key := observedDevice(kind, server, device)
		if newer, stale := read.follow.superseded[key]; stale {
			if !newer.preservesBreak(item) {
				delete(items, device)
				continue
			}
			// Use the confirmation's own order. Preserve only the end of
			// the earlier play, never its position or the other title.
			item = ""
			items[device] = item
		}
		read.confirmed[key] = item
	}
	for i := range rows {
		row := &rows[i]
		id, ok := items[row.Device()]
		if !ok {
			row.PlayState.PositionTicks = nil
			continue
		}
		delete(items, row.Device())
		if row.NowPlayingItem != nil {
			row.Ended = !strings.EqualFold(row.NowPlayingItem.ID, id)
		} else if row.ExcludedItemID != id {
			// At least one of the two reads ended the previous play.
			row.ExcludedItemID = ""
		}
	}
	for device, item := range items {
		rows = append(rows, mediasession.Session{UserID: device.User, DeviceID: device.ID, ExcludedItemID: item})
	}
	return rows
}

func (state *observationState) snapshot() map[string]observationPoll {
	state.mu.Lock()
	defer state.mu.Unlock()
	out := maps.Clone(state.polls)
	for _, stream := range state.live {
		poll := out[stream.ConnectionID]
		poll.streams = append(poll.streams, stream)
		out[stream.ConnectionID] = poll
	}
	return out
}

func (s *Service) readObservations(ctx context.Context, c store.Connection, credential string, read *observationRead, poll *observationPoll, rt store.Runtime) (mediasession.Snapshot, error) {
	if len(c.SelectedLibraries) == 0 {
		return mediasession.Snapshot{}, nil
	}
	sampled := func(rows []mediasession.Session) {
		poll.received = s.now()
		s.observations.sampled(read, c.Kind, rows)
	}
	if c.Kind == "emby" {
		client, err := emby.New(c, credential, 15*time.Second, s.playbackTransport(rt, c.ID))
		if err != nil {
			return mediasession.Snapshot{}, err
		}
		return client.Sessions(ctx, c.SelectedLibraries, sampled)
	}
	client, err := jellyfin.New(c, credential, 15*time.Second, s.playbackTransport(rt, c.ID))
	if err != nil {
		return mediasession.Snapshot{}, err
	}
	first := true
	return client.Sessions(ctx, c.SelectedLibraries, func() func([]mediasession.Session) {
		if first {
			first = false
			return sampled
		}
		read.follow = s.observations.begin()
		return func(rows []mediasession.Session) { s.observations.sampled(read.follow, c.Kind, rows) }
	})
}

// A replay must not inherit a saved completion while an earlier idle
// or different item is still resolving metadata. Only wait for reads
// received before this one began, and never while holding the server lock.
func (s *Service) lockObservation(ctx context.Context, key string, read *observationRead, kind string, snap mediasession.Snapshot) error {
	// Even an excluded item or a device seen only on confirmation can
	// preserve the old link. Order those signals just like a selected item.
	items := make(map[observationDevice]string, len(snap.Sessions))
	for device, item := range snap.Confirmation {
		items[observedDevice(kind, snap.Server, device)] = item
	}
	for _, row := range snap.Sessions {
		item := row.ExcludedItemID
		if row.NowPlayingItem != nil {
			item = row.NowPlayingItem.ID
		}
		items[observedDevice(kind, snap.Server, row.Device())] = item
	}
	// Another poll can create the link while we wait for this lock.
	// Check it under the same lock as the write, including after each wait.
	for {
		if err := s.lock(ctx, key); err != nil {
			return err
		}
		done, err := s.pendingBoundary(ctx, read, items)
		if err == nil && done == nil {
			return nil
		}
		s.unlock(key)
		if err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-done:
		}
	}
}

func (s *Service) pendingBoundary(ctx context.Context, read *observationRead, items map[observationDevice]string) (<-chan struct{}, error) {
	for key, item := range items {
		if item == "" {
			continue
		}
		done := s.observations.earlierChange(read, key, item)
		if done == nil {
			continue
		}
		linked, err := s.db.ObservingItem(ctx, key.viewer, key.device, item)
		if err != nil {
			return nil, err
		}
		if linked {
			return done, nil
		}
	}
	return nil, nil
}

func (state *observationState) earlierChange(read *observationRead, key observationDevice, item string) <-chan struct{} {
	state.mu.Lock()
	defer state.mu.Unlock()
	for _, pending := range state.pending {
		if pending.through == 0 || pending.through >= read.start {
			continue
		}
		if id, seen := pending.hints[key]; seen && id != item {
			return pending.done
		}
	}
	return nil
}

func (s *Service) pollObservations(ctx context.Context, c store.Connection, credential string, rt store.Runtime) (err error) {
	read := s.observations.begin()
	next := observationPoll{playback: rt.Revisions[groups.Playback], revision: c.CredentialRevision, at: s.now()}
	snap, readErr := s.readObservations(ctx, c, credential, read, &next, rt)
	if len(snap.Sessions) > 0 {
		key := "sessions:" + c.Kind + ":" + snap.Server
		err = s.lockObservation(ctx, key, read, c.Kind, snap)
		if err == nil {
			defer s.unlock(key)
		}
	}
	var devices map[observationDevice]Stream
	defer func() {
		if err != nil {
			next = observationPoll{playback: rt.Revisions[groups.Playback], revision: c.CredentialRevision, at: s.now(), failed: true}
		}
		s.observations.publish(read, c.ID, next, devices)
	}()
	if err != nil {
		return err
	}
	if readErr != nil && len(snap.Sessions) == 0 {
		return readErr
	}

	if account := snap.Account; account.ID != "" {
		if err = s.db.RecordAccount(ctx, c, store.Account{Name: account.Name, Administrator: account.Administrator, EveryProfile: account.Everyone}); err != nil {
			return err
		}
	}
	rows, prior := s.observations.accepted(read, snap, c, next, s.plexInterval)
	// A failed follow-up can preserve the first sighting, but never time or live state.
	if readErr != nil {
		prior = nil
	}
	samples := make([]store.Observation, 0, len(rows))
	for _, row := range rows {
		samples = append(samples, observation(c.Kind, snap, row, next.at))
	}
	advance := func(p *store.Play, old store.Play) {
		last := prior[old.NativeID]
		continueObservation(p, old, last.stream, last.elapsed)
	}
	if rt.Option(groups.Playback, groups.Recording) {
		if err = s.db.RecordObservations(ctx, c, snap.Server, samples, advance); err != nil {
			return err
		}
	}
	devices = make(map[observationDevice]Stream, len(samples))
	for i, sample := range samples {
		stream := Stream{nativeItemID: sample.ExcludedItemID}
		if readErr == nil && !sample.Ended && sample.Play.NativeItemID != nil {
			stream = observedStream(c, sample, rows[i].PlayState.IsPaused, next.at)
			stream.nativeItemID = *sample.Play.NativeItemID
			if !rt.Option(groups.Playback, groups.Recording) {
				stream.StartedAt = nil
			}
		}
		devices[observedDevice(c.Kind, snap.Server, rows[i].Device())] = stream
	}
	return readErr
}

func continueObservation(p *store.Play, old store.Play, prior Stream, gap time.Duration) {
	p.NativeID, p.StartedAt, p.StartPositionSeconds = old.NativeID, old.StartedAt, old.StartPositionSeconds
	p.EndedAt = max(p.EndedAt, old.EndedAt)
	p.WatchedSeconds, p.PausedSeconds = old.WatchedSeconds, old.PausedSeconds
	if old.Completed != nil && *old.Completed {
		p.Completed = old.Completed
	}
	if gap <= 0 || prior.State == nil || prior.ObservedAt != old.EndedAt || p.EndedAt <= old.EndedAt {
		return
	}
	elapsed := gap.Seconds()
	if *prior.State == "paused" {
		p.PausedSeconds = new(valueOrZero(old.PausedSeconds) + elapsed)
	} else if prior.PositionSeconds != nil && old.EndPositionSeconds != nil && p.EndPositionSeconds != nil {
		delta := *p.EndPositionSeconds - *old.EndPositionSeconds
		if delta > 0 {
			p.WatchedSeconds = new(valueOrZero(old.WatchedSeconds) + min(delta, elapsed))
		}
	}
}

func observation(kind string, snap mediasession.Snapshot, row mediasession.Session, at time.Time) store.Observation {
	result := store.Observation{Device: row.DeviceID, ExcludedItemID: row.ExcludedItemID, Ended: row.Ended}
	result.Viewer = store.Viewer{NativeID: row.Device().User, Name: cmp.Or(strings.TrimSpace(row.UserName), "Unknown")}
	item := row.NowPlayingItem
	if item == nil {
		return result
	}
	now := at.UTC().Format(store.WatchTimeFormat)
	p := store.Play{ServerKind: kind, ServerID: snap.Server, Source: kind, NativeID: uuid.New().String(), NativeItemID: &item.ID, StartedAt: now, EndedAt: now,
		LibraryID: &row.Library.ID, LibraryName: &row.Library.Name, Title: optional(item.Name), Player: optional(row.DeviceName), Platform: optional(row.Client)}
	switch item.Type {
	case "Movie":
		p.MediaType = new("movie")
		p.TMDBID = providerID(item, "Tmdb")
	case "Episode":
		p.MediaType = new("episode")
		p.TVDBID = providerID(item, "Tvdb")
		p.SeriesTitle = optional(item.SeriesName)
		p.SeasonNumber = item.ParentIndexNumber
		p.EpisodeNumber = item.IndexNumber
	case "Audio":
		p.MediaType = new("track")
		p.SeriesTitle = optional(item.AlbumArtist)
	case "":
	default:
		p.MediaType = new("other")
	}
	switch row.PlayState.PlayMethod {
	case "DirectPlay":
		p.PlayMethod = new("direct_play")
	case "DirectStream":
		p.PlayMethod = new("direct_stream")
	case "Transcode":
		p.PlayMethod = new("transcode")
	}
	duration, pos := item.RunTimeTicks, row.PlayState.PositionTicks
	if duration != nil && *duration > 0 {
		p.DurationSeconds = new(float64(*duration) / 1e7)
	}
	if pos != nil && *pos >= 0 && (p.DurationSeconds == nil || *pos <= *duration) {
		p.EndPositionSeconds = new(float64(*pos) / 1e7)
		p.StartPositionSeconds = p.EndPositionSeconds
		if p.DurationSeconds != nil {
			p.Completed = new(*pos >= *duration-*duration/10)
		}
	}
	result.Play = p
	return result
}

func providerID(item *mediasession.Item, key string) *int64 {
	for k, v := range item.ProviderIDs {
		if strings.EqualFold(k, key) {
			if n, err := strconv.ParseInt(v, 10, 64); err == nil && n > 0 {
				return &n
			}
		}
	}
	return nil
}

func observedStream(c store.Connection, sample store.Observation, paused *bool, at time.Time) Stream {
	p := sample.Play
	stream := Stream{ID: p.NativeID, ConnectionID: c.ID, ServerKind: c.Kind, ServerName: c.Name, ViewerName: sample.Viewer.Name,
		viewer: store.ViewerKey{ServerKind: c.Kind, ServerID: p.ServerID, NativeID: sample.Viewer.NativeID}, MediaType: p.MediaType, TMDBID: p.TMDBID, TVDBID: p.TVDBID,
		SeasonNumber: p.SeasonNumber, EpisodeNumber: p.EpisodeNumber, Title: p.Title, SeriesTitle: p.SeriesTitle, PositionSeconds: p.EndPositionSeconds,
		DurationSeconds: p.DurationSeconds, ObservedAt: at.UTC().Format(store.WatchTimeFormat), StartedAt: &p.StartedAt, PausedSeconds: p.PausedSeconds, PlayMethod: p.PlayMethod,
		Player: p.Player, Platform: p.Platform, RecordedBy: c.Kind}
	if paused != nil {
		stream.State = new("playing")
		if *paused {
			stream.State = new("paused")
		}
	}
	return stream
}
