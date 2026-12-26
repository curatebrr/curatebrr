// SPDX-License-Identifier: GPL-2.0-or-later

package dispatch

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/health"
	"github.com/curatebrr/curatebrr/internal/mediafile"
	"github.com/curatebrr/curatebrr/internal/plex"
	"github.com/curatebrr/curatebrr/internal/silo"
	"github.com/curatebrr/curatebrr/internal/store"
)

type confirmationSource struct {
	id, revision, credentialRevision string
	refreshRevision                  int64
}

type confirmationPass struct {
	mu      sync.Mutex
	servers map[confirmationSource]*confirmationReads
}

type confirmationReads struct {
	*Service
	server     store.Connection
	credential string
	check      func() error
	catalog    *plex.VideoCatalog
	listings   mediafile.Listings
	mu         sync.Mutex
	titles     map[string]func() siloResult
}

func (p *confirmationPass) reads(ctx context.Context, s *Service, c store.Connection, credential string, revision int64) (*confirmationReads, error) {
	key := confirmationSource{c.ID, c.Revision, c.CredentialRevision, revision}
	p.mu.Lock()
	defer p.mu.Unlock()
	if r := p.servers[key]; r != nil {
		return r, nil
	}
	r := &confirmationReads{Service: s, server: c, credential: credential}
	r.check = sync.OnceValue(func() error {
		gate, ok := s.gate.(interface {
			CheckReachability(context.Context, store.Connection) error
		})
		if !ok {
			return nil
		}
		return gate.CheckReachability(ctx, c)
	})
	if c.Kind == "plex" {
		client, err := plex.New(c, credential, 15*time.Second, s.log, s.refreshTransport(c, groups.Confirmation))
		if err != nil {
			return nil, err
		}
		r.catalog = client.VideoCatalog(r.observe)
	}
	if c.Kind == "silo" {
		r.titles = make(map[string]func() siloResult)
	}
	p.servers[key] = r
	return r, nil
}

func (r *confirmationReads) observe(ctx context.Context, err error) error {
	if health.ReachabilityFailure(err) {
		return r.check()
	}
	if observer, ok := r.gate.(interface {
		Observe(context.Context, store.Connection, error) error
	}); ok {
		return observer.Observe(ctx, r.server, err)
	}
	return nil
}

type siloResult struct {
	files   []silo.File
	err     error
	retried bool
}

func (r *confirmationReads) siloFiles(ctx context.Context, id string) siloResult {
	r.mu.Lock()
	read := r.titles[id]
	if read == nil {
		read = sync.OnceValue(func() siloResult {
			var result siloResult
			readCtx := silo.WithRetryObserver(ctx, func() { result.retried = true })
			if reader, ok := r.gate.(interface {
				Files(context.Context, store.Connection, string) ([]silo.File, error)
			}); ok {
				result.files, result.err = reader.Files(readCtx, r.server, id)
			} else {
				client, err := silo.New(r.server, r.credential, 15*time.Second, r.log, r.refreshTransport(r.server, groups.Confirmation), silo.WithRateLimitRetry())
				if err != nil {
					return siloResult{err: err}
				}
				result.files, result.err = client.Files(readCtx, id)
			}
			if health.ReachabilityFailure(result.err) {
				result.err = errors.Join(result.err, r.check())
			}
			return result
		})
		r.titles[id] = read
	}
	r.mu.Unlock()
	return read()
}
