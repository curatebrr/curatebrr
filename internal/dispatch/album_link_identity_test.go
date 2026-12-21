// SPDX-License-Identifier: GPL-2.0-or-later

package dispatch_test

import (
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/requests"
	"github.com/curatebrr/curatebrr/internal/store"
)

func TestReconfirmedAlbumLinkUsesTheConfirmingArtist(t *testing.T) {
	f := newReachabilityFixture(t, &confirmationCatalog{groups: []string{importedGroup}})
	artist := "Artist"
	var queries []string
	catalog := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/identity":
			_, _ = w.Write([]byte(`{"MediaContainer":{"machineIdentifier":"music-server"}}`))
		case "/library/sections/music/all":
			queries = append(queries, r.URL.RawQuery)
			if r.URL.Query().Get("artist.title") != "="+artist {
				_, _ = w.Write([]byte(`{"MediaContainer":{"size":0,"Metadata":[]}}`))
				return
			}
			body, err := json.Marshal(map[string]any{"MediaContainer": map[string]any{"size": 1, "Metadata": []any{map[string]any{"ratingKey": "album", "type": "album", "title": "Retitled", "parentTitle": artist, "guid": "mbid://" + importedGroup}}}})
			if !assert.NoError(t, err) {
				return
			}
			_, _ = w.Write(body)
		case "/library/metadata/album/children":
			_, _ = w.Write([]byte(`{"MediaContainer":{"size":2,"Metadata":[{"ratingKey":"t1","type":"track","index":1},{"ratingKey":"t2","type":"track","index":2}]}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(catalog.Close)
	f.server.URL = catalog.URL
	var err error
	f.server, err = f.db.UpdateConnection(t.Context(), f.server, nil)
	require.NoError(t, err)
	link := func() *httptest.ResponseRecorder {
		query := url.Values{"connectionId": {f.server.ID}, "lidarrId": {f.source.ID}, "identity": {importedGroup}}
		w := httptest.NewRecorder()
		requests.New(f.db, zerolog.Nop(), nil).OpenActivity(w, httptest.NewRequestWithContext(t.Context(), "GET", "/api/activity/open?"+query.Encode(), nil))
		return w
	}
	for i := range 2 {
		if i == 1 {
			artist = "Renamed Artist"
		}
		at := f.at.Add(time.Duration(i) * 3 * time.Hour)
		payload, err := json.Marshal(map[string]any{"album": map[string]string{"mbId": importedGroup, "title": "Album"}, "artist": map[string]string{"name": artist}})
		require.NoError(t, err)
		require.NoError(t, f.db.SaveLidarrWebhook(t.Context(), f.source, store.ArrEvent{Type: "Download", Date: at, Payload: payload}, []string{"/Music/Artist"}))
		require.NoError(t, f.db.RecordAlbumRefreshSent(t.Context(), f.server, "/Music/Artist", at, at))
		next, err := f.service.CheckAlbums(t.Context(), at)
		require.NoError(t, err)
		_, err = f.service.CheckAlbums(t.Context(), next)
		require.NoError(t, err)
		rows, err := f.db.AlbumConfirmations(t.Context(), time.Time{})
		require.NoError(t, err)
		require.Len(t, rows, 1)
		w := link()
		require.Equal(t, http.StatusFound, w.Code, "a newly confirmed album's link must resolve using the confirming artist")
		require.Contains(t, queries[len(queries)-1], "artist.title=="+url.QueryEscape(artist))
	}
}
