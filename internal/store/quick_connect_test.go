// SPDX-License-Identifier: GPL-2.0-or-later

package store

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestPendingDevicesIsolateUnreadableRecord(t *testing.T) {
	s, err := openTestStore(t.Context(), filepath.Join(t.TempDir(), "devices.db"))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, s.Close()) })
	_, err = s.db.ExecContext(t.Context(), "INSERT INTO application_secrets(name,value) VALUES(?,?)", "quick.bad", []byte("bad"))
	require.NoError(t, err)
	d := PendingDevice{ID: "valid", Secret: "fixture", ExpiresAt: time.Now().UTC()}
	require.NoError(t, s.SavePendingDevice(t.Context(), d))
	devices, err := s.PendingDevices(t.Context())
	require.Error(t, err)
	require.Equal(t, []PendingDevice{d}, devices)
}
