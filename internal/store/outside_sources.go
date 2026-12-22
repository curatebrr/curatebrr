// SPDX-License-Identifier: GPL-2.0-or-later

package store

import (
	"context"

	"github.com/curatebrr/curatebrr/internal/groups"
)

// OutsideSources resolves the current selection for external reads and artwork.
func (s *Store) OutsideSources(ctx context.Context) (groups.SourceAccess, error) {
	rt, err := s.Runtime(ctx)
	if err != nil {
		return groups.SourceAccess{}, err
	}
	return rt.OutsideSources(), nil
}

// OutsideSources uses the same settings snapshot as the catalog supplying the images.
func (rt Runtime) OutsideSources() groups.SourceAccess {
	return groups.SourceAccess{Resolution: rt.Resolution}
}
