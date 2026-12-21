// SPDX-License-Identifier: GPL-2.0-or-later

package store

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"slices"
	"strings"
)

// Joining and separating refuse with these; the API maps each to its status.
var (
	// ErrPersonNotFound names a person that does not exist, or no longer does.
	ErrPersonNotFound = errors.New("person not found")
	// ErrViewerNotFound names a viewer that does not exist, or is not in the person named.
	ErrViewerNotFound = errors.New("viewer not found")
	// ErrViewerJoined refuses a viewer another person already holds.
	ErrViewerJoined = errors.New("viewer is joined into another person")
	// ErrTooFewViewers refuses a person of fewer than two distinct viewers.
	ErrTooFewViewers = errors.New("a person joins two or more viewers")
)

// Person is viewers joined across media servers; Watch stats count it once. The owner joins
// one, or a user's linked accounts form it (Linked), and only unlinking changes that one.
type Person struct {
	ID      int64         `json:"id"`
	Name    string        `json:"name"`
	Linked  bool          `json:"linked"`
	Viewers []WatchViewer `json:"viewers"`
}

// PersonSuggestion is viewers on more than one media server whose names match, ignoring
// case and spaces. It is only shown to the owner; nothing joins them but the owner.
type PersonSuggestion struct {
	Name    string        `json:"name"`
	Viewers []WatchViewer `json:"viewers"`
}

type queryer interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// People lists every person by name with its viewers.
func (s *Store) People(ctx context.Context) ([]Person, error) {
	return readPeople(ctx, s.db, ``)
}

func readPeople(ctx context.Context, db queryer, where string, args ...any) (_ []Person, err error) {
	rows, err := db.QueryContext(ctx, `SELECT p.id, p.name, p.user_id IS NOT NULL, v.id, v.name, v.server_kind, v.last_seen_at FROM watch_people p JOIN watch_viewers v ON v.person_id = p.id AND `+eligibleViewer+where+` ORDER BY LOWER(p.name), p.id, LOWER(v.name), v.server_kind, v.id`, args...) //nolint:gosec // where is a constant fragment; every value is a bound argument.
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, rows.Close()) }()
	people := []Person{}
	for rows.Next() {
		var p Person
		var v WatchViewer
		if err := rows.Scan(&p.ID, &p.Name, &p.Linked, &v.ID, &v.Name, &v.ServerKind, &v.LastSeenAt); err != nil {
			return nil, err
		}
		v.PersonID = &p.ID
		if len(people) == 0 || people[len(people)-1].ID != p.ID {
			people = append(people, p)
		}
		last := &people[len(people)-1]
		last.Viewers = append(last.Viewers, v)
	}
	return people, rows.Err()
}

func readPerson(ctx context.Context, db queryer, id int64) (Person, error) {
	people, err := readPeople(ctx, db, ` WHERE p.id = ?`, id)
	if err != nil {
		return Person{}, err
	}
	if len(people) == 0 {
		return Person{}, ErrPersonNotFound
	}
	return people[0], nil
}

// viewerPerson reads a viewer's name and the person it is joined into, if any.
func viewerPerson(ctx context.Context, tx *sql.Tx, id int64) (name string, person *int64, err error) {
	err = tx.QueryRowContext(ctx, `SELECT name, person_id FROM watch_viewers v WHERE id = ? AND `+eligibleViewer, id).Scan(&name, &person)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil, ErrViewerNotFound
	}
	return name, person, err
}

// JoinViewers makes a person of two or more viewers that no person holds yet. An empty
// name takes the first viewer's. Plays are not touched.
func (s *Store) JoinViewers(ctx context.Context, name string, viewerIDs []int64) (_ Person, err error) {
	ids := slices.Clone(viewerIDs)
	slices.Sort(ids)
	if ids = slices.Compact(ids); len(ids) < 2 {
		return Person{}, ErrTooFewViewers
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Person{}, err
	}
	defer rollbackConnection(tx, &err)
	for _, id := range viewerIDs {
		viewer, person, err := viewerPerson(ctx, tx, id)
		if err != nil {
			return Person{}, err
		}
		if person != nil {
			return Person{}, ErrViewerJoined
		}
		if name == "" {
			name = viewer
		}
	}
	var id int64
	if err := tx.QueryRowContext(ctx, `INSERT INTO watch_people(name, created_at) VALUES(?, ?) RETURNING id`, name, s.now().UTC().Format(WatchTimeFormat)).Scan(&id); err != nil {
		return Person{}, err
	}
	for _, viewer := range ids {
		if _, err := tx.ExecContext(ctx, `UPDATE watch_viewers SET person_id = ? WHERE id = ?`, id, viewer); err != nil {
			return Person{}, err
		}
	}
	person, err := readPerson(ctx, tx, id)
	if err != nil {
		return Person{}, err
	}
	return person, tx.Commit()
}

// AddPersonViewer joins one more viewer into a person. Adding a viewer the person already
// holds changes nothing; a viewer another person holds must be removed from it first.
func (s *Store) AddPersonViewer(ctx context.Context, personID, viewerID int64) (_ Person, err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Person{}, err
	}
	defer rollbackConnection(tx, &err)
	if err := linkedPersonOf(ctx, tx, personID); err != nil {
		return Person{}, err
	}
	_, current, err := viewerPerson(ctx, tx, viewerID)
	if err != nil {
		return Person{}, err
	}
	if current != nil && *current != personID {
		return Person{}, ErrViewerJoined
	}
	if _, err := tx.ExecContext(ctx, `UPDATE watch_viewers SET person_id = ? WHERE id = ?`, personID, viewerID); err != nil {
		return Person{}, err
	}
	person, err := readPerson(ctx, tx, personID)
	if err != nil {
		return Person{}, err
	}
	return person, tx.Commit()
}

// RemovePersonViewer restores one viewer from a person. A person never holds fewer than
// two viewers, so removing the second last separates it. It reports whether it did.
func (s *Store) RemovePersonViewer(ctx context.Context, personID, viewerID int64) (separated bool, err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer rollbackConnection(tx, &err)
	if err := linkedPersonOf(ctx, tx, personID); err != nil {
		return false, err
	}
	_, current, err := viewerPerson(ctx, tx, viewerID)
	if err != nil {
		return false, err
	}
	if current == nil || *current != personID {
		return false, ErrViewerNotFound
	}
	if _, err := tx.ExecContext(ctx, `UPDATE watch_viewers SET person_id = NULL WHERE id = ?`, viewerID); err != nil {
		return false, err
	}
	var left int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM watch_viewers WHERE person_id = ?`, personID).Scan(&left); err != nil {
		return false, err
	}
	if left < 2 {
		if err := separate(ctx, tx, personID); err != nil {
			return false, err
		}
	}
	return left < 2, tx.Commit()
}

// SeparatePerson restores every viewer of a person and deletes it. Plays are not touched.
func (s *Store) SeparatePerson(ctx context.Context, id int64) (err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer rollbackConnection(tx, &err)
	if err := linkedPersonOf(ctx, tx, id); err != nil {
		return err
	}
	if err := separate(ctx, tx, id); err != nil {
		return err
	}
	return tx.Commit()
}

func separate(ctx context.Context, tx *sql.Tx, id int64) error {
	if _, err := tx.ExecContext(ctx, `UPDATE watch_viewers SET person_id = NULL WHERE person_id = ?`, id); err != nil {
		return err
	}
	result, err := tx.ExecContext(ctx, `DELETE FROM watch_people WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, err := result.RowsAffected(); err != nil || n == 0 {
		return cmp.Or(err, ErrPersonNotFound)
	}
	return nil
}

// matchName folds a viewer name for suggestions: case and every space are ignored.
func matchName(name string) string {
	return strings.Join(strings.Fields(strings.ToLower(name)), "")
}

// PersonSuggestions finds viewers on different media servers whose names match. A match
// whose viewers one person already holds is not suggested. It only reads.
func (s *Store) PersonSuggestions(ctx context.Context) (_ []PersonSuggestion, err error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, name, server_kind, server_id, last_seen_at, person_id FROM watch_viewers v WHERE `+eligibleViewer+` ORDER BY LOWER(name), server_kind, id`)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, rows.Close()) }()
	type match struct {
		viewers []WatchViewer
		servers map[string]bool
	}
	matches := map[string]*match{}
	var order []string
	for rows.Next() {
		var v WatchViewer
		var server string
		if err := rows.Scan(&v.ID, &v.Name, &v.ServerKind, &server, &v.LastSeenAt, &v.PersonID); err != nil {
			return nil, err
		}
		key := matchName(v.Name)
		if key == "" {
			continue
		}
		m := matches[key]
		if m == nil {
			m = &match{servers: map[string]bool{}}
			matches[key] = m
			order = append(order, key)
		}
		m.viewers = append(m.viewers, v)
		m.servers[v.ServerKind+"\x00"+server] = true
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	suggestions := []PersonSuggestion{}
	for _, key := range order {
		m := matches[key]
		if len(m.servers) < 2 || onePerson(m.viewers) {
			continue
		}
		suggestions = append(suggestions, PersonSuggestion{Name: commonName(m.viewers), Viewers: m.viewers})
	}
	return suggestions, nil
}

// commonName is the trimmed name most of the viewers carry. On a tie the name that comes
// first in the viewers' order wins, so a suggestion's name does not depend on counting order.
func commonName(viewers []WatchViewer) string {
	counts := map[string]int{}
	for _, v := range viewers {
		counts[strings.TrimSpace(v.Name)]++
	}
	best := ""
	for _, v := range viewers {
		if name := strings.TrimSpace(v.Name); counts[name] > counts[best] {
			best = name
		}
	}
	return best
}

func onePerson(viewers []WatchViewer) bool {
	first := viewers[0].PersonID
	return first != nil && !slices.ContainsFunc(viewers, func(v WatchViewer) bool { return v.PersonID == nil || *v.PersonID != *first })
}
