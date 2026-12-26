// SPDX-License-Identifier: GPL-2.0-or-later

package health

import (
	"context"
	"errors"
	"net/http"

	"github.com/curatebrr/curatebrr/internal/emby"
	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/jellyfin"
	"github.com/curatebrr/curatebrr/internal/plex"
	"github.com/curatebrr/curatebrr/internal/silo"
	"github.com/curatebrr/curatebrr/internal/store"
)

// CheckReachability records one server observation for a failed confirmation.
// A paused or replaced connection contributes no observation.
func (s *Service) CheckReachability(ctx context.Context, c store.Connection) error {
	return s.checkReachability(ctx, c, func(rt store.Runtime) bool {
		return rt.Allows(groups.Refreshes, c.ID) && rt.Option(groups.Refreshes, groups.Confirmation)
	})
}

type probeTransport struct {
	guarded   http.RoundTripper
	attempted bool
}

func (p *probeTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	p.attempted = false
	return p.guarded.RoundTrip(req)
}

func (s *Service) checkReachability(ctx context.Context, c store.Connection, allowed func(store.Runtime) bool) error {
	current, credential, err := s.db.ConnectionWithCredential(ctx, c.ID)
	if err != nil {
		return err
	}
	if current.Revision != c.Revision || current.CredentialRevision != c.CredentialRevision {
		return store.ErrConnectionChanged
	}
	tr := &probeTransport{}
	tr.guarded = store.Guard(s.db, s.transport, func(rt store.Runtime) bool {
		tr.attempted = allowed(rt)
		return tr.attempted
	})
	err = s.reachability(ctx, current, credential, tr)
	if !tr.attempted {
		return store.ErrPaused
	}
	return errors.Join(err, s.record(ctx, current, err, nil))
}

func (s *Service) reachability(ctx context.Context, c store.Connection, credential string, tr http.RoundTripper) error {
	switch c.Kind {
	case "plex":
		client, err := plex.New(c, credential, requestTimeout, s.log, tr)
		if err != nil {
			return err
		}
		_, err = client.Libraries(ctx)
		return err
	case "silo":
		client, err := silo.New(c, credential, requestTimeout, s.log, tr)
		if err != nil {
			return err
		}
		_, err = client.Identity(ctx)
		return err
	case "jellyfin":
		client, err := jellyfin.New(c, credential, requestTimeout, tr)
		if err != nil {
			return err
		}
		_, err = client.Identity(ctx)
		return err
	case "emby":
		client, err := emby.New(c, credential, requestTimeout, tr)
		if err != nil {
			return err
		}
		_, err = client.Identity(ctx)
		return err
	default:
		return errors.New("unknown media server")
	}
}
