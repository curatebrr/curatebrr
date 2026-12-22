// SPDX-License-Identifier: GPL-2.0-or-later

package requests

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
)

func (s *Service) wakeMusic() {
	select {
	case s.musicWake <- struct{}{}:
	default:
	}
}

// Run resumes waiting music requests at startup and on the supplied ticks.
// Idle ticks do not read Lidarr or the request store; submissions wake the loop.
func (s *Service) Run(ctx context.Context, ticks <-chan time.Time) {
	select {
	case <-s.musicWake:
	default:
	}
	waiting := s.checkWaitingMusic(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case _, ok := <-ticks:
			if !ok {
				return
			}
			if waiting {
				waiting = s.checkWaitingMusic(ctx)
			}
		case <-s.musicWake:
			waiting = s.checkWaitingMusic(ctx)
		}
	}
}

func (s *Service) checkWaitingMusic(ctx context.Context) bool {
	s.musicMu.Lock()
	defer s.musicMu.Unlock()
	rt, err := s.db.Runtime(ctx)
	if err != nil || !rt.Ready(groups.Requests) {
		return true
	}
	ctx = pinRequest(ctx, rt)
	records, err := s.db.WaitingMusicRequests(ctx)
	if err != nil {
		s.log.Error().Err(err).Msg("Waiting music requests unavailable")
		return true
	}
	waiting := false
	for _, record := range records {
		if ctx.Err() != nil {
			return true
		}
		if !rt.Allows(groups.Requests, record.ConnectionID) || len(record.PendingTags) > 0 && !rt.Option(groups.Requests, groups.Tags) {
			waiting = true
			continue
		}
		updated, applyErr := s.applyWaitingMusic(ctx, record)
		if errors.Is(applyErr, store.ErrPaused) {
			return true
		}
		if applyErr != nil {
			updated.State, updated.Problem = "waiting", applyErr.Error()
			if musicTargetChanged(applyErr) {
				updated.State, updated.Action = "failed", ""
			}
		} else if updated.State == "accepted" {
			updated.Action, updated.Problem = "", ""
		}
		if applyErr == nil || updated.State != "waiting" {
			updated.PendingTags = nil
		}
		_, saveErr := s.db.SaveMusicRequest(context.WithoutCancel(ctx), updated)
		if saveErr == nil && (updated.State != record.State || updated.Problem != record.Problem) {
			s.db.NotifyUI()
		}
		if err := errors.Join(applyErr, saveErr); err != nil {
			s.log.Error().Err(err).Str("request", record.ID).Msg("Waiting music request failed")
		}
		waiting = waiting || updated.State == "waiting" || saveErr != nil
	}
	return waiting
}

func (s *Service) applyWaitingMusic(ctx context.Context, record store.MusicRequest) (store.MusicRequest, error) {
	c, key, err := s.db.ConnectionWithCredential(ctx, record.ConnectionID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return record, errMusicConnectionChanged
		}
		return record, err
	}
	if c.Kind != "lidarr" || c.ArrGeneration != record.ArrGeneration {
		return record, errMusicConnectionChanged
	}
	var tags []int64
	if len(record.PendingTags) > 0 {
		catalog, err := s.arrTags(ctx, c, key)
		if err != nil {
			return record, err
		}
		if !tagsAvailable(catalog, record.PendingTags) {
			return record, errMusicTagsChanged
		}
		for _, tag := range record.PendingTags {
			tags = append(tags, tag.ID)
		}
	}
	artist, raw, err := s.managedArtist(ctx, c, key, record.ArtistMbid)
	if err != nil {
		return record, err
	}
	var saved Artist
	if err := json.Unmarshal(record.Artist, &saved); err != nil {
		return record, err
	}
	if artist.ID <= 0 || (saved.ID > 0 && artist.ID != saved.ID) {
		return record, errMusicArtistChanged
	}
	record.Artist = raw
	if saved.ID == 0 {
		record, err = s.db.SaveMusicRequest(context.WithoutCancel(ctx), record)
		if err != nil {
			return record, err
		}
	}
	if artist.addPending() {
		return waitForMusicArtist(record), s.direct(c, key).appendTags(ctx, artist.ID, artist.Tags, tags)
	}
	var status int
	if record.ReleaseGroupID != "" {
		record, status, err = s.fulfillRelease(ctx, c, key, record, tags)
	} else {
		record, status, err = s.fulfillArtist(ctx, c, key, record, tags)
	}
	if err != nil {
		record.Artist = raw
	}
	if err == nil && status != 202 {
		record.State = "accepted"
	}
	return record, err
}

var errMusicTagsChanged = errors.New("a pending Lidarr tag was removed or renamed. Review tags and submit again")
var errMusicArtistChanged = errors.New("lidarr artist changed while the request was waiting")
var errMusicConnectionChanged = errors.New("lidarr connection changed while the request was waiting")

func waitingMusicArtistID(record store.MusicRequest) (int64, error) {
	if record.State != "waiting" {
		return 0, nil
	}
	var artist Artist
	err := json.Unmarshal(record.Artist, &artist)
	return artist.ID, err
}

func musicTargetChanged(err error) bool {
	return errors.Is(err, errMusicTagsChanged) || errors.Is(err, errMusicArtistChanged) || errors.Is(err, errMusicConnectionChanged)
}
