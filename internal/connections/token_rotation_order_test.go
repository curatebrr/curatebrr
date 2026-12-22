// SPDX-License-Identifier: GPL-2.0-or-later

package connections_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/connections"
	"github.com/curatebrr/curatebrr/internal/store"
	"github.com/curatebrr/curatebrr/internal/store/storetest"
)

type libraryOrderRemote struct {
	pinRemote
	listed []store.Library
}

func (r *libraryOrderRemote) Libraries(context.Context, store.Connection, string) ([]store.Library, error) {
	return append([]store.Library(nil), r.listed...), nil
}

// A token-only edit through the real save handler. The media server lists its
// libraries in its own order; the store reads the saved ones ORDER BY id.
func TestTokenOnlyEditThroughHandler(t *testing.T) {
	for name, listed := range map[string][]store.Library{
		"listing already in id order": {{ID: "10", Name: "Movies", Paths: []string{"/server/library/Movies"}}, {ID: "2", Name: "TV", Paths: []string{"/server/library/TV"}}},
		"listing in server order":     {{ID: "2", Name: "TV", Paths: []string{"/server/library/TV"}}, {ID: "10", Name: "Movies", Paths: []string{"/server/library/Movies"}}},
	} {
		for _, selected := range []string{`["10","2"]`, `["2","10"]`} {
			t.Run(name+"/selected "+selected, func(t *testing.T) {
				db, err := storetest.Open(t.Context(), filepath.Join(t.TempDir(), "connections.db"))
				require.NoError(t, err)
				t.Cleanup(func() { require.NoError(t, db.Close()) })
				router := connections.New(db, &libraryOrderRemote{listed: listed}, zerolog.Nop()).Routes()
				send := func(method, target, credential string) *httptest.ResponseRecorder {
					body := []byte(`{"kind":"silo","name":"Silo","url":"http://silo.invalid","credential":"` + credential + `","selectedLibraries":` + selected + `}`)
					r := httptest.NewRequestWithContext(t.Context(), method, target, bytes.NewReader(body))
					r.Header.Set("Content-Type", "application/json")
					w := httptest.NewRecorder()
					router.ServeHTTP(w, r)
					return w
				}
				created := send(http.MethodPost, "/", "old-token")
				require.Equal(t, http.StatusCreated, created.Code, created.Body.String())
				var saved struct {
					ID string `json:"id"`
				}
				require.NoError(t, json.Unmarshal(created.Body.Bytes(), &saved))
				before, err := db.Connection(t.Context(), saved.ID)
				require.NoError(t, err)
				edited := send(http.MethodPut, "/"+saved.ID, "new-token")
				require.Equal(t, http.StatusOK, edited.Code, edited.Body.String())
				after, err := db.Connection(t.Context(), saved.ID)
				require.NoError(t, err)
				require.NotEqual(t, before.CredentialRevision, after.CredentialRevision, "the credential fence rotates")
				require.Equal(t, before.Revision, after.Revision, "a token-only edit keeps the evidence revision")
			})
		}
	}
}
