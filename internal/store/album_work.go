// SPDX-License-Identifier: GPL-2.0-or-later

package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"maps"
	"slices"
)

// albumEvents maps a Lidarr event key to the queue revision that owes it. The
// key already names the installation, so a replacement can't claim it.
type albumEvents map[string]string

// unknownAlbums stands for a row that records its source but not its albums.
// Rows written before 0058 have no more detail than that.
const unknownAlbums = ""

func (a albumEvents) covers(key string) bool {
	_, unknown := a[unknownAlbums]
	_, listed := a[key]
	return unknown || listed
}

// AlbumWork lists the album events owed to one media server by Lidarr connection.
type AlbumWork map[string]albumEvents

func (p PendingRefresh) owedAlbums(server string) albumEvents {
	if owed := p.albums[server]; len(owed) > 0 {
		return owed
	}
	return albumEvents{unknownAlbums: p.destinationRevision(server)}
}

// creditAlbums drops the events an accepted refresh covered when a newer
// import replaced the queue row before the answer was saved.
func (p PendingRefresh) creditAlbums(ctx context.Context, tx *sql.Tx, server string, observed PendingRefresh) error {
	owed, paid := p.albums[server], observed.owedAlbums(server)
	before := len(owed)
	maps.DeleteFunc(owed, func(key, revision string) bool { return paid[key] == revision })
	if len(owed) == before {
		return nil
	}
	data, err := json.Marshal(p.albums)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, "UPDATE refresh_pending SET destination_albums = ? WHERE connection_id = ? AND folder = ? AND revision = ?",
		string(data), p.ConnectionID, p.Folder, p.Revision)
	return err
}

// heldAlbums reads a hold's album columns. Rows written before 0058 keep the
// empty music_albums default. Those from before 0056 name no source either, so
// every Lidarr that ever reported this folder may own the debt.
func heldAlbums(ctx context.Context, tx *sql.Tx, folder, sources, albums string) (AlbumWork, error) {
	var ids []string
	if err := json.Unmarshal([]byte(sources), &ids); err != nil {
		return nil, err
	}
	work := make(AlbumWork)
	if albums != "" {
		if err := json.Unmarshal([]byte(albums), &work); err != nil {
			return nil, err
		}
	} else if len(ids) == 0 {
		// Only Lidarr events use a folder as their title key.
		if err := groupRows(ctx, tx, "SELECT DISTINCT connection_id FROM arr_events WHERE title_key = ?", func(rows *sql.Rows) error {
			var id string
			err := rows.Scan(&id)
			ids = append(ids, id)
			return err
		}, folder); err != nil {
			return nil, err
		}
	}
	for _, id := range ids {
		if len(work[id]) == 0 {
			work[id] = albumEvents{unknownAlbums: ""}
		}
	}
	return work, nil
}

func (w AlbumWork) encode() (sources, albums string, err error) {
	sorted := slices.AppendSeq([]string{}, maps.Keys(w))
	slices.Sort(sorted)
	ids, err := json.Marshal(sorted)
	if err != nil {
		return "", "", err
	}
	data, err := json.Marshal(w)
	return string(ids), string(data), err
}

func (w AlbumWork) add(more AlbumWork) {
	for source, events := range more {
		if w[source] == nil {
			w[source] = make(albumEvents)
		}
		maps.Copy(w[source], events)
	}
}
