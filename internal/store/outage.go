// SPDX-License-Identifier: GPL-2.0-or-later

package store

import (
	"context"
	"time"
)

// OutageDelivery identifies one destination's work for one media-server outage.
// Endpoint revisions, including Discord whole-webhook credential edits,
// prevent a replacement receiving an old Recovered.
type OutageDelivery struct {
	OutageID                      string
	DestinationID                 string
	DestinationRevision           string
	DestinationCredentialRevision string
	DownDelivered                 bool
	Recovered                     bool
	RecoveredDelivered            bool // Acknowledgement deletes the retained delivery.
	RetryDelay                    time.Duration
	RetryAt                       time.Time
}

// OutageDeliveries reconciles configured destinations and returns unfinished
// deliveries, with older recoveries first. An empty downID creates no Down work.
func (s *Store) OutageDeliveries(ctx context.Context, c Connection, downID string) (_ []OutageDelivery, err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer rollbackConnection(tx, &err)
	if err := currentConnection(ctx, tx, c); err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM health_outage_deliveries
		WHERE connection_id = ? AND NOT EXISTS (SELECT 1 FROM connections d
			WHERE d.id = destination_id AND d.revision = destination_revision AND d.kind = 'discord')`, c.ID); err != nil {
		return nil, err
	}
	if downID != "" {
		if _, err := tx.ExecContext(ctx, `INSERT INTO health_outage_deliveries
			(connection_id, outage_id, destination_id, destination_revision)
			SELECT h.connection_id, h.outage_id, d.id, d.revision FROM server_health h CROSS JOIN connections d
			WHERE h.connection_id = ? AND h.outage_id = ? AND d.kind = 'discord'
			AND NOT EXISTS (SELECT 1 FROM health_outage_deliveries r
				WHERE r.connection_id = h.connection_id AND r.outage_id = h.outage_id AND r.destination_id = d.id)`, c.ID, downID); err != nil {
			return nil, err
		}
	}
	rows, err := tx.QueryContext(ctx, `SELECT outage_id, destination_id, destination_revision, down_delivered, recovered, retry_delay, retry_at,
 (SELECT credential_revision FROM connections WHERE id = destination_id)
		FROM health_outage_deliveries WHERE connection_id = ? AND
		(recovered = TRUE OR (outage_id = ? AND down_delivered = FALSE))
		ORDER BY recovered DESC, available_since, outage_id, destination_id`, c.ID, downID)
	if err != nil {
		return nil, err
	}
	var deliveries []OutageDelivery
	for rows.Next() {
		var d OutageDelivery
		var retryAt string
		if err := rows.Scan(&d.OutageID, &d.DestinationID, &d.DestinationRevision, &d.DownDelivered, &d.Recovered, &d.RetryDelay, &retryAt, &d.DestinationCredentialRevision); err != nil {
			_ = rows.Close()
			return nil, err
		}
		if retryAt != "" {
			d.RetryAt, err = time.Parse(time.RFC3339Nano, retryAt)
			if err != nil {
				_ = rows.Close()
				return nil, err
			}
		}
		deliveries = append(deliveries, d)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	return deliveries, tx.Commit()
}

// SaveOutageDelivery records an acknowledgement or failed delivery's retry deadline
// without changing another destination or outage. Acknowledgements are monotonic.
func (s *Store) SaveOutageDelivery(ctx context.Context, c Connection, d OutageDelivery) (err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer rollbackConnection(tx, &err)
	if err := currentConnection(ctx, tx, c); err != nil {
		return err
	}
	if err := currentConnection(ctx, tx, Connection{ID: d.DestinationID, Revision: d.DestinationRevision, CredentialRevision: d.DestinationCredentialRevision}); err != nil {
		return err
	}
	retryAt := ""
	if !d.RetryAt.IsZero() {
		retryAt = d.RetryAt.UTC().Format(time.RFC3339Nano)
	}
	switch {
	case d.Recovered && d.RecoveredDelivered:
		_, err = tx.ExecContext(ctx, `DELETE FROM health_outage_deliveries
			WHERE connection_id = ? AND outage_id = ? AND destination_id = ? AND destination_revision = ? AND recovered = TRUE`,
			c.ID, d.OutageID, d.DestinationID, d.DestinationRevision)
	case d.Recovered:
		_, err = tx.ExecContext(ctx, `UPDATE health_outage_deliveries SET retry_delay = ?, retry_at = ?
			WHERE connection_id = ? AND outage_id = ? AND destination_id = ? AND destination_revision = ? AND recovered = TRUE`,
			int64(d.RetryDelay), retryAt, c.ID, d.OutageID, d.DestinationID, d.DestinationRevision)
	default:
		_, err = tx.ExecContext(ctx, `UPDATE health_outage_deliveries SET down_delivered = ?, retry_delay = ?, retry_at = ?
			WHERE connection_id = ? AND outage_id = ? AND destination_id = ? AND destination_revision = ?
			AND recovered = FALSE AND down_delivered = FALSE`,
			d.DownDelivered, int64(d.RetryDelay), retryAt, c.ID, d.OutageID, d.DestinationID, d.DestinationRevision)
		if err == nil && d.DownDelivered {
			_, err = tx.ExecContext(ctx, `UPDATE server_health SET down_emitted = TRUE
				WHERE connection_id = ? AND outage_id = ?`, c.ID, d.OutageID)
		}
	}
	if err != nil {
		return err
	}
	return tx.Commit()
}
