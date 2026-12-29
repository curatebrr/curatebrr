// SPDX-License-Identifier: GPL-2.0-or-later

package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/curatebrr/curatebrr/internal/groups"
)

// PendingRefresh owns one source's latest activity for a containing folder.
// Dispatch groups sources sharing a folder and completes only observed revisions.
type PendingRefresh struct {
	ConnectionID string
	Folder       string
	ActivityAt   time.Time
	OccurredAt   time.Time
	retained     []string
	destinations map[string]string
	albums       map[string]albumEvents
	Revision     string
	CompareOnly  bool
}

const pendingSelect = "SELECT connection_id, folder, activity_at, revision, compare_only, occurred_at, retained_servers, destination_revisions, destination_albums FROM refresh_pending"

// PendingRefreshes returns queued activity ordered by folder and source.
func (s *Store) PendingRefreshes(ctx context.Context) ([]PendingRefresh, error) {
	return s.pendingRefreshes(ctx, pendingSelect+" ORDER BY folder, connection_id")
}

// PendingRefreshFolder returns a folder's queued activity ordered by source.
func (s *Store) PendingRefreshFolder(ctx context.Context, folder string) ([]PendingRefresh, error) {
	return s.pendingRefreshes(ctx, pendingSelect+" WHERE folder = ? ORDER BY connection_id", folder)
}

func (s *Store) pendingRefreshes(ctx context.Context, query string, arguments ...any) ([]PendingRefresh, error) {
	rows, err := s.db.QueryContext(ctx, query, arguments...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	all := make([]PendingRefresh, 0)
	for rows.Next() {
		pending, err := scanPending(rows)
		if err != nil {
			return nil, err
		}
		all = append(all, pending)
	}
	return all, rows.Err()
}

func scanPending(rows interface{ Scan(...any) error }) (PendingRefresh, error) {
	var pending PendingRefresh
	var err error
	var date, retained, destinations, albums string
	var occurred sql.NullString
	if err := rows.Scan(&pending.ConnectionID, &pending.Folder, &date, &pending.Revision, &pending.CompareOnly, &occurred, &retained, &destinations, &albums); err != nil {
		return pending, err
	}
	if retained != "[]" {
		if err := json.Unmarshal([]byte(retained), &pending.retained); err != nil {
			return pending, err
		}
	}
	if destinations != "{}" {
		if err := json.Unmarshal([]byte(destinations), &pending.destinations); err != nil {
			return pending, err
		}
	}
	if albums != "{}" {
		if err := json.Unmarshal([]byte(albums), &pending.albums); err != nil {
			return pending, err
		}
	}
	pending.ActivityAt, err = time.Parse(time.RFC3339Nano, date)
	if err != nil {
		return pending, err
	}
	if occurred.Valid {
		pending.OccurredAt, err = time.Parse(time.RFC3339Nano, occurred.String)
		if err != nil {
			return pending, err
		}
	}
	return pending, nil
}

// CompleteRefresh preserves activity committed while an older request was in flight.
// Every captured endpoint and credential must still match in this transaction.
func (s *Store) CompleteRefresh(ctx context.Context, pending []PendingRefresh, connections []Connection) (err error) {
	defer func() {
		if err == nil {
			s.NotifyUI()
		}
	}()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer rollbackConnection(tx, &err)
	for _, c := range connections {
		if err := currentConnection(ctx, tx, c); err != nil {
			return err
		}
	}
	for _, row := range pending {
		if _, err := tx.ExecContext(ctx, `DELETE FROM refresh_files
            WHERE connection_id = ? AND folder = ?
            AND EXISTS (SELECT 1 FROM refresh_pending p
                WHERE p.connection_id = refresh_files.connection_id AND p.folder = refresh_files.folder AND p.revision = ?)
            AND NOT EXISTS (SELECT 1 FROM refresh_held h
                WHERE h.server_id = refresh_files.server_id AND h.folder = refresh_files.folder)`, row.ConnectionID, row.Folder, row.Revision); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM refresh_pending WHERE connection_id = ? AND folder = ? AND revision = ?", row.ConnectionID, row.Folder, row.Revision); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// RefreshChanges is a coalesced wake-up signal. The durable queue is authoritative.
func (s *Store) RefreshChanges() <-chan struct{} { return s.refreshWake }

func (s *Store) signalRefresh() {
	s.NotifyUI()
	select {
	case s.refreshWake <- struct{}{}:
	default:
	}
}

// queueFolder records album as owed when Lidarr reported the activity. Video
// sources pass an empty key and use refresh_targets instead.
func (s *Store) queueFolder(ctx context.Context, tx *sql.Tx, rt RuntimeHistory, id, folder, album string, occurred time.Time) error {
	if !path.IsAbs(folder) || path.Clean(folder) == "/" {
		return nil
	}
	folder = path.Clean(folder)
	now := s.now().UTC()
	revision := rand.Text()
	destinations, albums, err := rt.pendingDestinations(ctx, tx, id, folder, album, revision, occurred, now)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM refresh_pending WHERE connection_id = ? AND folder = ?", id, folder); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, "INSERT INTO refresh_pending (connection_id, folder, activity_at, revision, occurred_at, destination_revisions, destination_albums) VALUES (?, ?, ?, ?, ?, ?, ?)",
		id, folder, now.Format(time.RFC3339Nano), revision, occurred.UTC().Format(time.RFC3339Nano), destinations, albums)
	return err
}

// A new event owns the quiet deadline. For destinations excluded from that
// event, carry forward any earlier obligation in the same transaction.
func (r RuntimeHistory) pendingDestinations(ctx context.Context, tx *sql.Tx, id, folder, album, revision string, occurred, received time.Time) (string, string, error) {
	// Persist both decisions. Timestamps alone cannot order an import and
	// a pause (or resume) committed in different transactions at one instant.
	previous, err := scanPending(tx.QueryRowContext(ctx, pendingSelect+" WHERE connection_id=? AND folder=?", id, folder))
	found := err == nil
	if !found && !errors.Is(err, sql.ErrNoRows) {
		return "", "", err
	}
	destinations := make(map[string]string)
	albums := make(map[string]albumEvents)
	err = groupRows(ctx, tx, `SELECT c.id, r.server_id IS NOT NULL
        FROM connections c LEFT JOIN pending_delivery_receipts r
        ON r.server_id=c.id AND r.server_revision=c.revision AND r.connection_id=? AND r.folder=?
        WHERE c.kind IN ('plex','silo','jellyfin','emby') ORDER BY c.id`, func(rows *sql.Rows) error {
		var server string
		var delivered bool
		if err := rows.Scan(&server, &delivered); err != nil {
			return err
		}
		// Replacing the pending row deletes its receipts. Carry forward
		// only unpaid work if this import itself falls in a gap.
		unpaid := found && !delivered && r.Owed(server, previous)
		if album != "" && unpaid {
			albums[server] = maps.Clone(previous.owedAlbums(server))
		}
		switch {
		case r.outsidePauses(groups.Refreshes, server, occurred, received):
			destinations[server] = revision
			if album != "" {
				if albums[server] == nil {
					albums[server] = make(albumEvents)
				}
				albums[server][album] = revision
			}
		case unpaid:
			destinations[server] = previous.destinationRevision(server)
		default:
			destinations[server] = ""
		}
		return nil
	}, id, folder)
	if err != nil {
		return "", "", err
	}
	data, err := json.Marshal(destinations)
	if err != nil {
		return "", "", err
	}
	owed, err := json.Marshal(albums)
	return string(data), string(owed), err
}

// Rows from before 0056 and destinations added later use the row revision.
func (p PendingRefresh) destinationRevision(server string) string {
	if rev, ok := p.destinations[server]; ok {
		return rev
	}
	return p.Revision
}

type arrRefresh struct {
	files    []string
	folders  []string
	absent   []string
	fallback string
	removal  bool
}

// ArrEventFolders uses the same path resolution as ingestion's refresh queue.
func ArrEventFolders(source Connection, event ArrEvent) ([]string, error) {
	resolved, err := resolveArrRefresh(source, event)
	return resolved.folders, err
}

func resolveArrRefresh(source Connection, event ArrEvent) (arrRefresh, error) {
	var payload struct {
		SourceTitle string `json:"sourceTitle"`
		Data        struct {
			Reason             string `json:"reason"`
			ImportedPath       string `json:"importedPath"`
			SourcePath         string `json:"sourcePath"`
			Path               string `json:"path"`
			SourceRelativePath string `json:"sourceRelativePath"`
			RelativePath       string `json:"relativePath"`
		} `json:"data"`
		Movie struct {
			Path       string `json:"path"`
			FolderPath string `json:"folderPath"`
		} `json:"movie"`
		Series struct {
			Path string `json:"path"`
		} `json:"series"`
	}
	if err := json.Unmarshal(event.Payload, &payload); err != nil {
		return arrRefresh{}, err
	}
	root := payload.Movie.Path
	if source.Kind == "sonarr" {
		root = payload.Series.Path
	}
	if root == "" {
		root = event.TitleKey
	}
	resolve := func(absolute, relative string) string {
		if path.IsAbs(absolute) {
			return absolute
		}
		if path.IsAbs(root) && relative != "" {
			return path.Join(root, relative)
		}
		return ""
	}
	var files, folders, absent []string
	fallback := ""
	switch event.Type {
	case "downloadFolderImported", "movieFolderImported", "seriesFolderImported":
		// DroppedPath is the download's old location, never a media folder.
		if path.IsAbs(payload.Data.ImportedPath) {
			files = append(files, payload.Data.ImportedPath)
			folders = append(folders, path.Dir(payload.Data.ImportedPath))
		} else {
			folders = append(folders, root)
		}
	case "movieFileRenamed", "episodeFileRenamed":
		oldPath := resolve(payload.Data.SourcePath, payload.Data.SourceRelativePath)
		if oldPath == "" && path.IsAbs(payload.SourceTitle) {
			oldPath = payload.SourceTitle
		}
		newPath := resolve(payload.Data.Path, payload.Data.RelativePath)
		if newPath != "" {
			fallback = path.Dir(newPath)
		}
		if oldPath != "" && oldPath != newPath {
			absent = append(absent, oldPath)
		}
		for _, name := range []string{oldPath, newPath} {
			if name != "" {
				files = append(files, name)
				folders = append(folders, path.Dir(name))
			}
		}
	case "movieFileDeleted", "episodeFileDeleted":
		name := payload.SourceTitle
		if !path.IsAbs(name) {
			name = resolve(payload.Data.Path, payload.Data.RelativePath)
		}
		if path.IsAbs(name) {
			files = append(files, name)
			folders = append(folders, path.Dir(name))
			// An upgrade is confirmed by its replacement file. In particular,
			// Silo may retain the old version while already serving the new one.
			if !strings.EqualFold(payload.Data.Reason, "Upgrade") {
				absent = append(absent, name)
			}
		} else {
			folders = append(folders, root)
		}
	case "MovieDelete":
		folder := payload.Movie.FolderPath
		if folder == "" {
			folder = root
		}
		folders = append(folders, folder)
		absent = append(absent, folder)
	case "SeriesDelete":
		folders = append(folders, root)
		absent = append(absent, root)
	}
	removal := slices.Contains([]string{"MovieDelete", "SeriesDelete", "movieFileDeleted", "episodeFileDeleted"}, event.Type)
	if strings.EqualFold(payload.Data.Reason, "Upgrade") && (event.Type == "movieFileDeleted" || event.Type == "episodeFileDeleted") {
		removal = false
	}
	cleaned := make([]string, 0, len(folders))
	for _, folder := range folders {
		folder = path.Clean(folder)
		if path.IsAbs(folder) && folder != "/" && !slices.Contains(cleaned, folder) {
			cleaned = append(cleaned, folder)
		}
	}
	return arrRefresh{files, cleaned, absent, fallback, removal}, nil
}

func (s *Store) queueArrEvent(ctx context.Context, tx *sql.Tx, rt RuntimeHistory, source Connection, event ArrEvent) error {
	if event.Backfill {
		return nil
	}
	if !slices.Contains([]string{"downloadFolderImported", "movieFolderImported", "seriesFolderImported", "movieFileRenamed", "episodeFileRenamed", "movieFileDeleted", "episodeFileDeleted", "MovieDelete", "SeriesDelete"}, event.Type) {
		return nil
	}
	resolved, err := resolveArrRefresh(source, event)
	if err != nil {
		return err
	}
	for _, folder := range resolved.folders {
		if err := s.queueFolder(ctx, tx, rt, source.ID, folder, "", event.Date); err != nil {
			return err
		}
		for server := range rt.Resolution.Groups[groups.Refreshes].Connections {
			if rt.trigger(server, event.Date) {
				if _, err := tx.ExecContext(ctx, "DELETE FROM paused_targets WHERE server_id=? AND connection_id=? AND folder=? AND title_id=?", server, source.ID, folder, event.TitleID); err != nil {
					return err
				}
			}
		}
		if err := queueFiles(ctx, tx, rt, source, event, folder, resolved.files); err != nil {
			return err
		}
		if err := queueConfirmationTarget(ctx, tx, source, event, folder, resolved.absent, resolved.fallback, resolved.removal); err != nil {
			return err
		}
	}
	return nil
}

// matchesPending checks the active subset for target capture.
// An observed source paused in flight still owns its revision. Ignore a paused
// neighbor that the scheduler never reserved. Held delivery requires an empty
// folder so it cannot retire another source's obligation.
func (s *Store) matchesPending(ctx context.Context, tx *sql.Tx, folder string, pending []PendingRefresh) (bool, error) {
	rt, err := s.runtime(ctx, tx)
	if err != nil {
		return false, err
	}
	observed := make(map[string]string, len(pending))
	for _, p := range pending {
		observed[p.ConnectionID] = p.Revision
	}
	count, valid := 0, true
	err = groupRows(ctx, tx, "SELECT connection_id, revision, compare_only FROM refresh_pending WHERE folder = ?", func(rows *sql.Rows) error {
		var p PendingRefresh
		if err := rows.Scan(&p.ConnectionID, &p.Revision, &p.CompareOnly); err != nil {
			return err
		}
		revision, included := observed[p.ConnectionID]
		if len(pending) > 0 && !included && !rt.AllowsPending(p) {
			return nil
		}
		count++
		valid = valid && included && revision == p.Revision
		return nil
	}, folder)
	return valid && (len(pending) == 0 || count > 0), err
}

// unpaidPending returns the captured rows that are still queued and that this
// server has neither accepted nor been excluded from.
func unpaidPending(ctx context.Context, tx *sql.Tx, server Connection, folder string, pending []PendingRefresh) ([]PendingRefresh, error) {
	var unpaid []PendingRefresh
	err := groupRows(ctx, tx, `SELECT p.connection_id, p.revision FROM refresh_pending p
        LEFT JOIN pending_delivery_receipts r ON r.connection_id = p.connection_id AND r.folder = p.folder
          AND r.server_id = ? AND r.server_revision = ?
        WHERE p.folder = ? AND r.server_id IS NULL`, func(rows *sql.Rows) error {
		var id, revision string
		if err := rows.Scan(&id, &revision); err != nil {
			return err
		}
		for _, p := range pending {
			if p.ConnectionID == id && p.Revision == revision && p.destinationRevision(server.ID) != "" {
				unpaid = append(unpaid, p)
			}
		}
		return nil
	}, server.ID, server.Revision, folder)
	return unpaid, err
}
