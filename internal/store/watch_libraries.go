// SPDX-License-Identifier: GPL-2.0-or-later

package store

import (
	"context"
	"database/sql"
	"errors"
)

// HasPlays reports whether any installation of this server kind has recorded a play.
func (s *Store) HasPlays(ctx context.Context, kind string) (bool, error) {
	var exists bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM watch_plays WHERE server_kind=?)`, kind).Scan(&exists)
	return exists, err
}

// PlayLibraryGap identifies a play and the item it referred to at read time.
type PlayLibraryGap struct {
	ID               int64
	NativeID, Source string
	NativeItemID     *string
}

// PlayLibraryGaps returns plays with a possible item key and no library ID.
func (s *Store) PlayLibraryGaps(ctx context.Context, kind, serverID string) (_ []PlayLibraryGap, err error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, native_id, source, native_item_id FROM watch_plays
 WHERE server_kind=? AND server_id=? AND library_id IS NULL AND (native_item_id IS NOT NULL OR source='recorder')`, kind, serverID)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, rows.Close()) }()
	var gaps []PlayLibraryGap
	for rows.Next() {
		var g PlayLibraryGap
		if err := rows.Scan(&g.ID, &g.NativeID, &g.Source, &g.NativeItemID); err != nil {
			return nil, err
		}
		gaps = append(gaps, g)
	}
	return gaps, rows.Err()
}

// PlayLibraryFill pairs a missing library with the item lookup that resolved it.
type PlayLibraryFill struct {
	PlayLibraryGap
	Library Library
}

// SaveWatchLibraries keeps the last server names separate from each play's original report.
func (s *Store) SaveWatchLibraries(ctx context.Context, c Connection, serverID string, libraries []Library, fills []PlayLibraryFill) (err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer rollbackConnection(tx, &err)
	if err := watchConnection(ctx, tx, c); err != nil {
		return err
	}
	for _, lib := range libraries {
		if lib.ID == "" || lib.Name == "" {
			continue
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO watch_libraries(server_kind, server_id, library_id, name) VALUES(?,?,?,?)
 ON CONFLICT(server_kind, server_id, library_id) DO UPDATE SET name=excluded.name WHERE watch_libraries.name<>excluded.name`, c.Kind, serverID, lib.ID, lib.Name); err != nil {
			return err
		}
	}
	if len(fills) > 0 {
		stmt, err := tx.PrepareContext(ctx, `UPDATE watch_plays SET library_id=?, library_name=?
 WHERE id=? AND server_kind=? AND server_id=? AND library_id IS NULL AND native_item_id IS NOT DISTINCT FROM ?`)
		if err != nil {
			return err
		}
		defer func() { err = errors.Join(err, stmt.Close()) }()
		for _, fill := range fills {
			if _, err := stmt.ExecContext(ctx, fill.Library.ID, fill.Library.Name, fill.ID, c.Kind, serverID, fill.NativeItemID); err != nil {
				return err
			}
		}
	}
	return tx.Commit()
}

func watchLibraryNames(ctx context.Context, tx *sql.Tx) (_ map[statsLibraryKey]string, err error) {
	rows, err := tx.QueryContext(ctx, `SELECT server_kind, server_id, library_id, name FROM watch_libraries`)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, rows.Close()) }()
	names := map[statsLibraryKey]string{}
	for rows.Next() {
		var k statsLibraryKey
		var name string
		if err := rows.Scan(&k.kind, &k.server, &k.id, &name); err != nil {
			return nil, err
		}
		names[k] = name
	}
	return names, rows.Err()
}
