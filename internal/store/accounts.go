// SPDX-License-Identifier: GPL-2.0-or-later

package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
)

var (
	// ErrAccountLinked refuses a conflicting link.
	ErrAccountLinked = errors.New("account is linked to another user")
	// ErrAccountNotLinked names a kind of account the user has not linked.
	ErrAccountNotLinked = errors.New("account not linked")
	// ErrPersonLinked refuses owner joining changes to a person formed by linked accounts.
	ErrPersonLinked = errors.New("person is formed by linked accounts")
)

const plexDeviceKey = "accounts.plexClientId"

// PlexAccountDevice is the plex.tv client identifier this install uses for every Plex
// account sign-in, created once, so curatebrr is one device on each Plex account.
func (s *Store) PlexAccountDevice(ctx context.Context) (string, error) {
	if _, err := s.db.ExecContext(ctx, "INSERT INTO settings (key, value) VALUES (?, ?) ON CONFLICT (key) DO NOTHING", plexDeviceKey, rand.Text()); err != nil {
		return "", err
	}
	var id string
	err := s.db.QueryRowContext(ctx, "SELECT value FROM settings WHERE key = ?", plexDeviceKey).Scan(&id)
	return id, err
}

// LinkedViewer is one viewer a linked account covers: the Plex account on one server, or
// one Silo, Jellyfin or Emby profile. ViewerID is null until a play by it has been recorded; ServerRecorded
// says whether curatebrr has recorded any play on its server.
type LinkedViewer struct {
	ServerID       string `json:"serverId"`
	ServerName     string `json:"serverName"`
	NativeID       string `json:"-"`
	Name           string `json:"name"`
	ViewerID       *int64 `json:"viewerId"`
	ServerRecorded bool   `json:"serverRecorded"`
}

// LinkedAccount is an account a user proved by signing in to it. It
// holds what identifies the account and the viewers it covers, never a token.
type LinkedAccount struct {
	Kind      string         `json:"kind"`
	ServerID  string         `json:"-"`
	AccountID string         `json:"-"`
	Name      string         `json:"name"`
	LinkedAt  string         `json:"linkedAt"`
	Viewers   []LinkedViewer `json:"viewers"`
}

// LinkedPerson is a user's person: the viewers their linked accounts cover.
type LinkedPerson struct {
	ID       int64           `json:"id"`
	Name     string          `json:"name"`
	Accounts []LinkedAccount `json:"accounts"`
}

const claimedBy = `EXISTS (SELECT 1 FROM linked_viewers lv JOIN linked_accounts la ON la.id = lv.account_id
 WHERE la.user_id = ? AND lv.server_kind = watch_viewers.server_kind AND lv.server_id = watch_viewers.server_id AND lv.native_id = watch_viewers.native_id)`

// LinkAccount links an account to the user, replacing the user's earlier link of the same
// kind, and joins every recorded viewer it covers into the user's person. A viewer the owner
// had joined into another person moves; that person separates if it is left with one viewer.
func (s *Store) LinkAccount(ctx context.Context, user User, account LinkedAccount) error {
	return s.linkAccount(ctx, user, account, "")
}

// LinkProfile checks that the connection that verified this profile is still enabled.
func (s *Store) LinkProfile(ctx context.Context, user User, p ProfileProvider, id, name string) error {
	account := LinkedAccount{Kind: linkKind(p.Kind), ServerID: p.ServerID, AccountID: id, Name: name}
	if p.Kind != "silo" {
		account.Viewers = []LinkedViewer{{ServerID: p.ServerID, ServerName: p.Label, NativeID: id, Name: name}}
	}
	return s.linkAccount(ctx, user, account, p.ID)
}

func (s *Store) linkAccount(ctx context.Context, user User, account LinkedAccount, providerID string) (err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer rollbackConnection(tx, &err)
	var owner string
	err = tx.QueryRowContext(ctx, `SELECT user_id FROM linked_accounts WHERE server_kind = ? AND server_id = ? AND account_id = ?`,
		account.Kind, account.ServerID, account.AccountID).Scan(&owner)
	if err == nil && owner != user.ID {
		return ErrAccountLinked
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if providerID != "" {
		p, err := readProvider(tx.QueryRowContext(ctx, providersSQL+" AND p.public_id=?", providerID))
		if err != nil {
			return err
		}
		if linkKind(p.Kind) != account.Kind || p.ServerID != account.ServerID {
			return ErrConnectionNotFound
		}
		if err := canLinkProfile(ctx, tx, user, account.Kind, account.ServerID); err != nil {
			return err
		}
	} else if err := deleteLink(ctx, tx, user.ID, account.Kind); err != nil && !errors.Is(err, ErrAccountNotLinked) {
		return err
	}
	now := s.now().UTC().Format(WatchTimeFormat)
	var id int64
	if err := tx.QueryRowContext(ctx, `INSERT INTO linked_accounts(user_id, server_kind, server_id, account_id, name, created_at) VALUES(?, ?, ?, ?, ?, ?) RETURNING id`,
		user.ID, account.Kind, account.ServerID, account.AccountID, account.Name, now).Scan(&id); err != nil {
		return err
	}
	for _, v := range account.Viewers {
		if _, err := tx.ExecContext(ctx, `INSERT INTO linked_viewers(account_id, server_kind, server_id, native_id, server_name, name) VALUES(?, ?, ?, ?, ?, ?)
 ON CONFLICT(server_kind, server_id, native_id) DO NOTHING`, id, account.Kind, v.ServerID, v.NativeID, v.ServerName, v.Name); err != nil {
			return err
		}
	}
	if account.Kind == "silo-profile" {
		return tx.Commit()
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO watch_people(name, created_at, user_id) SELECT ?, ?, ? WHERE NOT EXISTS (SELECT 1 FROM watch_people WHERE user_id = ?)`,
		user.Username, now, user.ID, user.ID); err != nil {
		return err
	}
	if err := syncLinkedPerson(ctx, tx, user.ID); err != nil {
		return err
	}
	return tx.Commit()
}

func checkProfileUser(ctx context.Context, tx *sql.Tx, user User) error {
	current, err := readUser(tx.QueryRowContext(ctx, selectUser+" WHERE u.id = ?", user.ID))
	if err != nil {
		return err
	}
	if current.Role != user.Role || (!current.IsOwner() && (current.Role != RoleRequester || !current.Permissions.Enabled || current.RequesterEpoch != user.RequesterEpoch)) {
		return ErrRequestDenied
	}
	return nil
}

func canLinkProfile(ctx context.Context, tx *sql.Tx, user User, kind, serverID string) error {
	if err := checkProfileUser(ctx, tx, user); err != nil {
		return err
	}
	var linked bool
	if err := tx.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM linked_accounts WHERE user_id = ? AND server_kind = ? AND server_id = ?)", user.ID, kind, serverID).Scan(&linked); err != nil {
		return err
	}
	if linked {
		return ErrAccountLinked
	}
	return nil
}

// UnlinkAccount removes the user's link of one kind and restores the viewers no remaining
// link covers. With no link left, the user's person is deleted.
func (s *Store) UnlinkAccount(ctx context.Context, userID, kind string) (err error) {
	if kind != "plex" && kind != "silo" {
		return ErrAccountNotLinked
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer rollbackConnection(tx, &err)
	if err := deleteLink(ctx, tx, userID, kind); err != nil {
		return err
	}
	if err := syncLinkedPerson(ctx, tx, userID); err != nil {
		return err
	}
	return tx.Commit()
}

func deleteLink(ctx context.Context, tx *sql.Tx, userID, kind string) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM linked_viewers WHERE account_id IN (SELECT id FROM linked_accounts WHERE user_id = ? AND server_kind = ?)`, userID, kind); err != nil {
		return err
	}
	result, err := tx.ExecContext(ctx, `DELETE FROM linked_accounts WHERE user_id = ? AND server_kind = ?`, userID, kind)
	if err != nil {
		return err
	}
	if n, err := result.RowsAffected(); err != nil || n == 0 {
		return errors.Join(err, ErrAccountNotLinked)
	}
	return nil
}

// syncLinkedPerson makes the user's person hold exactly the recorded viewers their links
// cover. Running it again changes nothing.
func syncLinkedPerson(ctx context.Context, tx *sql.Tx, userID string) error {
	var person int64
	err := tx.QueryRowContext(ctx, `SELECT id FROM watch_people WHERE user_id = ?`, userID).Scan(&person)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE watch_viewers SET person_id = NULL WHERE person_id = ? AND NOT `+claimedBy, person, userID); err != nil {
		return err
	}
	rows, err := tx.QueryContext(ctx, `SELECT DISTINCT person_id FROM watch_viewers WHERE person_id IS NOT NULL AND person_id <> ? AND `+claimedBy, person, userID)
	if err != nil {
		return err
	}
	var left []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return errors.Join(err, rows.Close())
		}
		left = append(left, id)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE watch_viewers SET person_id = ? WHERE `+claimedBy, person, userID); err != nil {
		return err
	}
	for _, id := range left {
		var count int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM watch_viewers WHERE person_id = ?`, id).Scan(&count); err != nil {
			return err
		}
		if count < 2 {
			if err := separate(ctx, tx, id); err != nil {
				return err
			}
		}
	}
	var links int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM linked_accounts WHERE user_id = ? AND server_kind <> 'silo-profile'`, userID).Scan(&links); err != nil {
		return err
	}
	if links == 0 {
		return separate(ctx, tx, person)
	}
	return nil
}

// UserByLinkedAccount finds the user who linked an account, for signing in with it.
func (s *Store) UserByLinkedAccount(ctx context.Context, kind, serverID, accountID string) (User, error) {
	return readUser(s.db.QueryRowContext(ctx, selectUser+`
 JOIN linked_accounts la ON la.user_id = u.id WHERE la.server_kind = ? AND la.server_id = ? AND la.account_id = ?`, kind, serverID, accountID))
}

// LinkedAccounts lists one user's links by kind.
func (s *Store) LinkedAccounts(ctx context.Context, userID string) ([]LinkedAccount, error) {
	people, err := s.linkedPeople(ctx, userID)
	if err != nil || len(people) == 0 {
		return []LinkedAccount{}, err
	}
	return people[0].Accounts, nil
}

// LinkedPeople lists the people formed by signing in, each with its linked accounts.
func (s *Store) LinkedPeople(ctx context.Context) ([]LinkedPerson, error) {
	return s.linkedPeople(ctx, "")
}

// linkedPeople reads one user's person, or every linked person when userID is empty.
func (s *Store) linkedPeople(ctx context.Context, userID string) (_ []LinkedPerson, err error) {
	rows, err := s.db.QueryContext(ctx, `SELECT p.id, p.name, la.id, la.server_kind, la.server_id, la.account_id, la.name, la.created_at,
 lv.server_id, lv.server_name, lv.native_id, lv.name, v.id,
 EXISTS (SELECT 1 FROM watch_viewers sv WHERE sv.server_kind = lv.server_kind AND sv.server_id = lv.server_id)
 FROM watch_people p JOIN linked_accounts la ON la.user_id = p.user_id
 LEFT JOIN linked_viewers lv ON lv.account_id = la.id
 LEFT JOIN watch_viewers v ON v.server_kind = lv.server_kind AND v.server_id = lv.server_id AND v.native_id = lv.native_id
 WHERE la.server_kind <> 'silo-profile' AND (? = '' OR la.user_id = ?)
 ORDER BY LOWER(p.name), p.id, la.server_kind, LOWER(lv.server_name), LOWER(lv.name), lv.native_id`, userID, userID)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, rows.Close()) }()
	people := []LinkedPerson{}
	var lastAccount int64
	for rows.Next() {
		var p LinkedPerson
		var a LinkedAccount
		var accountID int64
		var serverID, serverName, nativeID, name sql.NullString
		var viewer *int64
		var serverRecorded bool
		if err := rows.Scan(&p.ID, &p.Name, &accountID, &a.Kind, &a.ServerID, &a.AccountID, &a.Name, &a.LinkedAt, &serverID, &serverName, &nativeID, &name, &viewer, &serverRecorded); err != nil {
			return nil, err
		}
		if len(people) == 0 || people[len(people)-1].ID != p.ID {
			p.Accounts = []LinkedAccount{}
			people = append(people, p)
		}
		person := &people[len(people)-1]
		if accountID != lastAccount {
			a.Viewers = []LinkedViewer{}
			person.Accounts = append(person.Accounts, a)
			lastAccount = accountID
		}
		if nativeID.Valid {
			last := &person.Accounts[len(person.Accounts)-1]
			last.Viewers = append(last.Viewers, LinkedViewer{ServerID: serverID.String, ServerName: serverName.String, NativeID: nativeID.String, Name: name.String, ViewerID: viewer, ServerRecorded: serverRecorded})
		}
	}
	return people, rows.Err()
}

// linkedPersonOf reports whether a person was formed by linked accounts.
func linkedPersonOf(ctx context.Context, tx *sql.Tx, id int64) error {
	var linked bool
	err := tx.QueryRowContext(ctx, `SELECT user_id IS NOT NULL FROM watch_people WHERE id = ?`, id).Scan(&linked)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return ErrPersonNotFound
	case err != nil:
		return err
	case linked:
		return ErrPersonLinked
	}
	return nil
}
