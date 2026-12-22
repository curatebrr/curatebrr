// SPDX-License-Identifier: GPL-2.0-or-later

package watch

import (
	"cmp"
	"context"
	"math"
	"slices"
	"sync"
	"time"

	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/silo"
	"github.com/curatebrr/curatebrr/internal/store"
)

// SiloSessionTTL is the shortest interval between two live session reads of one Silo connection.
const SiloSessionTTL = 5 * time.Second

// StreamCheckInterval is how often RunStreams rereads streams while a client listens. It is
// shorter than SiloSessionTTL so a Silo read starts as soon as the interval since the last
// one has passed, rather than waiting for the next tick.
const StreamCheckInterval = time.Second

// Stream is one title playing on a media server now. Nil fields were not reported.
type Stream struct {
	ID              string   `json:"id"`
	ConnectionID    string   `json:"connectionId"`
	ServerKind      string   `json:"serverKind"`
	ServerName      string   `json:"serverName"`
	ViewerID        *int64   `json:"viewerId"`
	ViewerName      string   `json:"viewerName"`
	MediaType       *string  `json:"mediaType"`
	TMDBID          *int64   `json:"tmdbId"`
	TVDBID          *int64   `json:"tvdbId"`
	SeasonNumber    *int64   `json:"seasonNumber"`
	EpisodeNumber   *int64   `json:"episodeNumber"`
	Title           *string  `json:"title"`
	SeriesTitle     *string  `json:"seriesTitle"`
	State           *string  `json:"state"`
	PositionSeconds *float64 `json:"positionSeconds"`
	DurationSeconds *float64 `json:"durationSeconds"`
	ObservedAt      string   `json:"observedAt"`
	StartedAt       *string  `json:"startedAt"`
	PausedSeconds   *float64 `json:"pausedSeconds"`
	PlayMethod      *string  `json:"playMethod"`
	Player          *string  `json:"player"`
	Platform        *string  `json:"platform"`
	ClientIP        *string  `json:"clientIp"`
	StreamLocation  *string  `json:"streamLocation"`
	// RecordedBy names the source of the saved play.
	RecordedBy string `json:"recordedBy"`

	ArtworkTrack *store.Play `json:"-"`

	viewer       store.ViewerKey
	nativeItemID string
}

// StreamServer says whether one media server connection could be read.
// Count is nil when it could not, because its streams are then Unknown.
type StreamServer struct {
	ConnectionID string  `json:"connectionId"`
	Kind         string  `json:"kind"`
	Name         string  `json:"name"`
	Available    bool    `json:"available"`
	FailedAt     *string `json:"failedAt"`
	Count        *int    `json:"count"`
}

// StreamList merges every media server's streams, oldest start first.
// Count is nil unless every media server answered.
type StreamList struct {
	Items   []Stream       `json:"items"`
	Servers []StreamServer `json:"servers"`
	Count   *int           `json:"count"`
}

// siloStreamWait bounds how long a stream list waits on a Silo read. Past it that Silo shows
// as Unknown, so a slow Silo never holds Plex streams or the count, and the read
// finishes for the next list.
const siloStreamWait = time.Second

// siloRead is one live read of a Silo connection. Its result fields are set before done closes.
type siloRead struct {
	revision string
	playback int64
	at       time.Time // when the read started
	// finishedAt is when the read completed. The next read waits SiloSessionTTL from it,
	// so a slow identity or sessions request neither brings Silo's reads closer together
	// nor discards the result as soon as it arrives. Read only after done closes.
	finishedAt time.Time
	done       chan struct{}
	serverID   string // the installation, read once per stored endpoint and credential
	identity   string // the endpoint and credential revision serverID was read from
	sessions   []silo.Session
	failed     bool
}

type streamWatch struct {
	ctx       context.Context
	cancel    context.CancelFunc
	reads     sync.WaitGroup
	mu        sync.Mutex // guards silo
	silo      map[string]*siloRead
	changeMu  sync.Mutex
	change    chan struct{}
	listeners int
	last      *StreamList
}

// StopStreams cancels and joins all shared reads after callers have returned,
// including reads displaced from the cache by a connection change.
func (s *Service) StopStreams() {
	s.live.cancel()
	s.live.reads.Wait()
}

// Streams lists live samples from eligible servers, sharing Silo reads for SiloSessionTTL.
func (s *Service) Streams(ctx context.Context) (StreamList, error) {
	connections, err := s.db.Connections(ctx)
	if err != nil {
		return StreamList{}, err
	}
	rt, err := s.db.Runtime(ctx)
	if err != nil {
		return StreamList{}, err
	}
	var recorded []store.PlexStream
	if rt.Option(groups.Playback, groups.Recording) {
		recorded, err = s.db.AllPlexStreams(ctx)
		if err != nil {
			return StreamList{}, err
		}
	}
	observed := s.observations.snapshot()
	now := s.now()
	reads := s.siloReads(connections, now, rt)
	wait, cancel := context.WithTimeout(ctx, s.siloWait)
	defer cancel()
	list := StreamList{Items: []Stream{}, Servers: []StreamServer{}}
	complete := true
	for _, c := range connections {
		if !rt.Allows(groups.Playback, c.ID) {
			continue
		}
		server := StreamServer{ConnectionID: c.ID, Kind: c.Kind, Name: c.Name}
		var streams []Stream
		switch c.Kind {
		case "jellyfin", "emby":
			poll, ok := observed[c.ID]
			server.Available = ok && poll.playback == rt.Revisions[groups.Playback] && !poll.failed && poll.revision == c.CredentialRevision && !now.Before(poll.at) && now.Sub(poll.at) <= s.plexInterval+time.Second
			if !server.Available {
				server.FailedAt = timestamp(poll.at)
				break
			}
			streams = poll.streams
		case "plex":
			s.cacheMu.Lock()
			state := s.plexServers[c.ID]
			s.cacheMu.Unlock()
			server.Available = state.Polled && state.Playback == rt.Revisions[groups.Playback] && state.CredentialRevision == c.CredentialRevision && !state.Failed && now.Sub(state.PolledAt) <= 3*s.plexInterval
			if !server.Available {
				server.FailedAt = timestamp(cmp.Or(state.LastFailureAt, state.PolledAt))
			}
			if !rt.Option(groups.Playback, groups.Recording) {
				streams = slices.Clone(state.Live)
				break
			}
			for _, row := range recorded {
				if row.ConnectionID == c.ID {
					streams = append(streams, plexStream(c, row))
				}
			}
		case "silo":
			read := reads[c.ID]
			server.Available = read.playback == rt.Revisions[groups.Playback] && finished(wait, read) && !read.failed
			if !server.Available {
				server.FailedAt = timestamp(read.at)
				break
			}
			for _, session := range read.sessions {
				streams = append(streams, siloStream(c, read.serverID, session, read.at))
			}
		default:
			continue
		}
		list.Servers = append(list.Servers, server)
		if !server.Available {
			complete = false
			continue
		}
		server.Count = new(len(streams))
		list.Servers[len(list.Servers)-1] = server
		list.Items = append(list.Items, streams...)
	}
	if complete {
		list.Count = new(len(list.Items))
	}
	if err := s.resolveViewers(ctx, list.Items); err != nil {
		return StreamList{}, err
	}
	slices.SortStableFunc(list.Items, func(a, b Stream) int {
		return cmp.Or(cmp.Compare(valueOr(a.StartedAt, a.ObservedAt), valueOr(b.StartedAt, b.ObservedAt)), cmp.Compare(a.ID, b.ID))
	})
	// Connection IDs are random, so servers sort by kind and name.
	slices.SortFunc(list.Servers, func(a, b StreamServer) int {
		return cmp.Or(cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.Name, b.Name), cmp.Compare(a.ConnectionID, b.ConnectionID))
	})
	current, err := s.db.Runtime(ctx)
	if err != nil {
		return StreamList{}, err
	}
	if current.Revisions[groups.Playback] != rt.Revisions[groups.Playback] {
		return StreamList{}, store.ErrPaused
	}
	s.announce(list)
	return list, nil
}

func (s *Service) resolveViewers(ctx context.Context, streams []Stream) error {
	viewers := map[store.ViewerKey]store.StreamViewer{}
	for i := range streams {
		key := streams[i].viewer
		if key.ServerID == "" {
			continue
		}
		viewer, seen := viewers[key]
		if !seen {
			found, err := s.db.ResolveStreamViewer(ctx, key)
			if err != nil {
				return err
			}
			viewer, viewers[key] = found, found
		}
		streams[i].ViewerID = viewer.ID
		streams[i].ViewerName = cmp.Or(viewer.Username, streams[i].ViewerName)
	}
	return nil
}

// siloReads returns each Silo connection's current read. A new read starts only when the
// last one finished SiloSessionTTL ago, or when the connection changed.
func (s *Service) siloReads(connections []store.Connection, now time.Time, rt store.Runtime) map[string]*siloRead {
	s.live.mu.Lock()
	defer s.live.mu.Unlock()
	reads := map[string]*siloRead{}
	for _, c := range connections {
		if c.Kind != "silo" {
			continue
		}
		revision := c.Revision + "\x00" + c.CredentialRevision
		read := s.live.silo[c.ID]
		if !rt.Allows(groups.Playback, c.ID) {
			if read != nil && (!isClosed(read.done) || now.Sub(read.finishedAt) < SiloSessionTTL) {
				reads[c.ID] = read
			}
			continue
		}
		if read == nil || read.revision != revision || (isClosed(read.done) && now.Sub(read.finishedAt) >= SiloSessionTTL) {
			next := &siloRead{playback: rt.Revisions[groups.Playback], revision: revision, at: now, done: make(chan struct{})}
			if read != nil && read.playback == rt.Revisions[groups.Playback] && read.revision == revision {
				next.serverID, next.identity = read.serverID, read.identity
			}
			read = next
			// Every caller shares the read, so the caller that starts it must not cancel it.
			s.live.reads.Go(func() { s.readSilo(s.live.ctx, c.ID, read, rt) })
		}
		reads[c.ID] = read
	}
	s.live.silo = reads
	return reads
}

// readSilo reads one Silo connection with the endpoint and credential stored together.
func (s *Service) readSilo(ctx context.Context, id string, read *siloRead, rt store.Runtime) {
	defer func() {
		read.finishedAt = s.now()
		close(read.done)
	}()
	c, credential, err := s.db.ConnectionWithCredential(ctx, id)
	var client *silo.Client
	if err == nil {
		client, err = silo.New(c, credential, SiloSessionTTL, s.log, s.playbackTransport(rt, id))
	}
	if err == nil {
		// The identity belongs to the endpoint loaded with the credential, which can be
		// newer than the connection list this read was started from.
		if identity := c.Revision + "\x00" + c.CredentialRevision; read.identity != identity {
			read.serverID, read.identity = "", identity
		}
		if read.serverID == "" {
			// Without the installation's identity the sessions still show, linked to no viewer.
			var identityErr error
			if read.serverID, identityErr = client.Identity(ctx); identityErr != nil {
				s.log.Warn().Err(identityErr).Str("connectionId", id).Msg("Silo identity unavailable")
			}
		}
	}
	if err == nil {
		read.sessions, err = client.Sessions(ctx)
	}
	read.failed = err != nil
	if err != nil {
		s.log.Warn().Err(err).Str("connectionId", id).Msg("Silo sessions unavailable")
	}
}

// finished waits for a read until wait ends and reports whether it completed.
func finished(wait context.Context, read *siloRead) bool {
	select {
	case <-read.done:
		return true
	case <-wait.Done():
		return isClosed(read.done)
	}
}

func isClosed(ch <-chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

func plexStream(c store.Connection, row store.PlexStream) Stream {
	p := row.Play
	stream := Stream{
		ID: "plex:" + c.ID + ":" + row.SessionKey, ConnectionID: c.ID, ServerKind: "plex", ServerName: c.Name,
		ViewerName: row.Viewer.Name, MediaType: p.MediaType, TMDBID: p.TMDBID, TVDBID: p.TVDBID,
		SeasonNumber: p.SeasonNumber, EpisodeNumber: p.EpisodeNumber, Title: p.Title, SeriesTitle: p.SeriesTitle,
		PositionSeconds: row.LastPosition, DurationSeconds: p.DurationSeconds, ObservedAt: row.LastSeenAt,
		StartedAt: &p.StartedAt, PausedSeconds: p.PausedSeconds, PlayMethod: p.PlayMethod, Player: p.Player,
		Platform: p.Platform, ClientIP: p.ClientIP, StreamLocation: p.StreamLocation, RecordedBy: "recorder",
		viewer: store.ViewerKey{ServerKind: "plex", ServerID: p.ServerID, NativeID: row.Viewer.NativeID},
	}
	if p.MediaType != nil && *p.MediaType == "track" {
		p.NativeItemID = new(row.RatingKey)
		stream.ArtworkTrack = &p
	}
	switch row.LastState {
	case "playing", "paused", "buffering":
		stream.State = new(row.LastState)
	}
	return stream
}

// siloStream links the session's viewer only through serverID, the installation that reported it,
// so a repointed connection never joins one installation's sessions to another's viewers.
func siloStream(c store.Connection, serverID string, e silo.Session, readAt time.Time) Stream {
	identity, _ := titleIdentity(e.MediaItemID, e.MediaType)
	stream := Stream{
		ID: "silo:" + c.ID + ":" + e.SessionID, ConnectionID: c.ID, ServerKind: "silo", ServerName: c.Name,
		ViewerName: cmp.Or(e.ProfileName, e.Username), MediaType: identity.MediaType, TMDBID: identity.TMDBID,
		TVDBID: identity.TVDBID, SeasonNumber: cmp.Or(identity.SeasonNumber, e.SeasonNumber),
		EpisodeNumber: cmp.Or(identity.EpisodeNumber, e.EpisodeNumber), Title: optional(e.MediaTitle),
		SeriesTitle: optional(e.SeriesTitle), PositionSeconds: e.PositionSeconds, DurationSeconds: e.FileDuration,
		ObservedAt: readAt.UTC().Format(store.WatchTimeFormat), Player: optional(e.ClientName),
		Platform: optional(e.DevicePlatform), ClientIP: optional(e.ClientIP), RecordedBy: "silo",
	}
	if serverID != "" {
		stream.viewer = store.ViewerKey{ServerKind: "silo", ServerID: serverID, NativeID: e.UserID + "/" + e.ProfileID}
	}
	if at, err := time.Parse(time.RFC3339Nano, e.StartedAt); err == nil {
		stream.StartedAt = new(at.UTC().Format(store.WatchTimeFormat))
	}
	if at, err := time.Parse(time.RFC3339Nano, e.UpdatedAt); err == nil && !at.After(readAt) {
		stream.ObservedAt = at.UTC().Format(store.WatchTimeFormat)
	}
	if e.IsPaused != nil {
		stream.State = new("playing")
		if *e.IsPaused {
			stream.State = new("paused")
		}
	}
	switch cmp.Or(e.EffectivePlayMethod, e.PlayMethod) {
	case "direct", "direct_play":
		stream.PlayMethod = new("direct_play")
	case "remux", "direct_stream":
		stream.PlayMethod = new("direct_stream")
	case "transcode":
		stream.PlayMethod = new("transcode")
	}
	if e.StreamLocation == "local" || e.StreamLocation == "remote" {
		stream.StreamLocation = new(e.StreamLocation)
	}
	return stream
}

func timestamp(at time.Time) *string {
	if at.IsZero() {
		return nil
	}
	return new(at.UTC().Format(time.RFC3339))
}

func valueOr(v *string, fallback string) string {
	if v == nil {
		return fallback
	}
	return *v
}

// ListenStreams keeps streams watched while a live client is connected.
// The returned function releases the listener.
func (s *Service) ListenStreams() func() {
	s.live.changeMu.Lock()
	s.live.listeners++
	s.live.changeMu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			s.live.changeMu.Lock()
			s.live.listeners--
			s.live.changeMu.Unlock()
		})
	}
}

// StreamChanges is closed when the streams a client shows have changed.
func (s *Service) StreamChanges() <-chan struct{} {
	s.live.changeMu.Lock()
	defer s.live.changeMu.Unlock()
	if s.live.change == nil {
		s.live.change = make(chan struct{})
	}
	return s.live.change
}

// announce tells live clients to refetch when a list differs from the last one any caller
// received. Comparing every list, the clients' own reads included, means a change after
// any client's read reaches that client.
func (s *Service) announce(list StreamList) {
	s.live.changeMu.Lock()
	defer s.live.changeMu.Unlock()
	if s.live.last != nil && !streamsChanged(*s.live.last, list) {
		return
	}
	s.live.last = &list
	if s.live.change != nil {
		close(s.live.change)
		s.live.change = nil
	}
}

// RunStreams rereads streams on each tick while a client listens, and announces changes.
// Without listeners it reads nothing, so an idle curatebrr never asks Silo for sessions.
func (s *Service) RunStreams(ctx context.Context, ticks <-chan time.Time) {
	for {
		select {
		case <-ctx.Done():
			return
		case _, ok := <-ticks:
			if !ok {
				return
			}
			s.checkStreams(ctx)
		}
	}
}

func (s *Service) checkStreams(ctx context.Context) {
	s.live.changeMu.Lock()
	listening := s.live.listeners > 0
	s.live.changeMu.Unlock()
	if !listening {
		return
	}
	if _, err := s.Streams(ctx); err != nil {
		s.log.Warn().Err(err).Msg("Streams unavailable")
	}
}

// positionDrift is how far a position may move from where steady playback puts it before clients refetch.
const positionDrift = 15.0

// streamsChanged ignores positions that advance as playback predicts, so a client
// that advances playing positions itself only refetches on a visible change.
func streamsChanged(before, after StreamList) bool {
	if !slices.EqualFunc(before.Servers, after.Servers, func(a, b StreamServer) bool {
		return a.ConnectionID == b.ConnectionID && a.Available == b.Available && a.Name == b.Name
	}) || len(before.Items) != len(after.Items) {
		return true
	}
	for i, a := range before.Items {
		b := after.Items[i]
		if a.ID != b.ID || a.ViewerName != b.ViewerName || !same(a.ViewerID, b.ViewerID) ||
			!same(a.State, b.State) || !same(a.Title, b.Title) || !same(a.SeriesTitle, b.SeriesTitle) ||
			!same(a.PlayMethod, b.PlayMethod) || !same(a.StreamLocation, b.StreamLocation) ||
			!same(a.Player, b.Player) || !same(a.DurationSeconds, b.DurationSeconds) || (a.PositionSeconds == nil) != (b.PositionSeconds == nil) {
			return true
		}
		if a.PositionSeconds == nil {
			continue
		}
		// Observed positions are held still in the UI until the next read.
		if a.RecordedBy == "jellyfin" || a.RecordedBy == "emby" {
			if *a.PositionSeconds != *b.PositionSeconds {
				return true
			}
			continue
		}
		expected := *a.PositionSeconds
		if a.State != nil && *a.State == "playing" {
			from, errA := time.Parse(time.RFC3339Nano, a.ObservedAt)
			to, errB := time.Parse(time.RFC3339Nano, b.ObservedAt)
			if errA == nil && errB == nil {
				expected += max(0, to.Sub(from).Seconds())
			}
		}
		if math.Abs(*b.PositionSeconds-expected) > positionDrift {
			return true
		}
	}
	return false
}

func same[T comparable](a, b *T) bool {
	return (a == nil && b == nil) || (a != nil && b != nil && *a == *b)
}
