// SPDX-License-Identifier: GPL-2.0-or-later

package emby_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/emby"
	"github.com/curatebrr/curatebrr/internal/store"
)

const (
	base       = "https://server.invalid/prefix/emby/"
	profileID  = "23fc78bfe10d4db5b62f437714d24424"
	serverID   = "f7ba1ca78a1941dda01edce32d3130d9"
	folder     = "617cc66fe67a42f090c8590bcee405b2"
	credential = profileID + ":private-token"
	info       = `{"Id":"` + serverID + `","Version":"4.10.3.0"}`
	policy     = `{"IsAdministrator":false,"EnableAllFolders":false,"EnabledFolders":["` + folder + `"]}`
	profile    = `{"Id":"` + profileID + `","ServerId":"` + serverID + `","Policy":` + policy + `}`
	views      = `{"Items":[{"Id":"3","Guid":"` + folder + `","ServerId":"` + serverID + `","Name":"CuratebrrLab","Type":"CollectionFolder","CollectionType":"homevideos","Path":"/private"},
		{"Id":"4","Guid":"3bb3d6196eeb4091978e2cfbed005292","ServerId":"` + serverID + `","Name":"Other","Type":"CollectionFolder"},
		{"Type":"UserView"}]}`
	path     = "/config/lab/Target/Isolated.mp4"
	video    = `{"Id":"13","ServerId":"` + serverID + `","Path":"` + path + `","MediaSources":[{"Path":"` + path + `","Size":3826}]}`
	userPath = "Users/" + profileID
)

type transport func(*http.Request) (*http.Response, error)

func (f transport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func newClient(t *testing.T, send transport) *emby.Client {
	t.Helper()
	client, err := emby.New(store.Connection{URL: base}, credential, time.Second, send)
	require.NoError(t, err)
	return client
}

type exchange struct{ endpoint, body string }

func script(t *testing.T, steps ...exchange) *emby.Client {
	t.Helper()
	t.Cleanup(func() { require.Empty(t, steps) })
	return newClient(t, func(r *http.Request) (*http.Response, error) {
		require.NotEmpty(t, steps)
		step := steps[0]
		steps = steps[1:]
		require.Equal(t, http.MethodGet, r.Method)
		require.Equal(t, base+step.endpoint, r.URL.String())
		require.Equal(t, "private-token", r.Header.Get("X-Emby-Token"))
		require.Empty(t, r.Header.Get("Authorization"))
		require.Nil(t, r.Body)
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(step.body))}, nil
	})
}

func TestRestrictedDiscovery(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		want       []store.Library
	}{
		{"only permitted GUID", views, []store.Library{{ID: "3", Name: "CuratebrrLab", Type: "homevideos", Paths: []string{}}}},
		{"empty list", `{"Items":[]}`, []store.Library{}},
		{"missing list", `{}`, nil},
		{"wrong server", strings.Replace(views, serverID, profileID, 1), nil},
		{"missing GUID", strings.Replace(views, folder, "", 1), nil},
		{"invalid ID", strings.Replace(views, `"3"`, `"abc"`, 1), nil},
		{"missing name", strings.Replace(views, "CuratebrrLab", "", 1), nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := script(t, exchange{"System/Info", info}, exchange{userPath, profile}, exchange{userPath + "/Views", tc.body})
			got, err := client.Libraries(t.Context())
			if tc.want == nil {
				require.ErrorIs(t, err, emby.ErrResponse)
			} else {
				require.NoError(t, err)
			}
			for i, library := range got {
				id, scope, _ := strings.Cut(library.ID, ":")
				require.NotEmpty(t, scope)
				got[i].ID = id
			}
			require.Equal(t, tc.want, got)
		})
	}
}

func TestIdentityRequiresRestrictedProfileOnThisServer(t *testing.T) {
	for _, tc := range []struct {
		name, identity, user string
		want                 error
	}{
		{"invalid installation", strings.Replace(info, serverID, "malformed", 1), "", emby.ErrResponse},
		{"missing version", strings.Replace(info, "4.10.3.0", "", 1), "", emby.ErrResponse},
		{"other profile", info, strings.Replace(profile, profileID, serverID, 1), emby.ErrResponse},
		{"other server", info, strings.Replace(profile, serverID, profileID, 1), emby.ErrResponse},
		{"no policy", info, strings.Replace(profile, policy, "null", 1), emby.ErrPolicy},
		{"missing admin flag", info, strings.Replace(profile, `"IsAdministrator":false,`, "", 1), emby.ErrPolicy},
		{"missing access flag", info, strings.Replace(profile, `"EnableAllFolders":false,`, "", 1), emby.ErrPolicy},
		{"administrator", info, strings.Replace(profile, "false", "true", 1), emby.ErrPolicy},
		{"unrestricted", info, strings.Replace(profile, `"EnableAllFolders":false`, `"EnableAllFolders":true`, 1), emby.ErrPolicy},
		{"missing folders", info, strings.Replace(profile, `["`+folder+`"]`, "null", 1), emby.ErrPolicy},
		{"folder ID instead of GUID", info, strings.Replace(profile, folder, "3", 1), emby.ErrPolicy},
	} {
		t.Run(tc.name, func(t *testing.T) {
			steps := []exchange{{"System/Info", tc.identity}}
			if tc.user != "" {
				steps = append(steps, exchange{userPath, tc.user})
			}
			got, err := script(t, steps...).Libraries(t.Context())
			require.ErrorIs(t, err, tc.want)
			require.Nil(t, got)
		})
	}
}

func TestOneKnownItem(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		want       []emby.File
	}{
		{"reported size", video, []emby.File{{Path: path, Size: new(int64(3826))}}},
		{"unknown size", strings.Replace(video, `,"Size":3826`, "", 1), []emby.File{{Path: path}}},
		{"other server", strings.Replace(video, serverID, profileID, 1), nil},
		{"other item", strings.Replace(video, `"13"`, `"14"`, 1), nil},
		{"mismatched path", strings.Replace(video, path, "/other", 1), nil},
		{"negative size", strings.Replace(video, "3826", "-1", 1), nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := script(t, exchange{"System/Info", info}, exchange{userPath, profile}, exchange{userPath + "/Items/13", tc.body})
			got, err := client.Item(t.Context(), "13")
			if tc.want == nil {
				require.ErrorIs(t, err, emby.ErrResponse)
			} else {
				require.NoError(t, err)
			}
			require.Equal(t, tc.want, got)
		})
	}
	for _, id := range []string{"", "../Views", "13?Recursive=true", folder, "-1"} {
		_, err := script(t).Item(t.Context(), id)
		require.Error(t, err)
	}
}

func TestRejectsInvalidCredentialsAndPrivateURLs(t *testing.T) {
	for _, tc := range []struct{ url, secret string }{
		{base, "private-token"},
		{base, "../System/Info:private-token"},
		{base, profileID + ":"},
		{base, credential + "\r\nAuthorization: test"},
		{base, credential + ":private-token"},
		{base + "?api_key=private-token", credential},
		{"https://user:private-token@server.invalid/emby", credential},
		{base + "#private-token", credential},
	} {
		_, err := emby.New(store.Connection{URL: tc.url}, tc.secret, time.Second, nil)
		require.Error(t, err)
		require.NotContains(t, err.Error(), "private-token")
		require.NotContains(t, err.Error(), profileID)
	}
}

func TestRejectedRequestsDiscloseOnlyStatus(t *testing.T) {
	for _, status := range []int{http.StatusFound, http.StatusUnauthorized, http.StatusForbidden, http.StatusServiceUnavailable} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			calls := 0
			client := newClient(t, func(*http.Request) (*http.Response, error) {
				calls++
				return &http.Response{StatusCode: status, Header: http.Header{"Location": {"https://elsewhere.invalid/private-token"}}, Body: io.NopCloser(strings.NewReader("private-token"))}, nil
			})
			_, err := client.Identity(t.Context())
			var failure *emby.Error
			require.ErrorAs(t, err, &failure)
			require.Equal(t, status, failure.StatusCode)
			require.NotContains(t, err.Error(), "private-token")
			require.NotContains(t, err.Error(), "server.invalid")
			require.Equal(t, 1, calls)
		})
	}
}

func TestTransportFailureAndCancellation(t *testing.T) {
	client := newClient(t, func(*http.Request) (*http.Response, error) {
		return nil, errors.New("private-token")
	})
	_, err := client.Identity(t.Context())
	require.ErrorIs(t, err, emby.ErrUnreachable)
	require.NotContains(t, err.Error(), "private-token")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err = client.Identity(ctx)
	require.ErrorIs(t, err, context.Canceled)
}
