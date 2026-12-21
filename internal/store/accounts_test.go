// SPDX-License-Identifier: GPL-2.0-or-later

package store

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func linkUser(t *testing.T, s *Store, id, username string) User {
	t.Helper()
	_, err := s.db.ExecContext(t.Context(), `INSERT INTO users(id, username, password_hash, role, created_at) VALUES(?, ?, 'hash', 'owner', '2026-01-01')`, id, username)
	require.NoError(t, err)
	return User{ID: id, Username: username}
}

var (
	plexLink = LinkedAccount{Kind: "plex", AccountID: "9001", Name: "Soren", Viewers: []LinkedViewer{
		{ServerID: "plex-1", ServerName: "Home", NativeID: "soren", Name: "Soren"},
		{ServerID: "plex-2", ServerName: "Cabin", NativeID: "1", Name: "Soren"},
	}}
	siloLink = LinkedAccount{Kind: "silo", ServerID: "silo-1", AccountID: "acct-7", Name: "soren", Viewers: []LinkedViewer{
		{ServerID: "silo-1", ServerName: "Silo", NativeID: "lu", Name: "Lu"},
	}}
)

func TestLinkingFormsThePersonAndLeavesPlaysUntouched(t *testing.T) {
	s := statsStore(t, "silo", "plex")
	owner := linkUser(t, s, "u1", "soren")
	before := playRows(t, s)

	require.NoError(t, s.LinkAccount(t.Context(), owner, plexLink))
	require.NoError(t, s.LinkAccount(t.Context(), owner, siloLink))
	assert.Equal(t, before, playRows(t, s), "linking changes no play")

	people, err := s.People(t.Context())
	require.NoError(t, err)
	require.Len(t, people, 1)
	assert.True(t, people[0].Linked)
	assert.Equal(t, "soren", people[0].Name, "the person takes the username")
	assert.ElementsMatch(t, []int64{2, 3}, []int64{people[0].Viewers[0].ID, people[0].Viewers[1].ID})

	linked, err := s.LinkedPeople(t.Context())
	require.NoError(t, err)
	require.Len(t, linked, 1)
	require.Len(t, linked[0].Accounts, 2)
	plex := linked[0].Accounts[0]
	assert.Equal(t, "plex", plex.Kind)
	require.Len(t, plex.Viewers, 2)
	assert.Equal(t, "Cabin", plex.Viewers[0].ServerName)
	assert.Nil(t, plex.Viewers[0].ViewerID, "no play recorded on Cabin yet")
	assert.Equal(t, int64(2), *plex.Viewers[1].ViewerID)

	user, err := s.UserByLinkedAccount(t.Context(), "silo", "silo-1", "acct-7")
	require.NoError(t, err)
	assert.Equal(t, owner.ID, user.ID)
	_, err = s.UserByLinkedAccount(t.Context(), "silo", "silo-1", "someone-else")
	require.ErrorIs(t, err, ErrUserNotFound)
}

func TestLinkedViewerJoinsWhenItFirstAppears(t *testing.T) {
	db, c := siloSyncStore(t)
	owner := linkUser(t, db, "u1", "soren")
	require.NoError(t, db.LinkAccount(t.Context(), owner, LinkedAccount{Kind: "silo", ServerID: "s", AccountID: "u", Name: "soren", Viewers: []LinkedViewer{{ServerID: "s", ServerName: "Silo", NativeID: "u/p", Name: "Viewer"}}}))
	require.NoError(t, db.SaveWatchPage(t.Context(), c, "s", []ViewerPlay{siloViewerPlay("first", 1)}, nil, false))

	people, err := db.LinkedPeople(t.Context())
	require.NoError(t, err)
	require.Len(t, people, 1)
	viewer := people[0].Accounts[0].Viewers[0].ViewerID
	require.NotNil(t, viewer, "the recorded viewer is matched")
	assert.Equal(t, people[0].ID, *personOf(t, db, *viewer))
}

func TestLinkingMovesAViewerFromAnOwnerJoinedPerson(t *testing.T) {
	s := statsStore(t, "silo", "plex")
	owner := linkUser(t, s, "u1", "soren")
	joined, err := s.JoinViewers(t.Context(), "Soren", []int64{2, 1})
	require.NoError(t, err)

	require.NoError(t, s.LinkAccount(t.Context(), owner, plexLink))
	assert.Nil(t, personOf(t, s, 1), "the joined person kept one viewer, so it separated")
	require.ErrorIs(t, s.SeparatePerson(t.Context(), joined.ID), ErrPersonNotFound)
	people, err := s.People(t.Context())
	require.NoError(t, err)
	require.Len(t, people, 1)
	assert.True(t, people[0].Linked)

	require.NoError(t, s.UnlinkAccount(t.Context(), owner.ID, "plex"))
	people, err = s.People(t.Context())
	require.NoError(t, err)
	assert.Empty(t, people, "unlinking does not bring back the owner's person")
	assert.Nil(t, personOf(t, s, 1))
	assert.Nil(t, personOf(t, s, 2))
}

func TestPlexAccountDeviceIsStable(t *testing.T) {
	s := statsStore(t)
	first, err := s.PlexAccountDevice(t.Context())
	require.NoError(t, err)
	require.NotEmpty(t, first)
	again, err := s.PlexAccountDevice(t.Context())
	require.NoError(t, err)
	assert.Equal(t, first, again)
}

func TestLinkRules(t *testing.T) {
	s := statsStore(t, "silo", "plex")
	owner := linkUser(t, s, "u1", "soren")
	other := linkUser(t, s, "u2", "mara")
	require.NoError(t, s.LinkAccount(t.Context(), owner, plexLink))
	require.NoError(t, s.LinkAccount(t.Context(), owner, siloLink))
	people, err := s.People(t.Context())
	require.NoError(t, err)
	person := people[0].ID

	for _, tc := range []struct {
		name  string
		check func() error
		want  error
	}{
		{"another user's account", func() error { return s.LinkAccount(t.Context(), other, plexLink) }, ErrAccountLinked},
		{"separating", func() error { return s.SeparatePerson(t.Context(), person) }, ErrPersonLinked},
		{"adding a viewer", func() error {
			_, err := s.AddPersonViewer(t.Context(), person, 4)
			return err
		}, ErrPersonLinked},
		{"removing a viewer", func() error {
			_, err := s.RemovePersonViewer(t.Context(), person, 2)
			return err
		}, ErrPersonLinked},
		{"joining a linked viewer", func() error {
			_, err := s.JoinViewers(t.Context(), "", []int64{2, 4})
			return err
		}, ErrViewerJoined},
		{"unlinking what is not linked", func() error { return s.UnlinkAccount(t.Context(), other.ID, "plex") }, ErrAccountNotLinked},
	} {
		t.Run(tc.name, func(t *testing.T) { assert.ErrorIs(t, tc.check(), tc.want) })
	}

	relinked := siloLink
	relinked.Viewers = []LinkedViewer{{ServerID: "silo-1", ServerName: "Silo", NativeID: "theo", Name: "Theo"}}
	require.NoError(t, s.LinkAccount(t.Context(), owner, relinked), "linking the same kind again replaces the link")
	assert.Nil(t, personOf(t, s, 3), "Lu is no longer covered")
	assert.Equal(t, person, *personOf(t, s, 4))
}

func TestUnlinkRestoresViewers(t *testing.T) {
	s := statsStore(t, "silo", "plex")
	owner := linkUser(t, s, "u1", "soren")
	before := playRows(t, s)
	require.NoError(t, s.LinkAccount(t.Context(), owner, plexLink))
	require.NoError(t, s.LinkAccount(t.Context(), owner, siloLink))

	require.NoError(t, s.UnlinkAccount(t.Context(), owner.ID, "silo"))
	assert.Nil(t, personOf(t, s, 3))
	assert.NotNil(t, personOf(t, s, 2), "the Plex link still covers Soren")
	accounts, err := s.LinkedAccounts(t.Context(), owner.ID)
	require.NoError(t, err)
	require.Len(t, accounts, 1)
	assert.Equal(t, "plex", accounts[0].Kind)

	require.NoError(t, s.UnlinkAccount(t.Context(), owner.ID, "plex"))
	assert.Nil(t, personOf(t, s, 2))
	people, err := s.LinkedPeople(t.Context())
	require.NoError(t, err)
	assert.Empty(t, people, "with no link left the person is gone")
	accounts, err = s.LinkedAccounts(t.Context(), owner.ID)
	require.NoError(t, err)
	assert.Empty(t, accounts)
	assert.Equal(t, before, playRows(t, s), "unlinking changes no play")
}
