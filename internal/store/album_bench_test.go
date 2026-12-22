// SPDX-License-Identifier: GPL-2.0-or-later

package store

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/curatebrr/curatebrr/internal/groups"
)

// The album reads must cost what the owed work costs, not what the retained
// history costs. Each benchmark seeds benchHistory rows of history that the
// measured call must not read, plus the one album it does read.
const benchHistory = 50_000

type albumBench struct {
	db     *Store
	lidarr Connection
	plex   Connection
	at     time.Time
}

func newAlbumBench(b *testing.B) albumBench {
	b.Helper()
	ctx := context.Background()
	db, err := openTestStore(ctx, filepath.Join(b.TempDir(), "albums.db"))
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() {
		if err := db.Close(); err != nil {
			b.Errorf("close benchmark database: %v", err)
		}
	})
	lidarr, err := db.CreateConnection(ctx, Connection{Uses: &groups.Uses{Refreshes: true}, Kind: "lidarr", Webhook: &WebhookCredentials{Username: "test", PasswordHash: "fixture"}, URL: "http://lidarr.invalid"}, "key")
	if err != nil {
		b.Fatal(err)
	}
	plex, err := db.CreateConnection(ctx, Connection{Uses: &groups.Uses{Refreshes: true}, Kind: "plex", URL: "http://plex.invalid",
		Libraries: []Library{{ID: "music", Type: "artist", Paths: []string{"/Music"}}}, SelectedLibraries: []string{"music"}}, "token")
	if err != nil {
		b.Fatal(err)
	}
	return albumBench{db: db, lidarr: lidarr, plex: plex, at: time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)}
}

func (f albumBench) seed(b *testing.B, insert string, args func(i int) []any) {
	b.Helper()
	ctx := context.Background()
	tx, err := f.db.db.BeginTx(ctx, nil)
	if err != nil {
		b.Fatal(err)
	}
	stmt, err := tx.PrepareContext(ctx, insert)
	if err != nil {
		b.Fatal(err)
	}
	for i := range benchHistory {
		if _, err := stmt.ExecContext(ctx, args(i)...); err != nil {
			b.Fatal(err)
		}
	}
	if err := stmt.Close(); err != nil {
		b.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		b.Fatal(err)
	}
}

func benchGroup(i int) string { return fmt.Sprintf("%08d-0000-0000-0000-000000000000", i) }

func lidarrDownload(group, folder string) string {
	return `{"eventType":"Download","artist":{"mbId":"11111111-1111-1111-1111-111111111111","name":"Artist"},"album":{"mbId":"` +
		group + `","title":"Album"},"trackFiles":[{"path":"` + folder + `/01.flac"}]}`
}

// BenchmarkRecordAlbumRefreshSent owes one album read on a Lidarr connection
// whose event log holds benchHistory other albums' Downloads.
func BenchmarkRecordAlbumRefreshSent(b *testing.B) {
	f := newAlbumBench(b)
	ctx := context.Background()
	occurred := f.at.Add(-time.Hour).Format(time.RFC3339Nano)
	f.seed(b, `INSERT INTO arr_events (connection_id, event_key, history_id, title_id, title_key, event_type, occurred_at, payload, backfill)
	 VALUES (?, ?, 0, 0, ?, 'Download', ?, ?, FALSE)`, func(i int) []any {
		group, folder := benchGroup(i), fmt.Sprintf("/Music/Artist/Album %d", i)
		return []any{f.lidarr.ID, lidarrEventKey(f.lidarr.ArrGeneration, "Download", folder, group), folder, occurred, lidarrDownload(group, folder)}
	})
	folder := "/Music/Artist/Target"
	group := "99999999-9999-9999-9999-999999999999"
	if _, err := f.db.db.ExecContext(ctx, `INSERT INTO arr_events (connection_id, event_key, history_id, title_id, title_key, event_type, occurred_at, payload, backfill)
	 VALUES (?, ?, 0, 0, ?, 'Download', ?, ?, FALSE)`, f.lidarr.ID, lidarrEventKey(f.lidarr.ArrGeneration, "Download", folder, group), folder, occurred, lidarrDownload(group, folder)); err != nil {
		b.Fatal(err)
	}
	for b.Loop() {
		if err := f.db.RecordAlbumRefreshSent(ctx, f.plex, folder, f.at, f.at.Add(time.Minute)); err != nil {
			b.Fatal(err)
		}
	}
	b.StopTimer()
	checks, err := f.db.AlbumChecks(ctx)
	if err != nil || len(checks) != 1 {
		b.Fatalf("want one owed read, got %d (%v)", len(checks), err)
	}
}

// BenchmarkAlbumChecks reads one owed check beside benchHistory retired ones.
func BenchmarkAlbumChecks(b *testing.B) {
	f := newAlbumBench(b)
	ctx := context.Background()
	at := f.at.Format(time.RFC3339Nano)
	insert := `INSERT INTO album_checks (server_id, connection_id, release_group, arr_generation, server_revision, artist_id, artist_name, title,
	 folder, import_id, imported_at, sent_at, due_at, expected, reads, retired, revision) VALUES (?, ?, ?, ?, ?, '', 'Artist', 'Album', '/Music', ?, 0, ?, ?, '', 0, ?, 'r')`
	f.seed(b, insert, func(i int) []any {
		return []any{f.plex.ID, f.lidarr.ID, benchGroup(i), f.lidarr.ArrGeneration, f.plex.Revision, benchGroup(i), at, at, true}
	})
	if _, err := f.db.db.ExecContext(ctx, insert, f.plex.ID, f.lidarr.ID, "owed", f.lidarr.ArrGeneration, f.plex.Revision, "owed", at, at, false); err != nil {
		b.Fatal(err)
	}
	for b.Loop() {
		checks, err := f.db.AlbumChecks(ctx)
		if err != nil || len(checks) != 1 {
			b.Fatalf("want one owed read, got %d (%v)", len(checks), err)
		}
	}
}

// BenchmarkAlbumConfirmationsSince reads the digest's one new album beside
// benchHistory albums confirmed before since.
func BenchmarkAlbumConfirmationsSince(b *testing.B) {
	f := newAlbumBench(b)
	ctx := context.Background()
	insert := `INSERT INTO album_confirmations (connection_id, release_group, server_id, arr_generation, server_revision, artist_id, artist_name,
	 title, confirmed_at, observed_tracks, expected_tracks) VALUES (?, ?, ?, ?, ?, '', 'Artist', 'Album', ?, 10, 10)`
	old := f.at.Add(-24 * time.Hour).Format(time.RFC3339Nano)
	f.seed(b, insert, func(i int) []any {
		return []any{f.lidarr.ID, benchGroup(i), f.plex.ID, f.lidarr.ArrGeneration, f.plex.Revision, old}
	})
	if _, err := f.db.db.ExecContext(ctx, insert, f.lidarr.ID, "new", f.plex.ID, f.lidarr.ArrGeneration, f.plex.Revision, f.at.Format(time.RFC3339Nano)); err != nil {
		b.Fatal(err)
	}
	since := f.at.Add(-time.Hour)
	for b.Loop() {
		rows, err := f.db.AlbumConfirmations(ctx, since)
		if err != nil {
			b.Fatal(err)
		}
		n := 0
		for _, row := range rows {
			if row.ConfirmedAt.After(since) {
				n++
			}
		}
		if n != 1 {
			b.Fatalf("want one album after since, got %d", n)
		}
	}
}
