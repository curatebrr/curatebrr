// SPDX-License-Identifier: GPL-2.0-or-later

package store

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"net/url"
	"path"
	"slices"
	"strings"

	"github.com/curatebrr/curatebrr/internal/groups"
)

// ErrConnectionNotFound indicates that the requested connection no longer exists.
var ErrConnectionNotFound = errors.New("connection not found")

// Connection describes a saved endpoint. URL remains usable by outbound clients;
// JSON serialization removes its credential components. Dedicated credentials
// are deliberately absent from this type.
type Connection struct {
	Uses         *groups.Uses `json:"-"`
	GroupVersion *string      `json:"-"`
	// WebhookRevision fences credential edits prepared from an earlier snapshot.
	WebhookRevision       [sha256.Size]byte   `json:"-"`
	Revision              string              `json:"-"`
	CredentialRevision    string              `json:"-"`
	Health                *ServerHealth       `json:"health,omitempty"`
	ArrGeneration         int64               `json:"arrGeneration"`
	ArrRemovalRevision    int64               `json:"-"`
	ID                    string              `json:"id"`
	Kind                  string              `json:"kind"`
	Name                  string              `json:"name"`
	URL                   string              `json:"url"`
	ProfileID             string              `json:"profileId"`
	Mapping               PathMapping         `json:"pathMapping"`
	Libraries             []Library           `json:"libraries"`
	SelectedLibraries     []string            `json:"selectedLibraries"`
	WebhookCredentialsSet bool                `json:"webhookCredentialsSet"`
	WebhookURL            string              `json:"webhookURL"`
	Webhook               *WebhookCredentials `json:"-"`
	Account               *Account            `json:"account,omitempty"`
}

// WebhookCredentials are internal only. Both fields are encrypted together;
// the original password is never stored. On update, nil retains saved values
// and a non-nil empty pair clears them.
type WebhookCredentials struct {
	Username     string
	PasswordHash string
}

// MarshalJSON serializes connection metadata without credentials or private URL components.
func (c Connection) MarshalJSON() ([]byte, error) {
	type metadata Connection
	public := metadata(c)
	public.URL = ""
	if c.Kind != "discord" {
		if address, err := url.Parse(c.URL); err == nil && address.Host != "" {
			address.User = nil
			address.RawQuery, address.Fragment, address.RawFragment = "", "", ""
			address.ForceQuery = false
			public.URL = address.String()
		}
	}
	return json.Marshal(public)
}

// VideoLibrary returns the most specific covering library only if selected for video.
func (c Connection) VideoLibrary(name string) string {
	name = path.Clean(name)
	var best Library
	match := 0
	for _, library := range c.Libraries {
		for _, root := range library.Paths {
			root = path.Clean(root)
			if path.IsAbs(root) && strings.HasPrefix(name, strings.TrimRight(root, "/")+"/") && len(root) > match {
				best, match = library, len(root)
			}
		}
	}
	if !c.SelectedVideoLibrary(best) {
		return ""
	}
	return best.ID
}

// SelectedVideoLibrary accepts video and mixed libraries selected on this server.
func (c Connection) SelectedVideoLibrary(library Library) bool {
	switch library.Type {
	case "", "movie", "show", "movies", "series", "mixed":
		return slices.Contains(c.SelectedLibraries, library.ID)
	}
	return false
}

// FileRefreshServer identifies servers refreshed by individual file path or item ID.
func (c Connection) FileRefreshServer() bool {
	return c.Kind == "jellyfin" || c.Kind == "emby"
}

// MediaServer reports whether this connection has libraries and server health.
func (c Connection) MediaServer() bool {
	return c.Kind == "plex" || c.Kind == "silo" || c.FileRefreshServer()
}

// AcceptsSavedCredential binds restricted tokens to the exact server, including its proxy prefix.
func (c Connection) AcceptsSavedCredential(kind, address string) bool {
	if c.FileRefreshServer() || (Connection{Kind: kind}).FileRefreshServer() {
		return c.Kind == kind && c.URL == address
	}
	return true
}

// PathMapping replaces an arr path prefix with the media server's path prefix.
type PathMapping struct {
	From string `json:"from"`
	To   string `json:"to"`
}

// Apply translates an arr path into the media server's paths.
func (m PathMapping) Apply(name string) string {
	name = path.Clean(name)
	if m.From == "" || m.To == "" {
		return name
	}
	from := path.Clean(m.From)
	if name == from {
		return path.Clean(m.To)
	}
	if strings.HasPrefix(name, strings.TrimRight(from, "/")+"/") {
		return path.Join(m.To, strings.TrimPrefix(name, strings.TrimRight(from, "/")))
	}
	return name
}

// Library identifies a media-server library and its root paths.
type Library struct {
	ID    string   `json:"id"`
	Name  string   `json:"name"`
	Type  string   `json:"type,omitempty"`
	Paths []string `json:"paths"`
}

func sameLibraries(a, b []Library) bool {
	byID := func(a, b Library) int { return cmp.Compare(a.ID, b.ID) }
	return slices.EqualFunc(slices.SortedFunc(slices.Values(a), byID), slices.SortedFunc(slices.Values(b), byID), func(a, b Library) bool {
		return a.ID == b.ID && a.Name == b.Name && a.Type == b.Type && slices.Equal(a.Paths, b.Paths)
	})
}

func credentialIsEndpoint(kind string) bool {
	switch kind {
	case "discord", "jellyfin", "emby":
		return true
	default:
		return false
	}
}

type connectionWrite int

const (
	createConnection connectionWrite = iota
	replaceConnection
	keepEndpointMapping
)

// CreateConnection assigns a new ID and saves the connection with encrypted credentials.
func (s *Store) CreateConnection(ctx context.Context, c Connection, credential string) (Connection, error) {
	c.ID = rand.Text()
	return s.saveConnection(ctx, c, &credential, createConnection)
}

// UpdateConnection replaces metadata atomically. A nil credential keeps the
// stored secret; a non-nil credential replaces it, including an empty value.
// A nonzero WebhookRevision requires the saved webhook state to still match
// before replacing Webhook; nil Webhook always retains the current saved state.
func (s *Store) UpdateConnection(ctx context.Context, c Connection, credential *string) (Connection, error) {
	return s.saveConnection(ctx, c, credential, replaceConnection)
}

// UpdateConnectionKeepingMapping retains the current mapping for the same
// endpoint. A replacement endpoint starts with unchanged paths.
func (s *Store) UpdateConnectionKeepingMapping(ctx context.Context, c Connection, credential *string) (Connection, error) {
	return s.saveConnection(ctx, c, credential, keepEndpointMapping)
}

func (s *Store) saveConnection(ctx context.Context, c Connection, credential *string, mode connectionWrite) (_ Connection, err error) {
	var encrypted []byte
	var webhook []byte
	if c.Webhook != nil {
		value := c.Webhook
		if *value == (WebhookCredentials{}) {
			// Encrypted JSON null replaces the saved pair through COALESCE and
			// reads back as absent, preserving the webhook's normal denial path.
			value = nil
		}
		data, e := json.Marshal(value)
		if e != nil {
			return Connection{}, e
		}
		webhook = s.credentials.Seal(nil, nil, data, []byte(c.ID+":webhook")) //nolint:gosec // NewGCMWithRandomNonce generates a fresh nonce internally and requires a nil nonce argument.
	}
	if credential != nil {
		encrypted = s.credentials.Seal(nil, nil, []byte(*credential), []byte(c.ID)) //nolint:gosec // NewGCMWithRandomNonce generates a fresh nonce internally and requires a nil nonce argument.
	}
	address := s.credentials.Seal(nil, nil, []byte(c.URL), []byte(c.ID+":url")) //nolint:gosec // NewGCMWithRandomNonce generates a fresh nonce internally and requires a nil nonce argument.
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Connection{}, err
	}
	defer rollbackConnection(tx, &err)
	old, err := s.groupSettings(ctx, tx)
	if err != nil {
		return Connection{}, err
	}
	if c.GroupVersion != nil && old.Version != *c.GroupVersion {
		return Connection{}, ErrGroupsChanged
	}
	uses := old.Settings.Connections[c.ID]
	if c.Uses != nil {
		uses = *c.Uses
	} else if old.Connections[c.ID].Kind != c.Kind {
		uses = groups.Uses{}
	}
	if !uses.ValidFor(c.Kind) {
		return Connection{}, errors.New("invalid connection use")
	}
	var previousLibraries []Library
	if mode == createConnection {
		c.Revision = rand.Text()
		c.CredentialRevision = rand.Text()
		_, err = tx.ExecContext(ctx, `INSERT INTO connections (id, kind, name, url, profile_id, mapping_from, mapping_to, credential, webhook_auth, revision, credential_revision, use_requests, use_playback, use_refreshes, use_recently_added, paused) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			c.ID, c.Kind, c.Name, address, c.ProfileID, c.Mapping.From, c.Mapping.To, encrypted, webhook, c.Revision, c.CredentialRevision, uses.Requests, uses.Playback, uses.Refreshes, uses.RecentlyAdded, uses.Paused)
		if err == nil && c.Account != nil {
			err = recordAccount(ctx, tx, c, *c.Account)
		}
	} else {
		var previousKind, previousProfile, previousRevision, previousCredentialRevision string
		var previousAddress, previousWebhook []byte
		if err := tx.QueryRowContext(ctx, "SELECT kind, profile_id, url, revision, credential_revision, webhook_auth FROM connections WHERE id = ?", c.ID).
			Scan(&previousKind, &previousProfile, &previousAddress, &previousRevision, &previousCredentialRevision, &previousWebhook); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return Connection{}, ErrConnectionNotFound
			}
			return Connection{}, err
		}
		if c.Webhook != nil && c.WebhookRevision != ([sha256.Size]byte{}) && c.WebhookRevision != sha256.Sum256(previousWebhook) {
			return Connection{}, ErrConnectionChanged
		}
		previousURL, readErr := s.openConnectionValue(previousAddress, c.ID+":url")
		if readErr != nil {
			return Connection{}, readErr
		}
		if credential == nil && (!c.AcceptsSavedCredential(previousKind, previousURL) ||
			(c.FileRefreshServer() && c.CredentialRevision != "" && c.CredentialRevision != previousCredentialRevision)) {
			return Connection{}, ErrConnectionChanged
		}
		c.Revision = previousRevision
		c.CredentialRevision = previousCredentialRevision
		// Library metadata is part of an observation's identity. Fence reads
		// started before a selection, root or path-mapping edit as well.
		previous := Connection{ID: c.ID}
		if err := readLibraries(ctx, tx, &previous); err != nil {
			return Connection{}, err
		}
		previousLibraries = previous.Libraries
		if err := tx.QueryRowContext(ctx, "SELECT mapping_from, mapping_to FROM connections WHERE id = ?", c.ID).Scan(&previous.Mapping.From, &previous.Mapping.To); err != nil {
			return Connection{}, err
		}
		if mode == keepEndpointMapping {
			c.Mapping = PathMapping{}
			if previousKind == c.Kind && previousURL == c.URL {
				c.Mapping = previous.Mapping
			}
		}
		oldSelection := slices.Compact(slices.Sorted(slices.Values(previous.SelectedLibraries)))
		newSelection := slices.Compact(slices.Sorted(slices.Values(c.SelectedLibraries)))
		if previousKind != c.Kind || previousProfile != c.ProfileID || previousURL != c.URL || previous.Mapping != c.Mapping || !sameLibraries(previous.Libraries, c.Libraries) || !slices.Equal(oldSelection, newSelection) || (credential != nil && credentialIsEndpoint(c.Kind)) {
			c.Revision = rand.Text()
		}
		if credential != nil || c.Revision != previousRevision {
			c.CredentialRevision = rand.Text()
		}
		if err := s.resetReplacedArr(ctx, tx, c); err != nil {
			return Connection{}, err
		}
		var result sql.Result
		result, err = tx.ExecContext(ctx, `UPDATE connections SET kind = ?, name = ?, url = ?, profile_id = ?, mapping_from = ?, mapping_to = ?, credential = COALESCE(?, credential), webhook_auth = COALESCE(?, webhook_auth), revision = ?, credential_revision = ?, use_requests=?,use_playback=?,use_refreshes=?,use_recently_added=?,paused=? WHERE id = ?`,
			c.Kind, c.Name, address, c.ProfileID, c.Mapping.From, c.Mapping.To, encrypted, webhook, c.Revision, c.CredentialRevision, uses.Requests, uses.Playback, uses.Refreshes, uses.RecentlyAdded, uses.Paused, c.ID)
		if err == nil {
			err = requireConnection(result)
		}
		if err == nil && (credential != nil || previousKind != c.Kind) {
			_, err = tx.ExecContext(ctx, "DELETE FROM connection_accounts WHERE connection_id=?", c.ID)
			if err == nil && c.Account != nil {
				err = recordAccount(ctx, tx, c, *c.Account)
			}
		}
		if err == nil && c.CredentialRevision != previousCredentialRevision {
			_, err = tx.ExecContext(ctx, "DELETE FROM profile_providers WHERE connection_id=?", c.ID)
		}
		if err == nil && c.Revision != previousRevision {
			if _, err = tx.ExecContext(ctx, "DELETE FROM plex_guids WHERE server_id = ?", c.ID); err != nil {
				return Connection{}, err
			}
			// A delivery to the previous endpoint or selection cannot describe
			// this replacement. New receipts are fenced by currentConnection.
			if _, err = tx.ExecContext(ctx, "DELETE FROM lidarr_refresh_receipts WHERE server_id = ?", c.ID); err != nil {
				return Connection{}, err
			}
			if _, err = tx.ExecContext(ctx, "UPDATE refresh_files SET sent=FALSE WHERE server_id=?", c.ID); err != nil {
				return Connection{}, err
			}
			// Keep outage identity and notification reservations on replacement too.
			_, err = tx.ExecContext(ctx, "UPDATE server_health SET connection_revision = ? WHERE connection_id = ?", c.Revision, c.ID)
			if err == nil && (previousKind != c.Kind || previousProfile != c.ProfileID || previousURL != c.URL) {
				_, err = tx.ExecContext(ctx, `UPDATE server_health SET build = '', refresh_capable = FALSE, item_files = FALSE,
					refresh_status = 'unproven', item_files_status = 'unproven', probe_title_id = '' WHERE connection_id = ?`, c.ID)
			}
		}
	}
	if err != nil {
		return Connection{}, err
	}
	for _, library := range c.Libraries {
		paths, e := json.Marshal(library.Paths)
		if e != nil {
			return Connection{}, e
		}
		selected := false
		for _, id := range c.SelectedLibraries {
			selected = selected || id == library.ID
		}
		if _, err = tx.ExecContext(ctx, `INSERT INTO connection_libraries (connection_id, id, name, paths, selected, type) VALUES (?, ?, ?, ?, ?, ?)
		 ON CONFLICT(connection_id, id) DO UPDATE SET name=excluded.name, paths=excluded.paths, selected=excluded.selected, type=excluded.type`, c.ID, library.ID, library.Name, string(paths), selected, library.Type); err != nil {
			return Connection{}, err
		}
	}
	// Keep observations for unchanged libraries. Deleting/recreating registry
	// rows would cascade valid file state away on an ordinary name edit.
	for _, previous := range previousLibraries {
		found, unchanged := false, false
		for _, current := range c.Libraries {
			if current.ID == previous.ID {
				found = true
				oldPaths, e := json.Marshal(previous.Paths)
				if e != nil {
					return Connection{}, e
				}
				newPaths, e := json.Marshal(current.Paths)
				if e != nil {
					return Connection{}, e
				}
				unchanged = string(oldPaths) == string(newPaths) && previous.Type == current.Type
			}
		}
		if !found {
			if _, err = tx.ExecContext(ctx, "DELETE FROM connection_libraries WHERE connection_id = ? AND id = ?", c.ID, previous.ID); err != nil {
				return Connection{}, err
			}
		} else if !unchanged {
			if _, err = tx.ExecContext(ctx, "DELETE FROM library_files WHERE server_id = ? AND library_id = ?", c.ID, previous.ID); err != nil {
				return Connection{}, err
			}
		}
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM library_files WHERE server_id = ? AND library_id IN (SELECT id FROM connection_libraries WHERE connection_id = ? AND selected = FALSE)`, c.ID, c.ID); err != nil {
		return Connection{}, err
	}
	if err := s.saveConnectionGroups(ctx, tx, old); err != nil {
		return Connection{}, err
	}
	saved, _, err := s.readConnectionTx(ctx, tx, c.ID, false)
	if err != nil {
		return Connection{}, err
	}
	if err := tx.Commit(); err != nil {
		return Connection{}, err
	}
	s.signalRefresh()
	return saved, nil
}

func (s *Store) resetReplacedArr(ctx context.Context, tx *sql.Tx, c Connection) error {
	var kind string
	var address []byte
	err := tx.QueryRowContext(ctx, "SELECT kind, url FROM connections WHERE id = ?", c.ID).Scan(&kind, &address)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrConnectionNotFound
	}
	if err != nil {
		return err
	}
	previousURL, err := s.openConnectionValue(address, c.ID+":url")
	if err != nil {
		return err
	}
	wasArr := kind == "radarr" || kind == "sonarr" || kind == "lidarr"
	isArr := c.Kind == "radarr" || c.Kind == "sonarr" || c.Kind == "lidarr"
	if (!wasArr && !isArr) || (kind == c.Kind && previousURL == c.URL) {
		return nil
	}
	if err := s.supersedeDispatchedApprovals(ctx, tx, c.ID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE connections SET arr_generation = arr_generation + 1 WHERE id = ?", c.ID); err != nil {
		return err
	}
	for _, query := range []string{
		"DELETE FROM arr_progress WHERE connection_id = ?",
		"DELETE FROM arr_titles WHERE connection_id = ?",
		"DELETE FROM arr_history_ids WHERE connection_id = ?",
		"DELETE FROM refresh_pending WHERE connection_id = ?",
		"DELETE FROM paused_targets WHERE connection_id = ?",
		"DELETE FROM refresh_targets WHERE connection_id = ?",
		"DELETE FROM refresh_files WHERE connection_id = ?",
		"DELETE FROM refresh_confirmations WHERE connection_id = ?",
		"DELETE FROM album_checks WHERE connection_id = ?",
		"DELETE FROM album_confirmations WHERE connection_id = ?",
		"UPDATE library_compare_gaps SET listed_before = FALSE WHERE connection_id = ?",
	} {
		if _, err := tx.ExecContext(ctx, query, c.ID); err != nil {
			return err
		}
	}
	// Saved request defaults name the replaced arr's profiles and folders.
	_, err = tx.ExecContext(ctx, "DELETE FROM settings WHERE key IN (?, ?)", "requests."+kind+"."+c.ID, "requests."+c.Kind+"."+c.ID)
	return err
}

func rollbackConnection(tx *sql.Tx, err *error) {
	if e := tx.Rollback(); e != nil && !errors.Is(e, sql.ErrTxDone) {
		*err = errors.Join(*err, e)
	}
}

func requireConnection(result sql.Result) error {
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrConnectionNotFound
	}
	return nil
}

const connectionColumns = "id, kind, name, url, profile_id, mapping_from, mapping_to, revision, credential_revision"

// Connection returns one connection's metadata without its dedicated credentials.
func (s *Store) Connection(ctx context.Context, id string) (Connection, error) {
	c, _, err := s.readConnection(ctx, id, false)
	return c, err
}

// ConnectionWithCredential gives outbound callers one committed snapshot of the
// endpoint, library selection, mapping, profile and credential. Reading these
// separately could send a rotated credential to an old endpoint during a PUT.
func (s *Store) ConnectionWithCredential(ctx context.Context, id string) (Connection, string, error) {
	return s.readConnection(ctx, id, true)
}

func (s *Store) readConnection(ctx context.Context, id string, withCredential bool) (_ Connection, _ string, err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Connection{}, "", err
	}
	defer rollbackConnection(tx, &err)
	c, credential, err := s.readConnectionTx(ctx, tx, id, withCredential)
	if err != nil {
		return Connection{}, "", err
	}
	return c, credential, tx.Commit()
}

func (s *Store) readConnectionTx(ctx context.Context, tx *sql.Tx, id string, withCredential bool) (Connection, string, error) {
	var c Connection
	var address, encrypted, webhook []byte
	err := tx.QueryRowContext(ctx, "SELECT "+connectionColumns+", arr_generation, arr_removal_revision, credential, webhook_auth FROM connections WHERE id = ?", id).
		Scan(&c.ID, &c.Kind, &c.Name, &address, &c.ProfileID, &c.Mapping.From, &c.Mapping.To, &c.Revision, &c.CredentialRevision, &c.ArrGeneration, &c.ArrRemovalRevision, &encrypted, &webhook)
	if errors.Is(err, sql.ErrNoRows) {
		return c, "", ErrConnectionNotFound
	}
	if err != nil {
		return c, "", err
	}
	c.URL, err = s.openConnectionValue(address, c.ID+":url")
	if err != nil {
		return c, "", err
	}
	var credential string
	if withCredential {
		c.WebhookRevision = sha256.Sum256(webhook)
		credential, err = s.openConnectionValue(encrypted, c.ID)
		if err != nil {
			return c, "", err
		}
	}
	pair, err := s.readWebhookCredentials(c.ID, webhook)
	if err != nil {
		return c, "", err
	}
	c.WebhookCredentialsSet = pair != nil && pair.Username != "" && pair.PasswordHash != ""
	if withCredential {
		c.Webhook = pair
	}
	if err := readLibraries(ctx, tx, &c); err != nil {
		return c, "", err
	}
	if err := errors.Join(readConnectionHealth(ctx, tx, &c), readConnectionAccount(ctx, tx, &c)); err != nil {
		return c, "", err
	}
	return c, credential, nil
}

// Connections returns connection metadata ordered by ID, without dedicated credentials.
func (s *Store) Connections(ctx context.Context) (_ []Connection, err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer rollbackConnection(tx, &err)
	all, err := s.connections(ctx, tx)
	if err != nil {
		return nil, err
	}
	return all, tx.Commit()
}

func (s *Store) connections(ctx context.Context, tx *sql.Tx) ([]Connection, error) {
	rows, err := tx.QueryContext(ctx, "SELECT "+connectionColumns+", webhook_auth, arr_generation, arr_removal_revision FROM connections ORDER BY id")
	if err != nil {
		return nil, err
	}
	all := make([]Connection, 0)
	for rows.Next() {
		var c Connection
		var address, webhook []byte
		if err := rows.Scan(&c.ID, &c.Kind, &c.Name, &address, &c.ProfileID, &c.Mapping.From, &c.Mapping.To, &c.Revision, &c.CredentialRevision, &webhook, &c.ArrGeneration, &c.ArrRemovalRevision); err != nil {
			return nil, errors.Join(err, rows.Close())
		}
		c.URL, err = s.openConnectionValue(address, c.ID+":url")
		if err != nil {
			return nil, errors.Join(err, rows.Close())
		}
		pair, err := s.readWebhookCredentials(c.ID, webhook)
		if err != nil {
			return nil, errors.Join(err, rows.Close())
		}
		c.WebhookCredentialsSet = pair != nil && pair.Username != "" && pair.PasswordHash != ""
		all = append(all, c)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, err
	}
	for i := range all {
		if err := readLibraries(ctx, tx, &all[i]); err != nil {
			return nil, err
		}
		if err := errors.Join(readConnectionHealth(ctx, tx, &all[i]), readConnectionAccount(ctx, tx, &all[i])); err != nil {
			return nil, err
		}
	}
	return all, nil
}

func (s *Store) readWebhookCredentials(id string, encrypted []byte) (*WebhookCredentials, error) {
	if len(encrypted) == 0 {
		return nil, nil
	}
	value, err := s.openConnectionValue(encrypted, id+":webhook")
	if err != nil {
		return nil, err
	}
	var pair *WebhookCredentials
	if err := json.Unmarshal([]byte(value), &pair); err != nil {
		return nil, errors.New("webhook credentials cannot be decoded")
	}
	return pair, nil
}

func readConnectionHealth(ctx context.Context, tx *sql.Tx, c *Connection) error {
	if !c.MediaServer() && c.Kind != "radarr" && c.Kind != "sonarr" {
		return nil
	}
	h, err := readServerHealth(ctx, tx, c.ID)
	if err != nil {
		return err
	}
	if (c.Kind == "radarr" || c.Kind == "sonarr") && h.Revision == "" {
		return nil
	}
	c.Health = &h
	return nil
}

func readLibraries(ctx context.Context, tx *sql.Tx, c *Connection) error {
	rows, err := tx.QueryContext(ctx, "SELECT id, name, paths, selected, type FROM connection_libraries WHERE connection_id = ? ORDER BY id", c.ID)
	if err != nil {
		return err
	}
	defer rows.Close()
	c.Libraries = make([]Library, 0)
	c.SelectedLibraries = make([]string, 0)
	for rows.Next() {
		var l Library
		var paths string
		var selected bool
		if err := rows.Scan(&l.ID, &l.Name, &paths, &selected, &l.Type); err != nil {
			return err
		}
		if err := json.Unmarshal([]byte(paths), &l.Paths); err != nil {
			return err
		}
		c.Libraries = append(c.Libraries, l)
		if selected {
			c.SelectedLibraries = append(c.SelectedLibraries, l.ID)
		}
	}
	return rows.Err()
}

func (s *Store) openConnectionValue(encrypted []byte, aad string) (string, error) {
	plaintext, err := s.credentials.Open(nil, nil, encrypted, []byte(aad))
	if err != nil {
		return "", errors.New("connection secret cannot be decrypted")
	}
	return string(plaintext), nil
}

// ConnectionCredential is for outbound clients only. Never serialize or log it.
// Call ConnectionWithCredential when the endpoint is also needed.
func (s *Store) ConnectionCredential(ctx context.Context, id string) (string, error) {
	_, credential, err := s.ConnectionWithCredential(ctx, id)
	return credential, err
}

// DeleteConnection removes a connection and signals refresh work. Foreign-key
// cascades remove library metadata and dependent media-server state.
func (s *Store) DeleteConnection(ctx context.Context, id string) (err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer rollbackConnection(tx, &err)
	old, err := s.groupSettings(ctx, tx)
	if err != nil {
		return err
	}
	if err := s.supersedeDispatchedApprovals(ctx, tx, id); err != nil {
		return err
	}
	result, err := tx.ExecContext(ctx, "DELETE FROM connections WHERE id = ?", id)
	if err != nil {
		return err
	}
	if err := requireConnection(result); err != nil {
		return err
	}
	if err := s.saveConnectionGroups(ctx, tx, old); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.signalRefresh()
	return nil
}
