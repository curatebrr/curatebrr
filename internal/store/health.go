// SPDX-License-Identifier: GPL-2.0-or-later

package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// ErrConnectionChanged rejects work prepared from an earlier connection snapshot.
var ErrConnectionChanged = errors.New("connection changed")

// ServerHealth retains capabilities and outage identity for one server.
type ServerHealth struct {
	ConnectionID     string    `json:"connectionId"`
	Revision         string    `json:"-"`
	Failures         int       `json:"failures"`
	Unhealthy        bool      `json:"unhealthy"`
	LastError        string    `json:"lastError,omitempty"`
	Build            string    `json:"build"`
	RefreshCapable   bool      `json:"refreshCapable"`
	ItemFiles        bool      `json:"itemFiles"`
	RefreshStatus    string    `json:"refreshStatus"`
	ItemFilesStatus  string    `json:"itemFilesStatus"`
	ProbeTitleID     string    `json:"probeTitleId,omitempty"`
	OutageID         string    `json:"outageId"`
	AvailableSince   time.Time `json:"availableSince,omitempty"`
	DownEmitted      bool      `json:"-"`
	PendingRecovered string    `json:"-"` // Oldest undelivered Recovered outage ID.
}

// ServerHealth reads health for the current evidence revision.
func (s *Store) ServerHealth(ctx context.Context, id string) (ServerHealth, error) {
	return readServerHealth(ctx, s.db, id)
}

type healthReader interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func readServerHealth(ctx context.Context, db healthReader, id string) (ServerHealth, error) {
	h := ServerHealth{ConnectionID: id, RefreshStatus: "unproven", ItemFilesStatus: "unproven"}
	var since string
	err := db.QueryRowContext(ctx, `SELECT h.connection_revision, h.failures, h.unhealthy, h.last_error, h.build,
		h.refresh_capable, h.item_files, h.refresh_status, h.item_files_status, h.probe_title_id, h.outage_id, h.available_since, h.down_emitted,
		COALESCE((SELECT r.outage_id FROM health_outage_deliveries r
			JOIN connections d ON d.id = r.destination_id AND d.revision = r.destination_revision AND d.kind = 'discord'
			WHERE r.connection_id = h.connection_id AND r.recovered = TRUE
			ORDER BY r.available_since, r.outage_id LIMIT 1), '')
		FROM server_health h JOIN connections c ON c.id = h.connection_id AND c.revision = h.connection_revision
		WHERE h.connection_id = ?`, id).
		Scan(&h.Revision, &h.Failures, &h.Unhealthy, &h.LastError, &h.Build, &h.RefreshCapable, &h.ItemFiles, &h.RefreshStatus, &h.ItemFilesStatus, &h.ProbeTitleID, &h.OutageID, &since, &h.DownEmitted, &h.PendingRecovered)
	if errors.Is(err, sql.ErrNoRows) {
		return h, nil
	}
	if err == nil && since != "" {
		h.AvailableSince, err = time.Parse(time.RFC3339Nano, since)
	}
	return h, err
}

// SaveServerHealth rejects results of calls begun before endpoint replacement.
// Clearing an outage with an acknowledged Down retains its Recovered event in
// the same transaction. PendingRecovered is read-only delivery state.
func (s *Store) SaveServerHealth(ctx context.Context, c Connection, h ServerHealth) (err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer rollbackConnection(tx, &err)
	if err := currentConnection(ctx, tx, c); err != nil {
		return err
	}
	if h.OutageID == "" {
		if _, err := tx.ExecContext(ctx, `DELETE FROM health_outage_deliveries
			WHERE connection_id = ? AND recovered = FALSE AND down_delivered = FALSE`, c.ID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE health_outage_deliveries SET recovered = TRUE, retry_delay = 0, retry_at = '',
			available_since = (SELECT available_since FROM server_health WHERE connection_id = ?)
			WHERE connection_id = ? AND recovered = FALSE AND down_delivered = TRUE`,
			c.ID, c.ID); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM server_health WHERE connection_id = ?", c.ID); err != nil {
		return err
	}
	since := ""
	if !h.AvailableSince.IsZero() {
		since = h.AvailableSince.UTC().Format(time.RFC3339Nano)
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO server_health
		(connection_id, connection_revision, failures, unhealthy, last_error, build, refresh_capable, item_files, refresh_status, item_files_status, probe_title_id, outage_id, available_since, down_emitted)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		c.ID, c.Revision, h.Failures, h.Unhealthy, h.LastError, h.Build, h.RefreshCapable, h.ItemFiles, h.RefreshStatus, h.ItemFilesStatus, h.ProbeTitleID, h.OutageID, since, h.DownEmitted)
	if err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.signalRefresh()
	return nil
}

func currentConnection(ctx context.Context, tx *sql.Tx, c Connection) error {
	var revision, credentialRevision string
	err := tx.QueryRowContext(ctx, "SELECT revision, credential_revision FROM connections WHERE id = ?", c.ID).Scan(&revision, &credentialRevision)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrConnectionNotFound
	}
	if err != nil {
		return err
	}
	if revision != c.Revision || credentialRevision != c.CredentialRevision {
		return ErrConnectionChanged
	}
	return nil
}
