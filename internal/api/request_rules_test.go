// SPDX-License-Identifier: GPL-2.0-or-later

package api_test

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/store"
)

func TestRulesRequireReselectionAfterReplacement(t *testing.T) {
	f := newMovieAPI(t, nil)
	const path = "/api/requests/rules"
	rule := map[string]any{"name": "Korean films", "connectionId": f.connection.ID, "kind": "movie", "originalLanguage": "KO"}
	input := []map[string]any{rule}
	w := f.call("PUT", path, input, true)
	require.Equal(t, 200, w.Code, w.Body.String())
	var rules []store.RequestRule
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &rules))
	require.Equal(t, "ko", rules[0].OriginalLanguage)
	require.Zero(t, rules[0].ArrGeneration)
	f.connection.URL = "http://replacement.invalid"
	_, err := f.db.UpdateConnection(t.Context(), f.connection, nil)
	require.NoError(t, err)
	w = f.call("GET", path, nil, true)
	require.Contains(t, w.Body.String(), `"destinationChanged":true`)
	require.Equal(t, 409, f.call("PUT", path, rules, true).Code)
	require.Equal(t, 200, f.call("PUT", path, input, true).Code)
	require.NoError(t, f.db.DeleteConnection(t.Context(), f.connection.ID))
	w = f.call("GET", path, nil, true)
	require.Contains(t, w.Body.String(), `"destinationChanged":true`)
	require.Equal(t, 400, f.call("PUT", path, input, true).Code)
}

func TestRuleRequiresKnownTMDBLanguage(t *testing.T) {
	f := newMovieAPI(t, nil)
	for _, language := range []string{"xx", "zz", "Korean"} {
		input := []store.RequestRule{{Kind: "movie", Name: "Movies", ConnectionID: f.connection.ID, OriginalLanguage: language}}
		require.Equal(t, 400, f.call("PUT", "/api/requests/rules", input, true).Code, language)
	}
}

func TestStaleRuleDraftCannotUndoAnotherSave(t *testing.T) {
	f := newMovieAPI(t, nil)
	const path = "/api/requests/rules"
	first := f.call("GET", path, nil, true)
	require.NotEmpty(t, first.Header().Get("Request-Rules-Revision"))
	rules := []store.RequestRule{{Name: "Films", Kind: "movie", ConnectionID: f.connection.ID}}
	require.Equal(t, 200, f.call("PUT", path, rules, true).Code)
	req := httptest.NewRequestWithContext(t.Context(), "PUT", path, strings.NewReader("[]"))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-API-Key", f.apiKey)
	req.Header.Set("Request-Rules-Revision", first.Header().Get("Request-Rules-Revision"))
	w := httptest.NewRecorder()
	f.router.ServeHTTP(w, req)
	require.Equal(t, 412, w.Code, w.Body.String())
	require.Contains(t, f.call("GET", path, nil, true).Body.String(), "Films")
}
