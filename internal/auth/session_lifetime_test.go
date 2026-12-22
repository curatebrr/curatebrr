// SPDX-License-Identifier: GPL-2.0-or-later

package auth_test

import (
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"errors"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"github.com/alexedwards/scs/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/store/storetest"
)

const (
	thirtyDays = 30 * 24 * time.Hour
	oneDay     = 24 * time.Hour
)

// storedSession reads the row scs keeps for cookie; found is false once the row is gone.
func storedSession(t *testing.T, path string, cookie *http.Cookie) (expires, deadline time.Time, found bool) {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	require.NoError(t, err)
	defer func() { require.NoError(t, db.Close()) }()
	var data []byte
	var unix int64
	err = db.QueryRowContext(t.Context(), "SELECT data, expires_at FROM sessions WHERE token = ?", storedToken(cookie)).Scan(&data, &unix)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, time.Time{}, false
	}
	require.NoError(t, err)
	deadline, _, err = scs.GobCodec{}.Decode(data)
	require.NoError(t, err)
	return time.Unix(unix, 0), deadline, true
}

// moveDeadline rewrites a stored session as if it had been issued with deadline, the way
// elapsed time or a pre-change one-day sign-in would leave it.
func moveDeadline(t *testing.T, path string, cookie *http.Cookie, deadline time.Time) {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	require.NoError(t, err)
	defer func() { require.NoError(t, db.Close()) }()
	var data []byte
	require.NoError(t, db.QueryRowContext(t.Context(), "SELECT data FROM sessions WHERE token = ?", storedToken(cookie)).Scan(&data))
	_, values, err := scs.GobCodec{}.Decode(data)
	require.NoError(t, err)
	data, err = scs.GobCodec{}.Encode(deadline.UTC(), values)
	require.NoError(t, err)
	_, err = db.ExecContext(t.Context(), "UPDATE sessions SET data = ?, expires_at = ? WHERE token = ?", data, deadline.Unix(), storedToken(cookie))
	require.NoError(t, err)
}

func storedToken(cookie *http.Cookie) string {
	hash := sha256.Sum256([]byte(cookie.Value))
	return base64.RawURLEncoding.EncodeToString(hash[:])
}

func plexHarness(t *testing.T) (*accountsHarness, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "plex.db")
	db, err := storetest.Open(t.Context(), path)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	return accountsWithDB(t, db), path
}

func TestEverySignInLastsThirtyDays(t *testing.T) {
	for _, tc := range []struct {
		name   string
		signIn func(t *testing.T) (path string, cookie *http.Cookie, at time.Time)
	}{
		{"setup owner", func(t *testing.T) (string, *http.Cookie, time.Time) {
			h := newProfileHarness(t, newProfileUpstream(t))
			return h.dbPath, h.owner, h.clock.Now()
		}},
		{"password owner", func(t *testing.T) (string, *http.Cookie, time.Time) {
			h := newProfileHarness(t, newProfileUpstream(t))
			w := request(t, h.router, http.MethodPost, "/auth/sign-in", credentials, nil, "")
			require.Equal(t, http.StatusOK, w.Code)
			return h.dbPath, cookieOf(w, nil), h.clock.Now()
		}},
		{"password requester", func(t *testing.T) (string, *http.Cookie, time.Time) {
			h := newProfileHarness(t, newProfileUpstream(t))
			return h.dbPath, h.guest(t), h.clock.Now()
		}},
		{"linked Plex", func(t *testing.T) (string, *http.Cookie, time.Time) {
			h, path := plexHarness(t)
			require.Equal(t, http.StatusOK, h.link(t, "plex").Code)
			w := h.signIn(t, "plex")
			require.Equal(t, http.StatusOK, w.Code)
			return path, cookieOf(w, nil), h.clock.Now()
		}},
		{"linked Emby profile", func(t *testing.T) (string, *http.Cookie, time.Time) {
			h := newProfileHarness(t, newProfileUpstream(t))
			home := h.enable(t, "emby", homeBase, "Home")
			require.Equal(t, http.StatusNoContent, h.emby(t, embyLink, home.ID, h.owner).Code)
			w := h.emby(t, embyLogin, home.ID, nil)
			require.Equal(t, http.StatusOK, w.Code)
			return h.dbPath, cookieOf(w, nil), h.clock.Now()
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path, cookie, at := tc.signIn(t)
			require.NotNil(t, cookie)
			want := at.Add(thirtyDays)
			assert.WithinDuration(t, want, cookie.Expires, time.Second)
			assert.InDelta(t, thirtyDays.Seconds(), cookie.MaxAge, 10)
			expires, deadline, found := storedSession(t, path, cookie)
			require.True(t, found)
			assert.Equal(t, want.Unix(), expires.Unix(), "the store holds the sign-in deadline")
			assert.Equal(t, want.Unix(), deadline.Unix())
		})
	}
}

func TestSessionsEndAtTheirOwnDeadline(t *testing.T) {
	for _, tc := range []struct {
		name     string
		lifetime time.Duration
		age      time.Duration
		want     int
	}{
		{"thirty-day session two days in", thirtyDays, 2 * oneDay, http.StatusOK},
		{"thirty-day session one second past", thirtyDays, thirtyDays + time.Second, http.StatusUnauthorized},
		{"pre-change one-day session", oneDay, time.Hour, http.StatusOK},
		{"pre-change one-day session one second past", oneDay, oneDay + time.Second, http.StatusUnauthorized},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newProfileHarness(t, newProfileUpstream(t))
			deadline := time.Now().Add(tc.lifetime - tc.age).Truncate(time.Second)
			moveDeadline(t, h.dbPath, h.owner, deadline)
			w := request(t, h.router, http.MethodGet, "/api/auth/me", "", h.owner, "")
			require.Equal(t, tc.want, w.Code)
			if tc.want == http.StatusUnauthorized {
				assert.JSONEq(t, `{"setupRequired":false,"authenticated":false}`, request(t, h.router, http.MethodGet, "/auth/status", "", h.owner, "").Body.String())
				return
			}
			assert.Empty(t, w.Result().Cookies(), "use never extends a session")
			expires, stored, found := storedSession(t, h.dbPath, h.owner)
			require.True(t, found)
			assert.Equal(t, deadline.Unix(), expires.Unix())
			assert.Equal(t, deadline.Unix(), stored.Unix())
		})
	}
}

func TestPendingApprovalSessionsLastOneDay(t *testing.T) {
	for _, tc := range []struct {
		name  string
		start func(t *testing.T) (path string, cookie *http.Cookie)
	}{
		{"Plex sign-in", func(t *testing.T) (string, *http.Cookie) {
			h, path := plexHarness(t)
			w := request(t, h.router, http.MethodPost, "/auth/sign-in/plex", "", nil, "")
			require.Equal(t, http.StatusCreated, w.Code)
			return path, cookieOf(w, nil)
		}},
		{"Jellyfin Quick Connect sign-in", func(t *testing.T) (string, *http.Cookie) {
			h := newProfileHarness(t, &quickServer{t: t})
			p := h.enable(t, "jellyfin", "https://home.test", "Home")
			cookie, _ := h.startQuick(t, quickLogin, p, nil)
			return h.dbPath, cookie
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path, cookie := tc.start(t)
			require.NotNil(t, cookie)
			want := time.Now().Add(oneDay)
			assert.WithinDuration(t, want, cookie.Expires, 5*time.Second)
			expires, _, found := storedSession(t, path, cookie)
			require.True(t, found)
			assert.WithinDuration(t, want, expires, 5*time.Second)
		})
	}
}

func TestSignOutEndsThirtyDaySession(t *testing.T) {
	for _, tc := range []struct {
		name, signOut string
		cookie        func(*testing.T, *profileHarness) *http.Cookie
	}{
		{"owner", "/api/auth/sign-out", func(_ *testing.T, h *profileHarness) *http.Cookie { return h.owner }},
		{"requester", "/api/household/sign-out", func(t *testing.T, h *profileHarness) *http.Cookie { return h.guest(t) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newProfileHarness(t, newProfileUpstream(t))
			cookie := tc.cookie(t, h)
			w := request(t, h.router, http.MethodPost, tc.signOut, "", cookie, "")
			require.Equal(t, http.StatusNoContent, w.Code)
			cleared := cookieOf(w, nil)
			require.NotNil(t, cleared)
			assert.Empty(t, cleared.Value)
			assert.Negative(t, cleared.MaxAge, "the browser drops the cookie")
			_, _, found := storedSession(t, h.dbPath, cookie)
			assert.False(t, found, "sign-out deletes the stored session")
			assert.Equal(t, http.StatusUnauthorized, request(t, h.router, http.MethodPost, tc.signOut, "", cookie, "").Code)
		})
	}
}
