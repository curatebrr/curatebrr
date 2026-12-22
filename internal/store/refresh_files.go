// SPDX-License-Identifier: GPL-2.0-or-later

package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"path"
	"slices"
)

// FileChange identifies one queued path and its delivery across attempts.
type FileChange struct {
	Path     string
	Revision string
	Sent     bool
}

func queueFiles(ctx context.Context, tx *sql.Tx, rt RuntimeHistory, source Connection, event ArrEvent, folder string, files []string) error {
	if event.Type == "MovieDelete" || event.Type == "SeriesDelete" {
		var data string
		err := tx.QueryRowContext(ctx, "SELECT files FROM arr_titles WHERE connection_id=? AND arr_id=?", source.ID, event.TitleID).Scan(&data)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		var prior []ArrFile
		if err := json.Unmarshal([]byte(data), &prior); err != nil {
			return err
		}
		for _, f := range prior {
			if withinFolder(f.Path, folder) {
				files = append(files, f.Path)
			}
		}
	}
	if len(files) == 0 {
		return nil
	}
	var servers []string
	err := groupRows(ctx, tx, `SELECT c.id FROM connections c WHERE c.kind IN ('jellyfin','emby')
        AND EXISTS (SELECT 1 FROM connection_libraries l WHERE l.connection_id=c.id AND l.selected=TRUE)`, func(rows *sql.Rows) error {
		var id string
		if err := rows.Scan(&id); err != nil {
			return err
		}
		if rt.trigger(id, event.Date) {
			servers = append(servers, id)
		}
		return nil
	})
	if err != nil {
		return err
	}
	for _, file := range files {
		file = path.Clean(file)
		if !path.IsAbs(file) || file == folder || !withinFolder(file, folder) {
			continue
		}
		for _, server := range servers {
			if _, err := tx.ExecContext(ctx, `INSERT INTO refresh_files(server_id,connection_id,folder,title_id,path,revision)
             VALUES(?,?,?,?,?,?) ON CONFLICT(server_id,folder,connection_id,title_id,path)
             DO UPDATE SET revision=excluded.revision,sent=FALSE`, server, source.ID, folder, event.TitleID, file, rand.Text()); err != nil {
				return err
			}
		}
	}
	return nil
}

func requeueFiles(ctx context.Context, tx *sql.Tx, r RefreshConfirmation) error {
	for _, change := range r.Changes {
		if _, err := tx.ExecContext(ctx, `INSERT INTO refresh_files(server_id,connection_id,folder,title_id,path,revision) VALUES(?,?,?,?,?,?)
            ON CONFLICT(server_id,folder,connection_id,title_id,path) DO NOTHING`, r.ServerID, r.ConnectionID, r.Folder, r.TitleID, change.Path, rand.Text()); err != nil {
			return err
		}
	}
	return nil
}

func loadFiles(ctx context.Context, tx *sql.Tx, c Connection, folder string, targets []RefreshConfirmation) ([]RefreshConfirmation, error) {
	rows, err := tx.QueryContext(ctx, `SELECT connection_id,title_id,path,revision,sent FROM refresh_files WHERE server_id=? AND folder=? ORDER BY path`, c.ID, folder)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var source string
		var id int64
		var change FileChange
		if err := rows.Scan(&source, &id, &change.Path, &change.Revision, &change.Sent); err != nil {
			return nil, err
		}
		for i := range targets {
			r := &targets[i]
			if r.ConnectionID != source || r.TitleID != id {
				continue
			}
			r.Changes = append(r.Changes, change)
			// Only whole-title removals need a folder expanded into exact paths.
			// File-level absences already exclude upgrades.
			if slices.Contains(r.Absent, folder) && !slices.ContainsFunc(r.Expected, func(f ArrFile) bool { return f.Path == change.Path }) && !slices.Contains(r.Absent, change.Path) {
				r.Absent = append(r.Absent, change.Path)
			}
			break
		}
	}
	return slices.DeleteFunc(targets, func(r RefreshConfirmation) bool { return len(r.Changes) == 0 }), rows.Err()
}

// RecordFileDelivery fences an accepted file against a newer import of the same path.
func (s *Store) RecordFileDelivery(ctx context.Context, c Connection, changes []FileChange) (err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer rollbackConnection(tx, &err)
	if err := currentConnection(ctx, tx, c); err != nil {
		return err
	}
	for _, f := range changes {
		if _, err := tx.ExecContext(ctx, "UPDATE refresh_files SET sent=TRUE WHERE server_id=? AND revision=?", c.ID, f.Revision); err != nil {
			return err
		}
	}
	return tx.Commit()
}
