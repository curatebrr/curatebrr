// SPDX-License-Identifier: GPL-2.0-or-later

package api_test

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
)

func TestMusicRoutingChoices(t *testing.T) {
	for field, id := range map[string]string{"artistMbid": musicArtistID, "releaseGroupId": musicReleaseID} {
		for _, order := range [][]string{{"Portable", "Archive"}, {"Archive", "Portable"}} {
			t.Run(field+"/"+order[0], func(t *testing.T) {
				active := ""
				servers := map[string]*musicRemote{}
				f := newMovieAPI(t, requestTransport(func(r *http.Request) (*http.Response, error) {
					require.Equal(t, active+".invalid", r.URL.Host)
					r.URL.Host = "lidarr.invalid"
					return servers[active].RoundTrip(r)
				}))
				rules := make([]map[string]any, 0, 2)
				names := []string{"Portable", "Archive"}
				for i, label := range names {
					servers[label] = &musicRemote{t: t, releaseType: "Album", albumMissing: true, scanBeforeResponse: true}
					c, err := f.db.CreateConnection(t.Context(), store.Connection{Uses: &groups.Uses{Requests: true}, Kind: "lidarr", Name: label, URL: "http://" + label + ".invalid/base"}, "music-secret")
					require.NoError(t, err)
					rules = append(rules, map[string]any{"name": label + " albums", "choice": label, "kind": "music", "connectionId": c.ID, "qualityProfileId": 4, "rootFolderPath": []string{"/music", "/other"}[i]})
				}
				saved := f.call("PUT", "/api/requests/rules", rules, true)
				require.Equal(t, 200, saved.Code, saved.Body.String())
				for _, label := range order {
					active = label
					target := rules[0]
					if label == names[1] {
						target = rules[1]
					}
					input := map[string]any{"connectionId": rules[0]["connectionId"], field: id, "choice": label}
					route := f.previewRoute(input)
					require.Equal(t, target["connectionId"], route.ConnectionID)
					require.Equal(t, target["rootFolderPath"], route.RootFolderPath)
					require.NotEmpty(t, route.RouteToken)
					require.Empty(t, servers[label].artistAdds)
					input["routeToken"] = route.RouteToken
					for range 2 {
						result := f.call("POST", "/api/requests", input, true)
						require.Contains(t, []int{200, 201, 202}, result.Code, result.Body.String())
					}
					remote := servers[label]
					if field == "releaseGroupId" {
						require.Len(t, remote.albumAdds, 1)
						require.Empty(t, remote.artistAdds)
					} else {
						require.Len(t, remote.artistAdds, 1)
					}
					require.Equal(t, target["rootFolderPath"], remote.artist["rootFolderPath"])
				}
			})
		}
	}
}

func TestMusicRoutingRechecksSelectedChoice(t *testing.T) {
	remote := &musicRemote{t: t}
	f, c := newMusicAPI(t, remote)
	rule := store.RequestRule{Kind: "music", Choice: "Archive", Name: "Records", ConnectionID: c.ID}
	f.setRoutes(rule)
	input := map[string]any{"connectionId": c.ID, "choice": rule.Choice, "artistMbid": musicArtistID}
	first := f.previewRoute(input)
	require.NotEmpty(t, first.RouteToken)
	input["routeToken"] = first.RouteToken
	rule.RootFolderPath = "/other"
	f.setRoutes(rule)
	require.Equal(t, 409, f.call("POST", "/api/requests", input, true).Code)
	rule.QualityProfileID = 99
	f.setRoutes(rule)
	broken := f.previewRoute(input)
	require.Contains(t, broken.Problem, "profile")
	require.Empty(t, broken.RouteToken)
	require.Empty(t, remote.artistAdds)
	require.JSONEq(t, "[]", f.call("GET", "/api/requests", nil, true).Body.String())
	remote.artist = musicArtist(false)
	managed := f.previewRoute(input)
	require.True(t, managed.Managed)
	require.Empty(t, managed.Problem)
	require.NotEmpty(t, managed.RouteToken)
	input["routeToken"] = managed.RouteToken
	response := f.call("POST", "/api/requests", input, true)
	require.Equal(t, 200, response.Code, response.Body.String())
	require.Empty(t, remote.artistAdds)
}
