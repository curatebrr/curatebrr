// SPDX-License-Identifier: GPL-2.0-or-later

package dispatch_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/store"
)

type editBeforeHeldCompletion struct {
	*store.Store
	edit func()
}

func (s editBeforeHeldCompletion) CompleteHeldRefresh(ctx context.Context, c store.Connection, h store.HeldRefresh) error {
	s.edit()
	return s.Store.CompleteHeldRefresh(ctx, c, h)
}

func TestHeldCompletionRejectsConnectionEdit(t *testing.T) {
	for _, editKind := range []string{"credential", "endpoint"} {
		for _, duringHTTP := range []bool{false, true} {
			phase := "before completion"
			if duringHTTP {
				phase = "during HTTP"
			}
			t.Run(editKind+"/"+phase, func(t *testing.T) {
				db, _ := runnerStore(t)
				all, err := db.Connections(t.Context())
				require.NoError(t, err)
				var server store.Connection
				for _, c := range all {
					if c.Kind == "silo" {
						server = c
					}
				}
				folder := "/TV/Show/Season 01"
				now := time.Now()
				require.NoError(t, db.HoldRefresh(t.Context(), server, folder, now.Add(-time.Hour)))
				edited := false
				edit := func() {
					require.False(t, edited)
					edited = true
					var credential *string
					if editKind == "credential" {
						credential = new("rotated")
					} else {
						server.URL = "http://replacement.invalid"
					}
					_, err := db.UpdateConnection(t.Context(), server, credential)
					require.NoError(t, err)
				}
				wrapped := editBeforeHeldCompletion{Store: db, edit: edit}
				calls := 0
				service := newDispatcher(t, wrapped, time.Second, zerolog.Nop(), dispatchTransport(func(*http.Request) (*http.Response, error) {
					calls++
					if duringHTTP {
						edit()
					}
					return &http.Response{StatusCode: http.StatusUnauthorized, Body: http.NoBody}, nil
				}))
				err = service.Dispatch(t.Context(), now)
				require.Equal(t, 1, calls)
				require.True(t, edited)
				held, readErr := db.HeldRefresh(t.Context(), server.ID, folder)
				require.NoError(t, readErr)
				require.NotNil(t, held, "an old-connection rejection cannot consume held work")
				require.ErrorIs(t, err, store.ErrConnectionChanged)
			})
		}
	}
}
