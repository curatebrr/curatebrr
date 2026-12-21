// SPDX-License-Identifier: GPL-2.0-or-later

package tautulli

import (
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRepairNumericShapes(t *testing.T) {
	for _, raw := range []string{
		`{"row_id":"17","user_id":"42","rating_key":"100","started":"1700000000","stopped":"1700000050","play_duration":"40","paused_counter":"10","media_index":"","parent_media_index":""}`,
		`{"row_id":17,"user_id":42,"rating_key":100,"started":1700000000,"stopped":1700000050,"play_duration":40,"paused_counter":10,"media_index":null,"parent_media_index":null}`,
	} {
		var row Row
		require.NoError(t, json.Unmarshal([]byte(raw), &row))
		require.Equal(t, new(int64(1700000000)), row.Started)
		require.Equal(t, new(float64(40)), row.PlayDuration)
		require.Nil(t, row.Season)
		require.Nil(t, row.Episode)
		require.Equal(t, "17", ID(row.ID))
	}
	var episode Row
	require.NoError(t, json.Unmarshal([]byte(`{"parent_media_index":"0","media_index":"2"}`), &episode))
	require.Equal(t, new(int64(0)), episode.Season)
	require.Equal(t, new(int64(2)), episode.Episode)
}
func TestRepairBasicAuth(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, password, ok := r.BasicAuth()
		assert.True(t, ok)
		assert.Equal(t, "proxy", user)
		assert.Equal(t, "password", password)
		assert.Equal(t, "separate-api-key", r.URL.Query().Get("apikey"))
		_, _ = w.Write([]byte(`{"response":{"result":"success","data":{"pms_identifier":"machine"}}}`))
	}))
	defer server.Close()
	_, err := New("http://proxy:password@"+server.Listener.Addr().String(), "separate-api-key", nil, WithRequestInterval(0)).Identity(t.Context())
	require.NoError(t, err)
}
