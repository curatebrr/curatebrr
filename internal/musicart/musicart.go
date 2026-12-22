// SPDX-License-Identifier: GPL-2.0-or-later

// Package musicart serves music artwork through a private local cache.
package musicart

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/rs/zerolog"
)

// Sources describes one artist or one album. PlexURL is an absolute thumb
// URL built by the caller from the configured server and its metadata ID.
// Fallback resolves the external IDs only after a Plex miss. Lidarr looks
// up a remote image only when no other source or saved LidarrURL suffices.
type Sources struct {
	Allow                               func(*http.Request) bool
	PlexURL, PlexToken                  string
	ArtistID, ReleaseGroupID, ReleaseID string
	PlexAlbumIDs                        []string
	Ambiguous                           bool
	LidarrURL                           string
	Fallback                            func(context.Context) Sources
	Lidarr                              func(context.Context) string
}

type read struct {
	done    chan struct{}
	cancel  context.CancelFunc
	readers int
	data    []byte
	err     error
}

// Service shares a single lookup among concurrent readers of one image.
type Service struct {
	dir, fanartKey string
	log            zerolog.Logger
	client         http.Client
	mu             sync.Mutex
	reads          map[string]*read
	lookups        sync.WaitGroup
}

// New uses dir for cached images. An empty dir disables disk caching.
// An empty project key disables Fanart.tv lookups.
func New(dir, fanartKey string, log zerolog.Logger) *Service {
	return &Service{
		dir: dir, fanartKey: strings.TrimSpace(fanartKey), log: log,
		client: http.Client{Timeout: 15 * time.Second, CheckRedirect: archiveRedirect},
		reads:  make(map[string]*read),
	}
}

// StopImages cancels and joins lookups after all callers have returned.
// A stale cache hit can leave a refresh running with no waiting caller.
func (s *Service) StopImages() {
	s.mu.Lock()
	for _, pending := range s.reads {
		pending.cancel()
	}
	s.mu.Unlock()
	s.lookups.Wait()
}

// Image returns read-only image bytes. key must identify the entity and
// any server revision that affects its identity, independently of resolve.
func (s *Service) Image(ctx context.Context, key string, resolve func(context.Context) Sources) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	sum := sha256.Sum256([]byte(key))
	name := hex.EncodeToString(sum[:])
	var stale []byte
	if s.dir != "" {
		cached, modified, err := cachedImage(s.dir, name)
		switch {
		case err != nil && !errors.Is(err, os.ErrNotExist):
			s.log.Warn().Err(err).Msg("Reading cached music artwork failed")
		case err == nil && time.Since(modified) < 3*time.Hour:
			return cached, nil
		default:
			stale = cached
		}
	}
	s.mu.Lock()
	pending := s.reads[name]
	if pending != nil && stale != nil {
		s.mu.Unlock()
		return stale, nil
	}
	if pending == nil {
		var shared context.Context
		var cancel context.CancelFunc
		if stale != nil {
			shared, cancel = context.WithTimeout(context.WithoutCancel(ctx), s.client.Timeout)
		} else {
			shared, cancel = context.WithCancel(context.WithoutCancel(ctx))
		}
		pending = &read{done: make(chan struct{}), cancel: cancel}
		s.reads[name] = pending
		s.lookups.Go(func() {
			defer cancel()
			defer close(pending.done)
			if stale != nil {
				// The background refresh owns the first reader until it finishes.
				defer s.release(name, pending)
			}
			pending.data, pending.err = s.load(shared, name, resolve)
		})
	}
	pending.readers++
	s.mu.Unlock()
	if stale != nil {
		return stale, nil
	}
	defer s.release(name, pending)
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-pending.done:
		return pending.data, pending.err
	}
}

func (s *Service) release(name string, pending *read) {
	s.mu.Lock()
	defer s.mu.Unlock()
	pending.readers--
	if pending.readers == 0 {
		pending.cancel()
		delete(s.reads, name)
	}
}

func (s *Service) load(ctx context.Context, name string, resolve func(context.Context) Sources) ([]byte, error) {
	path := filepath.Join(s.dir, name)
	src := resolve(ctx)
	client := s.client
	if src.Allow != nil {
		client.Transport = permittedReads{base: client.Transport, allow: src.Allow}
	}
	reader := fetcher{client: client, fanartKey: s.fanartKey}
	body := reader.fetch(ctx, src)
	if body == nil {
		if src.Ambiguous && s.dir != "" {
			if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
				s.log.Warn().Err(err).Msg("Removing ambiguous music artwork failed")
			}
		}
		return nil, errors.New("music artwork unavailable")
	}
	if s.dir != "" {
		if err := saveImage(path, body); err != nil {
			s.log.Warn().Err(err).Msg("Saving music artwork failed")
		}
	}
	return body, nil
}

func cachedImage(dir, name string) ([]byte, time.Time, error) {
	f, err := os.OpenInRoot(dir, name)
	if err != nil {
		return nil, time.Time{}, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, time.Time{}, err
	}
	body, err := io.ReadAll(io.LimitReader(f, maxResponseBytes+1))
	if err != nil {
		return nil, time.Time{}, err
	}
	if !validImage(body) {
		return nil, time.Time{}, errors.New("invalid cached image")
	}
	return body, info.ModTime(), nil
}

func saveImage(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".music-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(data)
	if err := errors.Join(err, f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}
