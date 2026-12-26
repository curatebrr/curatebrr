// SPDX-License-Identifier: GPL-2.0-or-later

package mediafile

import (
	"context"
	"net/url"
	"sync"
)

type page struct {
	Items                        []item
	TotalRecordCount, StartIndex *int
}

type pageKey struct {
	server, library, parent string
	start                   int
}

type listingsKey struct{}

// Listings shares folder pages for one connection revision and confirmation pass.
type Listings struct {
	mu    sync.Mutex
	pages map[pageKey]func() (page, error)
}

// Context enables shared pages only. Access checks and file details stay fresh.
func (l *Listings) Context(ctx context.Context) context.Context {
	return context.WithValue(ctx, listingsKey{}, l)
}

func (s *search) readPage(ctx context.Context, key pageKey, query url.Values) (page, error) {
	load := func() (page, error) {
		var p page
		err := s.Read(ctx, s.Items, query, &p)
		return p, err
	}
	l, _ := ctx.Value(listingsKey{}).(*Listings)
	if l == nil {
		return load()
	}
	l.mu.Lock()
	if l.pages == nil {
		l.pages = make(map[pageKey]func() (page, error))
	}
	read := l.pages[key]
	if read == nil {
		read = sync.OnceValues(load)
		l.pages[key] = read
	}
	l.mu.Unlock()
	return read()
}
