// SPDX-License-Identifier: GPL-2.0-or-later

package watch

import (
	"cmp"
	"context"
	"fmt"
	"time"
	"uuid"

	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/plex"
	"github.com/curatebrr/curatebrr/internal/store"
)

// maxPositionLag bounds the playing time a later report may still cover, so a stall cannot pay for a seek.
// Plexamp reports its position about every plexReportEvery.
const (
	maxPositionLag  = 20 * time.Second
	plexReportEvery = 15 * time.Second
)

func matchesPlexStream(previous, sample store.PlexStream) bool {
	return previous.SessionKey == sample.SessionKey && previous.RatingKey == sample.RatingKey && previous.Viewer.NativeID == sample.Viewer.NativeID &&
		(previous.PlayerID == "" || sample.PlayerID == "" || previous.PlayerID == sample.PlayerID)
}

// advanceStream consumes one successful poll. Failed polls must never call it.
func advanceStream(previous *store.PlexStream, sample *store.PlexStream, now time.Time, interval time.Duration, afterFailure bool) (*store.PlexStream, *store.ViewerPlay) {
	if previous == nil {
		if sample == nil || sample.LastState == "stopped" {
			return nil, nil
		}
		next := *sample
		next.Play.StartedAt, next.LastSeenAt = now.UTC().Format(store.WatchTimeFormat), now.UTC().Format(store.WatchTimeFormat)
		next.MissedPolls, next.FirstMissingAt = 0, nil
		next.Play.Measured = new(true)
		if next.LastPosition != nil {
			next.Play.StartPositionSeconds = next.LastPosition
			next.Play.WatchedSeconds = new(0.0)
			if *next.LastPosition >= 0 && *next.LastPosition <= interval.Seconds()+1 {
				next.Play.StartPositionSeconds = new(0.0)
				next.Play.WatchedSeconds = new(*next.LastPosition)
			}
		}
		if next.LastState != "" {
			next.Play.PausedSeconds = new(0.0)
		}

		return &next, nil
	}
	next := *previous

	if sample != nil && !matchesPlexStream(next, *sample) {
		opened, _ := advanceStream(nil, sample, now, interval, afterFailure)
		if sample.RatingKey != next.RatingKey && !afterFailure {
			claimed := 0.0
			if opened != nil && sameListener(next, *opened) {
				claimed = valueOrZero(opened.Play.WatchedSeconds)
			}
			finished := finishPlexStreamAtEnd(next, now, interval, claimed)
			carryPlexReporter(next, finished, opened, now, interval)
			return opened, finished
		}
		return opened, finishPlexStream(next)
	}
	if sample == nil {
		if next.MissedPolls == 0 && !afterFailure {
			next.FirstMissingAt = new(now.UTC().Format(store.WatchTimeFormat))
		}
		next.MissedPolls++
		if next.MissedPolls >= 2 {
			if next.FirstMissingAt != nil {
				firstMissing, err := time.Parse(time.RFC3339Nano, *next.FirstMissingAt)
				if err == nil {
					return nil, finishPlexStreamAtEnd(next, firstMissing, interval, 0)
				}
			}
			return nil, finishPlexStream(next)
		}
		return &next, nil
	}
	next.Play.LibraryID = cmp.Or(next.Play.LibraryID, sample.Play.LibraryID)
	next.Play.LibraryName = cmp.Or(next.Play.LibraryName, sample.Play.LibraryName)
	if sample.LastState == "stopped" {
		return nil, finishPlexStream(next)
	}
	lastSeen, _ := time.Parse(time.RFC3339Nano, next.LastSeenAt)
	lag := next.PositionLag
	wall := max(0, now.Sub(lastSeen).Seconds())
	elapsed := wall + lag
	watched := 0.0
	next.PositionLag = 0
	next.PositionInterrupted = next.PositionInterrupted || afterFailure || next.MissedPolls > 0
	if next.LastPosition != nil && sample.LastPosition != nil {
		watched = min(max(*sample.LastPosition-*next.LastPosition, 0), elapsed)
		next.Play.WatchedSeconds = new(valueOrZero(next.Play.WatchedSeconds) + watched)
		// A client that reports less often than the recorder polls leaves the position standing between two healthy polls.
		// Only that time may pay for a later jump, so a position that moves every poll keeps the poll's wall time as its cap.
		playing := next.LastState == "playing" && sample.LastState == "playing"
		healthy := !afterFailure && next.MissedPolls == 0
		startedAt, err := time.Parse(time.RFC3339Nano, next.Play.StartedAt)
		sinceFirstPoll := now.Sub(startedAt).Seconds()
		// unplayed is the playing time not yet credited since the stream began, plus up to before of play ahead of the first poll
		// for an item first seen near its start.
		unplayed := func(before float64) float64 {
			if err != nil || valueOrZero(next.Play.StartPositionSeconds) != 0 {
				before = 0
			}
			return sinceFirstPoll + before - *next.Play.WatchedSeconds - valueOrZero(next.Play.PausedSeconds) - next.UncountedStart
		}
		if *sample.LastPosition == *next.LastPosition && playing && healthy {
			next.PositionLag = elapsed
			if !next.PositionStalled && err == nil {
				// The first stall shows a slower reporter, so what its earlier reports ran ahead of the polls was played before the first poll,
				// and its reports may trail all the playing time not yet credited. Reports that never ran ahead began less than one report
				// before this poll.
				before := interval.Seconds()
				if next.UncountedStart == 0 {
					before = min(before, max(0, plexReportEvery.Seconds()-sinceFirstPoll))
				}
				next.Play.WatchedSeconds = new(*next.Play.WatchedSeconds + next.UncountedStart)
				next.UncountedStart = 0
				// Only an early stall with no failed or missed poll since the play began may claim time from before it.
				if !next.PositionInterrupted && sinceFirstPoll <= 2*interval.Seconds()+1 {
					next.PositionLag = max(elapsed, unplayed(before))
				}
			}
			next.PositionLag, next.PositionStalled = min(next.PositionLag, maxPositionLag.Seconds()), true
		} else {
			next.PositionLag = min(lag, elapsed-watched)
			if playing && healthy && next.ReclaimablePause > 0 {
				// A jump the elapsed time cannot pay for was played while the stream was charged as paused.
				reclaimed := max(0, min(*sample.LastPosition-*next.LastPosition-watched, next.ReclaimablePause, valueOrZero(next.Play.PausedSeconds)))
				next.ReclaimablePause -= reclaimed
				next.Play.WatchedSeconds = new(*next.Play.WatchedSeconds + reclaimed)
				next.Play.PausedSeconds = new(valueOrZero(next.Play.PausedSeconds) - reclaimed)
			}
			if playing && healthy && !next.PositionStalled {
				// Hold it until then, never more than the one interval before the first poll, so a seek on a client that reports every poll counts nothing more.
				next.UncountedStart = min(next.UncountedStart+max(0, min(*sample.LastPosition-*next.LastPosition-watched, unplayed(interval.Seconds()))), interval.Seconds())
			}
		}
	}
	paused := next.LastState == "paused" || sample.LastState == "paused"
	if afterFailure {
		paused = next.LastState == "paused" && sample.LastState == "paused"
	}
	if paused {
		// Time a slower reporter's position trailed was played, so a jump it pays for leaves no pause.
		charged := max(0, wall-watched)
		next.Play.PausedSeconds = new(valueOrZero(next.Play.PausedSeconds) + charged)
		// A slower reporter may have played part of the poll in which it paused or resumed before its position showed it.
		if next.PositionStalled && next.LastState != sample.LastState && !afterFailure && next.MissedPolls == 0 {
			next.ReclaimablePause = min(next.ReclaimablePause+charged, 2*interval.Seconds())
		}
	}
	if paused || sample.LastState == "paused" {
		next.PositionLag = 0
	}

	next.PlayerID = cmp.Or(sample.PlayerID, next.PlayerID)
	next.LastPosition, next.LastState = sample.LastPosition, sample.LastState
	next.LastSeenAt, next.MissedPolls, next.FirstMissingAt = now.UTC().Format(store.WatchTimeFormat), 0, nil
	return &next, nil
}

func valueOrZero(v *float64) float64 {
	if v == nil {
		return 0
	}
	return *v
}

func seconds(ms *float64) *float64 {
	if ms == nil {
		return nil
	}
	return new(*ms / 1000)
}

func plexSample(c store.Connection, serverID string, item plex.WatchItem, identity store.Play) store.PlexStream {
	p := identity
	p.NativeItemID = optional(item.RatingKey)
	p.LibraryID, p.LibraryName = optional(item.LibraryID()), optional(item.LibrarySectionTitle)
	p.ServerKind, p.ServerID, p.Source = "plex", serverID, "recorder"
	p.Title, p.SeriesTitle = cmp.Or(p.Title, optional(item.Title)), cmp.Or(p.SeriesTitle, optional(item.GrandparentTitle))
	p.DurationSeconds = seconds(item.Duration)
	p.Player, p.Platform, p.ClientIP = optional(cmp.Or(item.Player.Title, item.Player.Product)), optional(item.Player.Platform), optional(item.Player.Address)
	switch item.Session.Location {
	case "lan":
		p.StreamLocation = new("local")
	case "wan":
		p.StreamLocation = new("remote")
	case "":
		if item.Session.ID == "" && item.Player.Local != nil {
			p.StreamLocation = new("remote")
			if *item.Player.Local {
				p.StreamLocation = new("local")
			}
		}
	}
	if item.TranscodeSession != nil {
		switch {
		case item.TranscodeSession.VideoDecision == "transcode" || item.TranscodeSession.AudioDecision == "transcode":
			p.PlayMethod = new("transcode")
		case item.TranscodeSession.VideoDecision == "copy" || item.TranscodeSession.AudioDecision == "copy":
			p.PlayMethod = new("direct_stream")
		default:
			p.PlayMethod = new("direct_play")
		}
	} else {
		p.PlayMethod = new("direct_play")
	}
	return store.PlexStream{ConnectionID: c.ID, SessionID: item.Session.ID, SessionKey: item.SessionKey, PlayerID: item.Player.MachineIdentifier, RatingKey: item.RatingKey, Viewer: store.Viewer{NativeID: item.User.ID.String(), Name: item.User.Title}, Play: p, LastState: item.Player.State, LastPosition: seconds(item.ViewOffset)}
}

func (s *Service) pollPlex(ctx context.Context, c store.Connection, credential string, rt store.RuntimeHistory) (err error) {
	var live []Stream
	var locked string
	defer func() {
		s.plexPollFinished(c.ID, err, rt.Revisions[groups.Playback], live)
		if locked != "" {
			s.unlock(locked)
		}
	}()
	client, err := plex.New(c, credential, 15*time.Second, s.log, s.playbackTransport(rt.Runtime, c.ID))
	if err != nil {
		return err
	}
	serverID, afterFailure, err := s.plexIdentity(ctx, c, client)
	if err != nil {
		return err
	}
	if err := s.lock(ctx, "plex-server:"+serverID); err != nil {
		return err
	}
	locked = "plex-server:" + serverID
	if !rt.Option(groups.Playback, groups.Recording) {
		if !s.livePlexOwner(rt.Runtime, c.ID, serverID) {
			return nil
		}
		poll, err := client.Sessions(ctx)
		if err != nil {
			return err
		}
		live = make([]Stream, 0, len(poll.Items))
		for _, item := range poll.Items {
			sample := plexSample(c, serverID, item, plexIdentity(item, plex.WatchItem{}))
			if sample.LastState == "stopped" {
				continue
			}
			sample.LastSeenAt = s.now().UTC().Format(store.WatchTimeFormat)
			stream := plexStream(c, sample)
			stream.StartedAt = nil
			live = append(live, stream)
		}
		return nil
	}
	owner, err := s.db.PlexRecorderOwner(ctx, c, serverID)
	if err != nil {
		return err
	}
	var poll plex.SessionPoll
	if owner == c.ID {
		poll, err = client.Sessions(ctx)
		if err != nil {
			return err
		}
	}
	now := s.now()
	s.cacheMu.Lock()
	lastFailureAt := s.plexServers[c.ID].LastFailureAt
	s.cacheMu.Unlock()
	previous, err := s.db.PlexRecorderStreams(ctx, c.ID, serverID)
	if err != nil {
		return err
	}
	old := make(map[string]store.PlexStream)
	streams := []store.PlexStream{}
	plays := []store.ViewerPlay{}
	for _, row := range previous {
		if row.Play.ServerID != serverID {
			if row.ConnectionID == c.ID {
				plays = append(plays, *finishPlexStream(row))
			}
			continue
		}
		if _, seen := old[row.SessionKey]; !seen {
			row.ConnectionID = c.ID
			old[row.SessionKey] = row
		}
	}
	if owner != c.ID {
		if err := s.db.SavePlexPoll(ctx, c, serverID, owner, nil, plays); err != nil {
			return err
		}
		return s.db.SaveWatchStatus(ctx, c, "Duplicate Plex server; recorded by "+owner, nil)
	}
	accept := func(next *store.PlexStream, finished *store.ViewerPlay, key string) {
		if next != nil {
			streams = append(streams, *next)
		}
		if finished != nil {
			if finished.Play.MediaType != nil && *finished.Play.MediaType == "episode" && finished.Play.TVDBID == nil {
				// A retry that still lacks the series keeps the identity already recorded.
				if identity := s.plexTitle(ctx, client, serverID, key, plex.WatchItem{RatingKey: key, Type: "episode"}); identity.TVDBID != nil {
					applyPlexTitle(&finished.Play, identity)
				}
			}
			start, _ := time.Parse(time.RFC3339Nano, finished.Play.StartedAt)
			end, _ := time.Parse(time.RFC3339Nano, finished.Play.EndedAt)
			viewed, readErr := client.Viewed(ctx, key, finished.Viewer.NativeID, start, end)
			if readErr == nil {
				finished.Play.Completed = &viewed
			} else {
				finished.Play.Completed = nil
				s.log.Warn().Err(readErr).Str("ratingKey", key).Msg("Plex viewer history unavailable")
			}
			plays = append(plays, *finished)
		}
	}
	for key := range poll.SkippedKeys {
		if prior, ok := old[key]; ok {
			streams = append(streams, prior)
			delete(old, key)
		}
	}
	for _, item := range poll.Items {
		prior, found := old[item.SessionKey]
		var before *store.PlexStream
		if found {
			before = &prior
		}
		sample := plexSample(c, serverID, item, prior.Play)
		if found && matchesPlexStream(prior, sample) {
			sample.SessionID = prior.SessionID
		} else {
			sample = plexSample(c, serverID, item, s.plexTitle(ctx, client, serverID, item.RatingKey, item))
			if sample.SessionID == "" {
				sample.SessionID = "curatebrr:" + uuid.New().String()
			}
		}
		intervalFailed := afterFailure
		if before != nil {
			lastSeen, _ := time.Parse(time.RFC3339Nano, before.LastSeenAt)
			intervalFailed = intervalFailed || lastFailureAt.After(lastSeen)
		}
		next, finished := advanceStream(before, &sample, now, s.plexInterval, intervalFailed)
		if !found && next != nil && next.LastPosition != nil && now.Sub(rt.Since(groups.Playback, c.ID)) <= s.plexInterval+time.Second {
			next.Play.StartPositionSeconds = next.LastPosition
			next.Play.WatchedSeconds = new(0.0)
		}
		accept(next, finished, prior.RatingKey)
		delete(old, item.SessionKey)
	}
	for _, prior := range old {
		lastSeen, _ := time.Parse(time.RFC3339Nano, prior.LastSeenAt)
		intervalFailed := afterFailure || lastFailureAt.After(lastSeen)
		next, finished := advanceStream(&prior, nil, now, s.plexInterval, intervalFailed)
		accept(next, finished, prior.RatingKey)
	}
	if err := s.db.SavePlexPoll(ctx, c, serverID, owner, streams, plays); err != nil {
		return err
	}
	status := "OK"
	if poll.Skipped > 0 {
		status = fmt.Sprintf("OK, %d malformed Plex streams skipped", poll.Skipped)
	}
	return s.db.SaveWatchStatus(ctx, c, status, nil)
}

func finishPlexStream(row store.PlexStream) *store.ViewerPlay {
	p := row.Play
	started, _ := time.Parse(time.RFC3339Nano, p.StartedAt)
	p.NativeID = fmt.Sprintf("%s:%s:%d", row.SessionID, row.RatingKey, started.Unix())
	p.EndedAt, p.EndPositionSeconds = row.LastSeenAt, row.LastPosition
	return &store.ViewerPlay{Viewer: row.Viewer, Play: p}
}

// sameListener reports whether the next item on a session belongs to the same viewer on the same player.
func sameListener(previous, opened store.PlexStream) bool {
	return previous.Viewer.NativeID == opened.Viewer.NativeID && (previous.PlayerID == "" || opened.PlayerID == "" || previous.PlayerID == opened.PlayerID)
}

// carryPlexReporter keeps a slower reporter's standing on the next item it plays back to back, since a short item may end before its position stands still.
// The new item may claim what is left of the interval after the previous item's credited end.
func carryPlexReporter(previous store.PlexStream, finished *store.ViewerPlay, opened *store.PlexStream, now time.Time, interval time.Duration) {
	if opened == nil || !previous.PositionStalled || previous.LastState != "playing" || opened.LastState != "playing" || !sameListener(previous, *opened) {
		return
	}
	lastSeen, err := time.Parse(time.RFC3339Nano, previous.LastSeenAt)
	gap := now.Sub(lastSeen)
	if err != nil || gap < 0 || gap > interval+time.Second {
		return
	}
	opened.PositionStalled = true
	if valueOrZero(opened.Play.StartPositionSeconds) != 0 || opened.Play.WatchedSeconds == nil {
		return
	}
	tail := max(0, valueOrZero(finished.Play.WatchedSeconds)-valueOrZero(previous.Play.WatchedSeconds)-previous.PositionLag)
	head := min(gap.Seconds(), interval.Seconds()) - tail - *opened.Play.WatchedSeconds
	opened.PositionLag = min(max(0, head), maxPositionLag.Seconds())
}

// finishPlexStreamAtEnd accounts for an item ending between two healthy polls.
// claimed is what the next item already credited from the same gap.
func finishPlexStreamAtEnd(row store.PlexStream, firstGone time.Time, interval time.Duration, claimed float64) *store.ViewerPlay {
	finished := finishPlexStream(row)
	lastSeen, err := time.Parse(time.RFC3339Nano, row.LastSeenAt)
	gap := firstGone.Sub(lastSeen)
	if err != nil || gap < 0 || gap > interval+time.Second || row.LastPosition == nil || row.Play.DurationSeconds == nil {
		return finished
	}
	remaining := *row.Play.DurationSeconds - *row.LastPosition
	since := min(gap.Seconds(), interval.Seconds())
	// A slower reporter's last report trails the playhead, and Plexamp often moves on well before the listed end,
	// so a playing slower reporter is credited wherever it moved on, but never more than the time that could have passed
	// and the next item has not already claimed.
	slower := row.PositionStalled && row.LastState == "playing"
	if remaining >= 0 && (remaining <= since || slower) {
		played := min(remaining, since+row.PositionLag)
		if slower {
			played = min(remaining, max(0, since+row.PositionLag-claimed))
		}
		finished.Play.WatchedSeconds = new(valueOrZero(row.Play.WatchedSeconds) + played)
		finished.Play.EndPositionSeconds = new(*row.LastPosition + played)
		if played == remaining {
			finished.Play.EndPositionSeconds = row.Play.DurationSeconds
		}
	}
	return finished
}
