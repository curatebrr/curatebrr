// SPDX-License-Identifier: GPL-2.0-or-later

package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
)

// PlexGUID associates a title's stable Plex GUID with its arr identity.
type PlexGUID struct {
	LibraryID string
	Identity  string
	GUID      string
}

// RecordPlexGUIDs upserts observations, deleting empty or conflicting observations.
func (s *Store) RecordPlexGUIDs(ctx context.Context, serverID string, seen []PlexGUID, at time.Time) (err error) {
	if len(seen) == 0 {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer rollbackConnection(tx, &err)
	if err := recordPlexGUIDs(ctx, tx, serverID, seen, at); err != nil {
		return err
	}
	return tx.Commit()
}

func recordPlexGUIDs(ctx context.Context, tx *sql.Tx, serverID string, seen []PlexGUID, at time.Time) error {
	type key struct{ library, identity string }
	observations := map[key]string{}
	for _, item := range seen {
		if item.GUID != "" && !strings.HasPrefix(item.GUID, "plex://") {
			continue
		}
		k := key{item.LibraryID, item.Identity}
		guid, exists := observations[k]
		if exists && guid != item.GUID {
			observations[k] = ""
		} else {
			observations[k] = item.GUID
		}
	}
	for k, guid := range observations {
		if guid == "" {
			if _, err := tx.ExecContext(ctx, `DELETE FROM plex_guids WHERE server_id = ? AND library_id = ? AND identity = ?`, serverID, k.library, k.identity); err != nil {
				return err
			}
			continue
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO plex_guids (server_id, library_id, identity, guid, observed_at) VALUES (?, ?, ?, ?, ?)
   ON CONFLICT(server_id, library_id, identity) DO UPDATE SET guid = excluded.guid, observed_at = excluded.observed_at`, serverID, k.library, k.identity, guid, at.UTC().Format(time.RFC3339Nano)); err != nil {
			return err
		}
	}
	return nil
}

// PlexGUID returns the observed GUID, or an empty string when none is stored.
func (s *Store) PlexGUID(ctx context.Context, serverID, libraryID, identity string) (string, error) {
	var guid string
	err := s.db.QueryRowContext(ctx, `SELECT guid FROM plex_guids WHERE server_id = ? AND library_id = ? AND identity = ?`, serverID, libraryID, identity).Scan(&guid)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return guid, err
}

// PlexSeriesIDs resolves Plex show GUIDs to unambiguous series identities observed in this library. An empty ID marks a known ambiguous GUID.
func (s *Store) PlexSeriesIDs(ctx context.Context, serverID, libraryID string, guids []string) (map[string]string, error) {
	ids := make(map[string]string, len(guids))
	if len(guids) == 0 {
		return ids, nil
	}
	args := []any{serverID, libraryID}
	for _, guid := range guids {
		args = append(args, guid)
	}
	in := "?" + strings.Repeat(",?", len(guids)-1)
	query := "SELECT guid, CASE WHEN COUNT(*) = 1 THEN MIN(identity) ELSE '' END FROM plex_guids WHERE server_id = ? AND library_id = ? AND identity LIKE 'tvdb:%' AND guid IN (" + in + ") GROUP BY guid" //nolint:gosec // Only placeholders are joined.
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var guid, identity string
		if err := rows.Scan(&guid, &identity); err != nil {
			return nil, err
		}
		ids[guid] = strings.TrimPrefix(identity, "tvdb:")
	}
	return ids, rows.Err()
}
