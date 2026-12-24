// SPDX-License-Identifier: GPL-2.0-or-later

package connections

import (
	"context"
	"errors"
	"net/http"

	"github.com/curatebrr/curatebrr/internal/plex"
)

type plexRemote interface {
	StartPIN(context.Context) (plex.PIN, error)
	PINToken(context.Context, plex.PIN) (string, error)
}

type plexGrant struct {
	address string
	ready   chan struct{}
	token   string
	err     error
	discard bool
}

var errPlexOrigin = errors.New("plex authorization belongs to another server origin")

// plexToken shares a claimed token across library discovery and save. Pending
// and failed exchanges are not retained, so callers can continue polling Plex.
// The channel shares one exchange without holding a lock during network I/O.
func (s *Service) plexToken(ctx context.Context, remote plexRemote, pin plex.PIN, address string) (string, *plexGrant, error) {
	s.plexMu.Lock()
	grant, exists := s.plexGrants[pin]
	if exists {
		s.plexMu.Unlock()
		if !sameOrigin(grant.address, address) {
			return "", nil, errPlexOrigin
		}
		select {
		case <-grant.ready:
			return grant.token, grant, grant.err
		case <-ctx.Done():
			return "", nil, ctx.Err()
		}
	}
	grant = &plexGrant{address: address, ready: make(chan struct{})}
	if s.plexGrants == nil {
		s.plexGrants = make(map[plex.PIN]*plexGrant)
	}
	s.plexGrants[pin] = grant
	s.plexMu.Unlock()
	token, err := remote.PINToken(ctx, pin)
	s.plexMu.Lock()
	grant.token, grant.err = token, err
	if s.plexGrants[pin] == grant {
		if err != nil || grant.discard {
			delete(s.plexGrants, pin)
		} else {
			// Retain only this claimed token, preserving in-flight exchanges.
			for otherPIN, other := range s.plexGrants {
				if other != grant && other.token != "" {
					delete(s.plexGrants, otherPIN)
				}
			}
		}
	}
	close(grant.ready)
	s.plexMu.Unlock()
	return token, grant, err
}

func (s *Service) consumePlexGrant(in input) {
	if in.Kind != "plex" || in.PlexPIN == nil || in.Credential == nil {
		return
	}
	s.plexMu.Lock()
	defer s.plexMu.Unlock()
	if grant := s.plexGrants[*in.PlexPIN]; grant != nil && grant == in.plexGrant {
		delete(s.plexGrants, *in.PlexPIN)
	}
}

// StartPIN asks plex.tv for a PIN to connect Plex with.
func (h HTTPRemote) StartPIN(ctx context.Context) (plex.PIN, error) {
	oauth, err := plex.NewOAuth(h.PlexTimeout, h.Transport)
	if err != nil {
		return plex.PIN{}, err
	}
	pin, _, err := oauth.StartPIN(ctx)
	return pin, err
}

// PINToken claims the owner token once the PIN is authorized.
func (h HTTPRemote) PINToken(ctx context.Context, pin plex.PIN) (string, error) {
	oauth, err := plex.NewOAuth(h.PlexTimeout, h.Transport)
	if err != nil {
		return "", err
	}
	return oauth.Token(ctx, pin)
}

func (s *Service) startPlexPIN(w http.ResponseWriter, r *http.Request) {
	s.plexMu.Lock()
	for pin, grant := range s.plexGrants {
		if grant.token != "" {
			delete(s.plexGrants, pin)
		} else {
			// Followers still share an unfinished exchange, but its result
			// must not be retained after another sign-in starts.
			grant.discard = true
		}
	}
	s.plexMu.Unlock()
	remote, ok := s.remote.(plexRemote)
	if !ok {
		fail(w, http.StatusBadGateway, "Plex authorization unavailable")
		return
	}
	pin, err := remote.StartPIN(r.Context())
	if err != nil {
		fail(w, http.StatusBadGateway, "Plex authorization unavailable")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	respond(w, http.StatusCreated, struct {
		plex.PIN
		AuthURL string `json:"authUrl"`
	}{PIN: pin, AuthURL: pin.AuthURL()})
}

// readInput exchanges a claimed PIN on the server, keeping the owner token out
// of responses. The resulting explicit credential follows the registry's normal
// atomic save and changed-origin rules. Plex holds all pending PIN state; a
// claimed token stays in memory until a new sign-in or successful save.
func (s *Service) readInput(w http.ResponseWriter, r *http.Request) (input, bool) {
	in, ok := connectionInput(w, r)
	if ok {
		in, ok = s.readLogin(w, r, in)
	}
	if !ok || in.Kind != "plex" || in.PlexPIN == nil {
		return in, ok
	}
	w.Header().Set("Cache-Control", "no-store")
	if in.Credential != nil {
		fail(w, http.StatusBadRequest, "Use either plexPin or credential, not both")
		return in, false
	}
	remote, ok := s.remote.(plexRemote)
	if !ok {
		fail(w, http.StatusBadGateway, "Plex authorization unavailable")
		return in, false
	}
	token, grant, err := s.plexToken(r.Context(), remote, *in.PlexPIN, in.URL)
	switch {
	case errors.Is(err, errPlexOrigin):
		fail(w, http.StatusBadRequest, "Authorize Plex again when changing the server address")
		return in, false
	case errors.Is(err, plex.ErrPINPending):
		respond(w, http.StatusAccepted, map[string]bool{"pending": true})
		return in, false
	case errors.Is(err, plex.ErrPINExpired):
		fail(w, http.StatusGone, "Plex PIN expired")
		return in, false
	case err != nil:
		fail(w, http.StatusBadGateway, "Plex authorization unavailable")
		return in, false
	}
	in.Credential = &token
	in.plexGrant = grant
	return in, true
}
