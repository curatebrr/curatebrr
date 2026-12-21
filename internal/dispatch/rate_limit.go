// SPDX-License-Identifier: GPL-2.0-or-later

package dispatch

import (
	"context"
	"errors"

	"github.com/curatebrr/curatebrr/internal/store"
)

var errRefreshDeferred = errors.New("refresh became unavailable while rate limited")

// A rejected scan has not started work. After waiting for a 429, fresh folder
// activity owns its quiet deadline and availability must still permit a scan.
func (s *Service) refreshRetryGuard(c store.Connection, folder string, observed []store.PendingRefresh) func(context.Context) error {
	return func(ctx context.Context) error {
		current, err := s.db.PendingRefreshFolder(ctx, folder)
		if err != nil {
			return errors.Join(errRefreshDeferred, err)
		}
		if (len(observed) == 0 && len(current) > 0) || (len(observed) > 0 && !observedActivity(observed, current)) {
			return errRefreshDeferred
		}
		if err := s.currentRefreshConnection(ctx, c); err != nil {
			return errors.Join(errRefreshDeferred, err)
		}
		available, err := s.gate.Available(ctx, c)
		if err != nil || !available {
			return errors.Join(errRefreshDeferred, err)
		}
		return nil
	}
}

func (s *Service) currentRefreshConnection(ctx context.Context, c store.Connection) error {
	latest, _, err := s.db.ConnectionWithCredential(ctx, c.ID)
	if err != nil {
		return err
	}
	if latest.Revision != c.Revision || latest.CredentialRevision != c.CredentialRevision {
		return store.ErrConnectionChanged
	}
	return nil
}
