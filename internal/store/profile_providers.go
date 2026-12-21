// SPDX-License-Identifier: GPL-2.0-or-later

package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"

	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"
)

// ProfileProvider pins one public choice to a verified installation and connection revision.
type ProfileProvider struct {
	ID           string
	ConnectionID string
	Revision     string
	Kind         string
	ServerID     string
	Label        string
	AllowHTTP    bool
}

func linkKind(providerKind string) string {
	if providerKind == "silo" {
		return "silo-profile"
	}
	return providerKind
}

const profileLinkKinds = "('jellyfin','emby','silo-profile')"

// ErrProviderLabel reports an ambiguous sign-in choice for this provider.
var ErrProviderLabel = errors.New("sign-in label is already used")

const providersSQL = `SELECT p.public_id, c.id, p.revision, c.kind, p.server_id, p.label, p.allow_http
 FROM profile_providers p JOIN connections c ON c.id=p.connection_id AND c.credential_revision=p.revision
 WHERE c.kind IN ('jellyfin','emby','silo')`

func readProvider(row requestRow) (ProfileProvider, error) {
	var p ProfileProvider
	err := row.Scan(&p.ID, &p.ConnectionID, &p.Revision, &p.Kind, &p.ServerID, &p.Label, &p.AllowHTTP)
	if errors.Is(err, sql.ErrNoRows) {
		return p, ErrConnectionNotFound
	}
	return p, err
}

// ProfileProviders lists current sign-in choices in display order.
func (s *Store) ProfileProviders(ctx context.Context) ([]ProfileProvider, error) {
	rows, err := s.db.QueryContext(ctx, providersSQL+" ORDER BY c.kind, LOWER(p.label)")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var items []ProfileProvider
	for rows.Next() {
		p, err := readProvider(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, p)
	}
	return items, rows.Err()
}

// ProfileProvider resolves an opaque choice only while its saved revision matches.
func (s *Store) ProfileProvider(ctx context.Context, id string) (ProfileProvider, error) {
	return readProvider(s.db.QueryRowContext(ctx, providersSQL+" AND p.public_id=?", id))
}

// EnableProfileProvider rotates the selector whenever its settings change.
func (s *Store) EnableProfileProvider(ctx context.Context, c Connection, serverID, label string, allowHTTP bool) (err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer rollbackConnection(tx, &err)
	key := c.Kind + ":" + cases.Fold().String(norm.NFKC.String(label))
	var taken bool
	if err = tx.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM profile_providers WHERE label_key=? AND connection_id<>?)", key, c.ID).Scan(&taken); err != nil {
		return err
	}
	if taken {
		return ErrProviderLabel
	}
	result, err := tx.ExecContext(ctx, `INSERT INTO profile_providers(connection_id,public_id,revision,server_id,label,label_key,allow_http)
 SELECT id,?,credential_revision,?,?,?,? FROM connections WHERE id=? AND kind=? AND credential_revision=?
 ON CONFLICT(connection_id) DO UPDATE SET public_id=excluded.public_id,revision=excluded.revision,
 server_id=excluded.server_id,label=excluded.label,label_key=excluded.label_key,allow_http=excluded.allow_http`, rand.Text(), serverID, label, key, allowHTTP, c.ID, c.Kind, c.CredentialRevision)
	if err != nil {
		return err
	}
	if n, e := result.RowsAffected(); e != nil || n != 1 {
		return errors.Join(ErrConnectionNotFound, e)
	}
	return tx.Commit()
}

// DisableProfileProvider removes one sign-in choice without unlinking accounts.
func (s *Store) DisableProfileProvider(ctx context.Context, connectionID string) error {
	_, err := s.db.ExecContext(ctx, "DELETE FROM profile_providers WHERE connection_id=?", connectionID)
	return err
}

// ProfileLink identifies only a user's own link, even after its connection is removed.
type ProfileLink struct {
	ID                          int64
	Kind, ServerID, Name, Label string
}

// ProfileLinks lists a single local user’s verified profiles.
func (s *Store) ProfileLinks(ctx context.Context, userID string) ([]ProfileLink, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT a.id,a.server_kind,a.server_id,a.name,COALESCE(v.server_name,'') FROM linked_accounts a
 LEFT JOIN linked_viewers v ON v.account_id=a.id WHERE a.user_id=? AND a.server_kind IN `+profileLinkKinds+` ORDER BY a.id`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var links []ProfileLink
	for rows.Next() {
		var l ProfileLink
		if err := rows.Scan(&l.ID, &l.Kind, &l.ServerID, &l.Name, &l.Label); err != nil {
			return nil, err
		}
		if l.Kind == "silo-profile" {
			l.Kind = "silo"
		}
		links = append(links, l)
	}
	return links, rows.Err()
}

// UnlinkProfile removes one owned link and rebuilds the linked person.
func (s *Store) UnlinkProfile(ctx context.Context, user User, id int64) (err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer rollbackConnection(tx, &err)
	if err = checkProfileUser(ctx, tx, user); err != nil {
		return err
	}
	var owned bool
	if err = tx.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM linked_accounts WHERE id=? AND user_id=? AND server_kind IN "+profileLinkKinds+")", id, user.ID).Scan(&owned); err != nil {
		return err
	}
	if !owned {
		return ErrAccountNotLinked
	}
	if _, err = tx.ExecContext(ctx, "DELETE FROM linked_viewers WHERE account_id=?", id); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, "DELETE FROM linked_accounts WHERE id=?", id); err != nil {
		return err
	}
	if err = syncLinkedPerson(ctx, tx, user.ID); err != nil {
		return err
	}
	return tx.Commit()
}

// ProfileBinding fixes the link and local access generation that existed before
// contacting the server. Unlinking and relinking creates a different link ID.
type ProfileBinding struct {
	linkID int64
	userID string
	role   UserRole
	epoch  int64
}

// ProfileBindings snapshots eligible identities on one installation. The remote
// profile is unknown until proof completes. No names, grants or secrets are needed.
func (s *Store) ProfileBindings(ctx context.Context, p ProfileProvider) (map[string]ProfileBinding, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT la.account_id,la.id,u.id,u.role,u.requester_epoch
 FROM linked_accounts la JOIN users u ON u.id=la.user_id
 WHERE la.server_kind=? AND la.server_id=? AND (u.role=? OR (u.role=? AND u.requester_enabled))`, linkKind(p.Kind), p.ServerID, RoleOwner, RoleRequester)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	bindings := make(map[string]ProfileBinding)
	for rows.Next() {
		var id string
		var b ProfileBinding
		if err := rows.Scan(&id, &b.linkID, &b.userID, &b.role, &b.epoch); err != nil {
			return nil, err
		}
		bindings[id] = b
	}
	return bindings, rows.Err()
}

// ProfileUser checks the original binding against the current link, role,
// requester epoch and installation. An absent original link can never sign in.
func (s *Store) ProfileUser(ctx context.Context, p ProfileProvider, accountID string, b ProfileBinding) (User, error) {
	if b.userID == "" {
		return User{}, ErrUserNotFound
	}
	return readUser(s.db.QueryRowContext(ctx, selectUser+`
 JOIN linked_accounts la ON la.user_id=u.id
 JOIN profile_providers pp ON pp.server_id=la.server_id
 JOIN connections c ON c.id=pp.connection_id AND c.credential_revision=pp.revision AND c.kind=?
 WHERE pp.public_id=? AND la.server_kind=? AND la.server_id=? AND la.account_id=?
 AND la.id=? AND u.id=? AND u.role=? AND u.requester_epoch=? AND (u.role=? OR u.requester_enabled)`, p.Kind, p.ID, linkKind(p.Kind), p.ServerID, accountID, b.linkID, b.userID, b.role, b.epoch, RoleOwner))
}
