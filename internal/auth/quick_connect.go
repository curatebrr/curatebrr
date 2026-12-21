// SPDX-License-Identifier: GPL-2.0-or-later

package auth

import (
	"context"
	"crypto/rand"
	"errors"
	"net/http"
	"net/url"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/curatebrr/curatebrr/internal/profile"
	"github.com/curatebrr/curatebrr/internal/silo"
	"github.com/curatebrr/curatebrr/internal/store"
)

const (
	// Jellyfin accepts a code for ten minutes and caches an approved
	// authentication result for ten minutes from approval.
	quickWindow   = 10 * time.Minute
	quickInterval = 2 * time.Second
)

type quickChallenge struct {
	nonce    string
	provider store.ProfileProvider
	bindings map[string]store.ProfileBinding
	owner    map[string]silo.OwnerProfile
	verified *verifiedProfile
}

type verifiedProfile struct {
	profile.Profile
	binding store.ProfileBinding
}

func (s *service) beginQuickConnect(w http.ResponseWriter, r *http.Request, purpose string, p store.ProfileProvider, target profileTarget, device string, bindings map[string]store.ProfileBinding) {
	now := s.now().UTC()
	var owner map[string]silo.OwnerProfile
	if target.silo != nil {
		var err error
		if owner, err = target.silo.OwnerProfiles(r.Context()); err != nil {
			s.log.Warn().Str("kind", p.Kind).Str("purpose", purpose).Msg("Silo profiles unavailable; owner sign-in will be refused")
		}
	}
	q, err := target.quick.StartQuickConnect(r.Context(), device)
	if err != nil {
		failure(w, http.StatusBadGateway, "Quick Connect unavailable")
		return
	}
	id := rand.Text()
	pending := store.PendingDevice{ID: id, Kind: p.Kind, ServerID: target.compatID, Address: target.address, DeviceID: device, Secret: q.Secret, ExpiresAt: s.now().UTC().Add(2 * quickWindow)}
	quick := &quickChallenge{nonce: rand.Text(), provider: p, bindings: bindings, owner: owner}
	live := &liveAttempt{attempt: attempt{Purpose: purpose, Kind: p.Kind, UserID: CurrentUserID(r.Context()), ExpiresAt: now.Add(quickWindow), Quick: quick}, interval: quickInterval, nextPoll: now}
	// Register before persisting so the recovery worker never races a new device.
	s.attempts.add(id, live, now)
	if err := s.db.SavePendingDevice(context.WithoutCancel(r.Context()), pending); err != nil || !s.profileSessionCurrent(r) {
		s.attempts.remove(id)
		failure(w, http.StatusServiceUnavailable, "Could not start Quick Connect")
		return
	}
	s.sessions.Put(r.Context(), attemptKey, id)
	answer := map[string]any{"code": q.Code, "attempt": quick.nonce, "expiresAt": live.ExpiresAt, "interval": int(quickInterval.Seconds())}
	if p.Kind == "silo" {
		approve, err := url.Parse(strings.TrimRight(target.browser, "/") + "/activate")
		if err == nil {
			approve.RawQuery = url.Values{"code": {q.Code}}.Encode()
			answer["approveUrl"] = approve.String()
		}
	}
	respond(w, http.StatusCreated, answer)
}

func (s *service) pollProfile(w http.ResponseWriter, r *http.Request, purpose string) {
	if !s.profileAccess(w, r, purpose) {
		return
	}
	var input struct{ Attempt string }
	if !decodeJSON(w, r, &input, "Invalid Quick Connect attempt") {
		return
	}
	id := s.sessions.GetString(r.Context(), attemptKey)
	live, a, state := s.attempts.claim(id, s.now(), func(a attempt) bool {
		return a.Quick != nil && a.Purpose == purpose && a.UserID == CurrentUserID(r.Context()) && a.Quick.nonce == input.Attempt &&
			a.Quick.provider.Kind == path.Base(path.Dir(r.URL.Path))
	})
	switch state {
	case claimMissing, claimExpired:
		failure(w, http.StatusGone, "Start Quick Connect again")
		return
	case claimEarly:
		respond(w, http.StatusAccepted, map[string]bool{"pending": true})
		return
	}
	if a.Quick.verified == nil {
		s.attempts.releaseQuick(live, nil)
		respond(w, http.StatusAccepted, map[string]bool{"pending": true})
		return
	}
	// Recheck the pinned installation and HTTP policy at one-shot consumption.
	p := a.Quick.provider
	target, err := s.profileTarget(r.Context(), r, p, false)
	if r.Context().Err() != nil {
		s.attempts.releaseQuick(live, a.Quick.verified)
		return
	}
	if !s.attempts.take(id, live) || !s.now().Before(a.ExpiresAt) {
		failure(w, http.StatusGone, "Start Quick Connect again")
		return
	}
	s.finishProfile(w, r, purpose, p, target, a.Quick.verified.Profile, a.Quick.verified.binding, a.Quick.owner, err)
}

func (a *attempts) releaseQuick(live *liveAttempt, result *verifiedProfile) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if result != nil {
		live.Quick.bindings = nil
	}
	live.Quick.verified = result
	live.polling = false
}

func (s *service) forgetDevice(ctx context.Context, id string) {
	if err := s.db.ForgetPendingDevice(context.WithoutCancel(ctx), id); err != nil {
		s.log.Warn().Msg("Quick Connect cleanup record unavailable")
	}
}

// Approval itself creates a Jellyfin login. The server handles exchange and
// revocation independently of the browser, including while a phone is asleep.
// Only a still-live attempt can receive the identity. A restart loses that right.
func (s *service) RunProfileCleanup(ctx context.Context, ticks <-chan time.Time) {
	for ctx.Err() == nil {
		s.cleanupDevices(ctx)
		select {
		case <-ctx.Done():
			return
		case _, ok := <-ticks:
			if !ok {
				return
			}
		}
	}
}

func (s *service) cleanupDevices(ctx context.Context) {
	s.attempts.expireQuick(s.now())
	devices, err := s.db.PendingDevices(ctx)
	if err != nil && ctx.Err() == nil {
		s.log.Warn().Msg("Quick Connect recovery incomplete")
	}
	var group sync.WaitGroup
	for _, d := range devices {
		group.Go(func() { s.exchangeDevice(ctx, d) })
	}
	group.Wait()
}

func (s *service) exchangeDevice(ctx context.Context, d store.PendingDevice) {
	now := s.now()
	live, a, state := s.attempts.claim(d.ID, now, func(a attempt) bool { return a.Quick != nil })
	switch state {
	case claimEarly:
		return
	case claimMissing, claimExpired:
		s.revokeDevice(ctx, d)
		return
	}
	if a.Quick.verified != nil {
		s.forgetDevice(ctx, d.ID)
		s.attempts.releaseQuick(live, a.Quick.verified)
		return
	}
	p := a.Quick.provider
	target, err := s.profileTarget(ctx, nil, p, false)
	if err != nil || target.address != d.Address {
		s.attempts.take(d.ID, live)
		s.revokeDevice(ctx, d)
		return
	}
	result, err := target.quick.ProveQuickConnect(ctx, d.DeviceID, d.Secret, target.compatID)
	switch {
	case errors.Is(err, profile.ErrPending):
		s.attempts.releaseQuick(live, nil)
	case err != nil:
		s.attempts.take(d.ID, live)
		if errors.Is(err, profile.ErrCleanup) {
			s.log.Warn().Str("kind", p.Kind).Msg("Temporary Quick Connect logout unconfirmed")
		}
	default:
		s.forgetDevice(ctx, d.ID)
		binding := a.Quick.bindings[result.ID]
		s.attempts.releaseQuick(live, &verifiedProfile{result, binding})
	}
}

func (s *service) revokeDevice(ctx context.Context, d store.PendingDevice) {
	now := s.now()
	if !now.Before(d.ExpiresAt) {
		s.forgetDevice(ctx, d.ID)
		return
	}
	address, err := url.Parse(d.Address)
	if err != nil {
		return
	}
	device := profile.Device{Base: address, ID: d.DeviceID, Transport: s.transport, Timeout: accountTimeout, Silo: d.Kind == "silo"}
	// Jellyfin may still be creating a device for a code accepted just before
	// the deadline. Keep retrying until logout succeeds or recovery expires.
	if device.RevokeQuickConnect(ctx, d.ServerID, d.Secret) == nil {
		s.forgetDevice(ctx, d.ID)
	}
}

func (a *attempts) expireQuick(now time.Time) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for id, live := range a.byID {
		if live.Quick != nil && !now.Before(live.ExpiresAt) {
			delete(a.byID, id)
		}
	}
}
