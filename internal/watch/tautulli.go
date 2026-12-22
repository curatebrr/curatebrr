// SPDX-License-Identifier: GPL-2.0-or-later

package watch

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/curatebrr/curatebrr/internal/plex"
	"github.com/curatebrr/curatebrr/internal/silo"
	"github.com/curatebrr/curatebrr/internal/store"
	"github.com/curatebrr/curatebrr/internal/tautulli"
)

func (s *Service) importTautulli(ctx context.Context, source store.Connection, key string, rt store.RuntimeHistory) (err error) {
	state, err := s.db.TautulliImport(ctx, source.ID)
	if err != nil || state.Status != "running" {
		return err
	}
	if paused, err := s.db.TautulliTargetPaused(ctx, state); err != nil || paused {
		return err
	}
	var connection store.Connection
	defer func() {
		if err != nil && ctx.Err() == nil {
			err = errors.Join(err, s.db.FailTautulli(ctx, source.ID, state.RunID, err.Error()))
		}
	}()

	if state.Offset > 0 {
		state.Offset, state.PassNew, state.PassTotal, state.PassChanged = 0, 0, 0, false
		state.Pass++
	}
	client := tautulli.New(source.URL, key, s.playbackTransport(rt.Runtime, source.ID), tautulli.WithRequestInterval(s.tautulliInterval))
	serverID, err := client.Identity(ctx)
	if err != nil {
		return err
	}
	if state.ServerID != "" && state.ServerID != serverID {
		return errors.New("tautulli now points at another Plex server; create a new import connection")
	}
	connections, err := s.db.Connections(ctx)
	if err != nil {
		return fmt.Errorf("read watch connections: %w", err)
	}
	var pc *plex.Client
	for _, c := range connections {
		if c.Kind != "plex" || !pollingAllowed(rt.Runtime, c) {
			continue
		}
		current, credential, e := s.db.ConnectionWithCredential(ctx, c.ID)
		if e != nil {
			return fmt.Errorf("read Plex connection %s: %w", c.ID, e)
		}
		candidate, e := plex.New(current, credential, 15*time.Second, s.log, s.playbackTransport(rt.Runtime, source.ID, c.ID))
		if e != nil {
			return e
		}
		identity, e := candidate.Identity(ctx)
		if e == nil && identity == serverID {
			connection, pc = current, candidate
			break
		}
	}
	if pc == nil {
		return errors.New("tautulli Plex server identity does not match a configured Plex connection")
	}
	state.PlexID = connection.ID
	if state.ServerID == "" {
		state.ServerID = serverID
		began, e := time.Parse(time.RFC3339Nano, state.BeganAt)
		if e != nil {
			return e
		}
		state.Cutoff, state.RecorderBoundary, err = s.db.RecorderCutoff(ctx, serverID, began)
		if err != nil {
			return err
		}

		overlap := 0
		state.SiloOverlap = &overlap
		state.SiloOverlapNote = "Silo-created Plex history entries across configured Silo connections. Potential overlap, not matched individual plays."
		for _, c := range connections {
			if c.Kind != "silo" || !pollingAllowed(rt.Runtime, c) {
				continue
			}
			sc, secret, e := s.db.ConnectionWithCredential(ctx, c.ID)
			if e != nil {
				return e
			}
			remote, e := silo.New(sc, secret, 15*time.Second, s.log, s.playbackTransport(rt.Runtime, source.ID, c.ID))
			if e != nil {
				return e
			}
			n, e := remote.PlexImportedHistory(ctx)
			if e != nil {
				state.SiloOverlap = nil
				state.SiloOverlapNote = "Silo import-run history is unavailable; overlap is unknown. Silo plays are retained."
				break
			}
			overlap += n
		}
		if err = s.db.SaveTautulli(ctx, source, connection, state, nil); err != nil {
			return err
		}
	}

	accounts, err := client.Accounts(ctx)
	if err != nil {
		return err
	}
	guids, err := s.db.PlexImportGUIDs(ctx, connection.ID, serverID)
	if err != nil {
		return err
	}
	cutoff, err := time.Parse(time.RFC3339Nano, state.Cutoff)
	if err != nil {
		return err
	}
	for {
		page, e := client.History(ctx, state.Offset)
		if e != nil {
			return e
		}
		results := []store.TautulliRow{}
		rowKeys := make([]string, len(page.Rows))
		for i, raw := range page.Rows {
			var id struct {
				ID jsontext.Value `json:"row_id"`
			}
			_ = json.Unmarshal(raw, &id)
			rowKeys[i] = tautulli.ID(id.ID)
			if rowKeys[i] == "" {
				rowKeys[i] = fmt.Sprintf("malformed:%x", sha256.Sum256(raw))
			}
		}
		known, e := s.db.KnownTautulliRows(ctx, source.ID, state.RunID, rowKeys)
		if e != nil {
			return e
		}
		keys := map[string]bool{}
		var earliest, latest time.Time
		for i, raw := range page.Rows {
			if known[rowKeys[i]] {
				continue
			}
			result := store.TautulliRow{Key: rowKeys[i]}
			var row tautulli.Row
			if json.Unmarshal(raw, &row) != nil {
				result.Skip = "malformed"
				results = append(results, result)
				continue
			}
			entry, e := tautulliPlay(serverID, row)
			if e != nil {
				result.Skip = "malformed"
				results = append(results, result)
				continue
			}
			if mapped := accounts[entry.Viewer.NativeID]; mapped != "" {
				entry.Viewer.NativeID = mapped
			}
			started, ended := time.Unix(*row.Started, 0), time.Unix(*row.Stopped, 0)
			boundary := ended
			if state.RecorderBoundary {
				boundary = started
			}
			if !boundary.Before(cutoff) || !rt.Recorded(source.ID, started, ended) || !rt.Recorded(connection.ID, started, ended) {
				result.Skip = "cutoff"
				results = append(results, result)
				continue
			}
			if earliest.IsZero() || started.Before(earliest) {
				earliest = started
			}
			if ended.After(latest) {
				latest = ended
			}
			if entry.Play.NativeItemID != nil {
				keys[*entry.Play.NativeItemID] = true
			}
			result.Entry = &entry
			results = append(results, result)
		}

		keyList := slices.Sorted(maps.Keys(keys))
		existing, itemsErr := pc.ImportItems(ctx, keyList)
		showKeys := map[string]bool{}
		for _, key := range keyList {
			item := existing[key]
			if item.Type == "episode" && item.GrandparentRatingKey != "" && plexIdentity(item, plex.WatchItem{}).TVDBID == nil {
				showKeys[item.GrandparentRatingKey] = true
			}
		}
		showList := slices.Sorted(maps.Keys(showKeys))
		shows := map[string]plex.WatchItem{}
		for batch := range slices.Chunk(showList[:min(len(showList), 1000)], 500) {
			items, err := pc.ImportItems(ctx, batch)
			if err != nil {
				s.log.Warn().Err(err).Msg("Plex import series identity unavailable")
				continue
			}
			maps.Copy(shows, items)
		}
		var views []plex.View
		var viewsErr error
		if !earliest.IsZero() {
			views, viewsErr = pc.ImportViews(ctx, earliest, latest)
		}
		byItem := map[string][]int64{}
		for _, v := range views {
			index := v.AccountID.String() + "/" + v.RatingKey
			byItem[index] = append(byItem[index], *v.ViewedAt)
		}
		for _, times := range byItem {
			slices.Sort(times)
		}
		for i := range results {
			if results[i].Entry == nil {
				continue
			}
			entry := results[i].Entry
			p := &entry.Play
			ratingKey := ""
			if p.NativeItemID != nil {
				ratingKey = *p.NativeItemID
			}
			item, exists := existing[ratingKey]
			exists = itemsErr == nil && exists
			var verified store.Play
			if exists {
				verified = plexIdentity(item, plex.WatchItem{})
				if item.Type == "episode" && verified.TVDBID == nil {
					verified = plexIdentity(item, shows[item.GrandparentRatingKey])
				}
			}
			storedIdentity := ""
			if p.PlexGUID != nil {
				storedIdentity = guids[*p.PlexGUID]
			}
			if storedIdentity != "" {
				verified = store.Play{PlexGUID: p.PlexGUID}
				applyStoredGUID(&verified, storedIdentity)
			} else if itemsErr == nil && !exists {
				p.TMDBID, p.TVDBID, p.MusicBrainzID = nil, nil, nil
			}

			if exists {
				verified.LibraryID, verified.LibraryName = optional(item.LibraryID()), optional(item.LibrarySectionTitle)
			}
			results[i].VerifiedIdentity = verified
			if viewsErr != nil || !exists {
				continue
			}
			start, _ := time.Parse(time.RFC3339Nano, p.StartedAt)
			end, _ := time.Parse(time.RFC3339Nano, p.EndedAt)
			times := byItem[entry.Viewer.NativeID+"/"+ratingKey]
			at, _ := slices.BinarySearch(times, start.Unix())
			if at < len(times) && times[at] <= end.Add(2*time.Minute).Unix() {
				p.Completed = new(true)
			} else if exists {
				p.Completed = new(false)
			}
		}
		next := state.Offset + len(page.Rows)
		progress := &store.TautulliPage{Rows: results, Fetched: len(page.Rows), Total: *page.Total, Next: next, Last: next >= *page.Total || len(page.Rows) == 0}
		if e = s.db.SaveTautulli(ctx, source, connection, state, progress); e != nil {
			return e
		}

		state, e = s.db.TautulliImport(ctx, source.ID)
		if e != nil {
			return e
		}
		if state.Status == "done" {
			return nil
		}
	}
}
func tautulliPlay(serverID string, row tautulli.Row) (store.ViewerPlay, error) {
	id, user := tautulli.ID(row.ID), tautulli.ID(row.UserID)
	if id == "" || user == "" || row.Started == nil || row.Stopped == nil || *row.Started <= 0 || *row.Stopped < *row.Started {
		return store.ViewerPlay{}, tautulli.ErrResponse
	}
	for _, n := range []*float64{row.PlayDuration, row.Duration, row.Paused} {
		if n != nil && *n < 0 {
			return store.ViewerPlay{}, tautulli.ErrResponse
		}
	}
	p := plexIdentity(plex.WatchItem{GUID: row.GUID, Type: row.MediaType, Title: cmp.Or(row.Title, row.FullTitle), GrandparentTitle: row.SeriesTitle, ParentIndex: row.Season, Index: row.Episode}, plex.WatchItem{})
	if row.MediaType == "" {
		p.MediaType = nil
	}
	p.ServerKind, p.ServerID, p.Source, p.NativeID = "plex", serverID, "tautulli", "tautulli:"+id
	p.NativeItemID = optional(tautulli.ID(row.RatingKey))
	p.LibraryID, p.LibraryName = optional(tautulli.ID(row.SectionID)), optional(cmp.Or(row.SectionName, row.LibraryName))
	p.StartedAt = time.Unix(*row.Started, 0).UTC().Format(store.WatchTimeFormat)
	p.EndedAt = time.Unix(*row.Stopped, 0).UTC().Format(store.WatchTimeFormat)
	p.Measured = new(true)
	p.WatchedSeconds = cmp.Or(row.PlayDuration, row.Duration)
	p.PausedSeconds = row.Paused
	p.Player, p.Platform, p.ClientIP = optional(row.Player), optional(row.Platform), optional(row.IP)
	switch row.Location {
	case "lan":
		p.StreamLocation = new("local")
	case "wan":
		p.StreamLocation = new("remote")
	}
	switch row.Decision {
	case "direct play":
		p.PlayMethod = new("direct_play")
	case "copy":
		p.PlayMethod = new("direct_stream")
	case "transcode":
		p.PlayMethod = new("transcode")
	}
	return store.ViewerPlay{Viewer: store.Viewer{NativeID: user, Name: cmp.Or(row.FriendlyName, row.User)}, Play: p}, nil
}

func applyStoredGUID(p *store.Play, identity string) {
	provider, id, ok := strings.Cut(identity, ":")
	if !ok {
		return
	}
	n, err := strconv.ParseInt(id, 10, 64)
	switch provider {
	case "tmdb":
		if err == nil && n > 0 {
			p.TMDBID = &n
		}
	case "tvdb":
		if err == nil && n > 0 {
			p.TVDBID = &n
		}
	case "mbid":
		p.MusicBrainzID = optional(id)
	}
}
