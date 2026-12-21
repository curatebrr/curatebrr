// SPDX-License-Identifier: GPL-2.0-or-later

package mediasession

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/curatebrr/curatebrr/internal/store"
)

func TestScopedSession(t *testing.T) {
	ctx := t.Context()
	server, profile := strings.Repeat("a", 32), strings.Repeat("b", 32)
	folder := store.Library{ID: "shows"}
	reader := Reader{Server: server, Profile: profile, ValidItem: func(id string) bool { return id == "1" || id == "2" },
		Library: func(context.Context, string) (store.Library, error) { return folder, nil },
		Read: func(_ context.Context, id string, target any) error {
			item := target.(*Item)
			*item = Item{ServerID: server, ID: id, Type: "Episode", SeriesID: "2", ProviderIDs: map[string]string{"Tvdb": "123"}}
			if id == "2" {
				item.Type = "Series"
				item.ProviderIDs["Tvdb"] = "456"
			}
			return nil
		}}
	row := Session{UserID: strings.ToUpper(profile), DeviceID: "A", ServerID: server, NowPlayingItem: &Item{ID: "1", ServerID: server}}
	snap, err := reader.Snapshot(ctx, []Session{row})
	require.NoError(t, err)
	require.Equal(t, profile, snap.Profile)
	require.Equal(t, "456", snap.Sessions[0].NowPlayingItem.ProviderIDs["Tvdb"], "use the series ID, never the episode ID")
	for _, test := range []struct {
		name   string
		change func(*Reader, *Session)
	}{
		{"foreign server", func(_ *Reader, s *Session) { s.ServerID = profile }},
		{"foreign item", func(_ *Reader, s *Session) { s.NowPlayingItem = &Item{ID: "1", ServerID: profile} }},
		{"missing server", func(r *Reader, _ *Session) { r.Server = "" }},
		{"bad profile", func(r *Reader, _ *Session) { r.Profile = "invalid" }},
		{"bad item", func(_ *Reader, s *Session) { s.NowPlayingItem = &Item{ID: "../Me"} }},
	} {
		t.Run(test.name, func(t *testing.T) {
			r, session := reader, row
			test.change(&r, &session)
			_, err := r.Snapshot(t.Context(), []Session{session})
			require.ErrorIs(t, err, errIdentity)
		})
	}
	t.Run("unselected item only breaks continuity", func(t *testing.T) {
		r := reader
		r.Library = func(context.Context, string) (store.Library, error) { return store.Library{}, nil }
		r.Read = func(context.Context, string, any) error { t.Fatal("unselected metadata read"); return nil }
		session := row
		session.UserName = "Pat"
		session.PlayState.PositionTicks = new(int64(500))
		got, err := r.Snapshot(t.Context(), []Session{session})
		require.NoError(t, err)
		require.Equal(t, []Session{{DeviceID: "A", ExcludedItemID: "1"}}, got.Sessions)
	})
	t.Run("two unavailable titles", func(t *testing.T) {
		r := reader
		var attempts []string
		r.Library = func(_ context.Context, id string) (store.Library, error) {
			attempts = append(attempts, id)
			return store.Library{}, ErrItemLookup
		}
		other := row
		other.DeviceID = "B"
		other.NowPlayingItem = &Item{ID: "2", ServerID: server}
		for _, rows := range [][]Session{{row, other}, {other, row}} {
			attempts = nil
			got, err := r.Snapshot(t.Context(), rows)
			require.ErrorIs(t, err, ErrItemLookup)
			require.Equal(t, []string{"1"}, attempts)
			require.Equal(t, []Session{{DeviceID: "B", ExcludedItemID: "2"}}, got.Sessions)
		}
	})
	ancestor := Ancestor{Type: "CollectionFolder", ID: "shows", ServerID: server}
	key := func(a Ancestor) string { return a.ID }
	allowed := map[string]store.Library{folder.ID: folder}
	_, err = Selected([]Ancestor{ancestor, ancestor}, server, allowed, key)
	require.ErrorIs(t, err, errIdentity)
	_, err = Selected([]Ancestor{ancestor}, profile, allowed, key)
	require.ErrorIs(t, err, errIdentity)
}
