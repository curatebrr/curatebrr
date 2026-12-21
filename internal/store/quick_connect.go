// SPDX-License-Identifier: GPL-2.0-or-later

package store

import (
	"context"
	"encoding/json"
	"errors"
	"time"
)

// PendingDevice is enough to revoke a late Jellyfin or Silo approval. It contains
// neither a login token nor the browser proof required to consume an attempt.
// ServerID is the ID the Quick Connect API reports, and Kind is empty for records
// saved before Silo sign-in, which were all Jellyfin.
type PendingDevice struct {
	ID, Kind, ServerID, Address, DeviceID, Secret string
	ExpiresAt                                     time.Time
}

const devicePrefix = "quick."

// SavePendingDevice seals the challenge with its unique storage key as associated data.
func (s *Store) SavePendingDevice(ctx context.Context, d PendingDevice) error {
	data, err := json.Marshal(d) //nolint:gosec // Sealed below before leaving this function.
	if err != nil {
		return err
	}
	name := devicePrefix + d.ID
	encrypted := s.credentials.Seal(nil, nil, data, []byte(name)) //nolint:gosec // NewGCMWithRandomNonce generates the nonce internally.
	_, err = s.db.ExecContext(ctx, "INSERT INTO application_secrets(name,value) VALUES(?,?)", name, encrypted)
	return err
}

// PendingDevices returns readable challenges even if another row is damaged.
// Leave unreadable ciphertext intact in case the key can be restored.
func (s *Store) PendingDevices(ctx context.Context) ([]PendingDevice, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT name,value FROM application_secrets WHERE name LIKE 'quick.%'")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []PendingDevice
	var unreadable error
	for rows.Next() {
		var name string
		var value []byte
		if err := rows.Scan(&name, &value); err != nil {
			return nil, err
		}
		data, err := s.openConnectionValue(value, name)
		var d PendingDevice
		if err != nil || json.Unmarshal([]byte(data), &d) != nil {
			unreadable = errors.New("unreadable Quick Connect record")
			continue
		}
		result = append(result, d)
	}
	return result, errors.Join(unreadable, rows.Err())
}

// ForgetPendingDevice deletes the encrypted challenge after logout or expiry.
func (s *Store) ForgetPendingDevice(ctx context.Context, id string) error {
	_, err := s.db.ExecContext(ctx, "DELETE FROM application_secrets WHERE name=?", devicePrefix+id)
	return err
}
