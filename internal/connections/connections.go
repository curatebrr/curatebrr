// SPDX-License-Identifier: GPL-2.0-or-later

package connections

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/rs/zerolog"

	"github.com/curatebrr/curatebrr/internal/auth"
	"github.com/curatebrr/curatebrr/internal/emby"
	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/jellyfin"
	"github.com/curatebrr/curatebrr/internal/plex"
	"github.com/curatebrr/curatebrr/internal/silo"
	"github.com/curatebrr/curatebrr/internal/store"
)

// Remote is the minimum client contract needed by the registry.
type Remote interface {
	Libraries(context.Context, store.Connection, string) ([]store.Library, error)
	Test(context.Context, store.Connection, string, Probe) (bool, error)
}

// Probe optionally identifies a title for a read-only connection test.
type Probe struct {
	Path    string `json:"path"`
	TitleID string `json:"titleId"`
}

// Service owns connection configuration and upstream discovery.
type Service struct {
	db          *store.Store
	remote      Remote
	log         zerolog.Logger
	arrAdded    func(string)
	serverSaved func()
	health      Health
	publicURL   string
	plexMu      sync.Mutex
	plexGrants  map[plex.PIN]*plexGrant
}

// Health observes API reachability without changing the registry's saved data.
type Health interface {
	Probe(context.Context, store.Connection, string) error
	Observe(context.Context, store.Connection, error) error
}

// WithHealth records media-server health after connection probes.
func WithHealth(health Health) Option {
	return func(s *Service) { s.health = health }
}

// WithPublicURL supplies the application URL for inbound arr webhook URLs.
func WithPublicURL(publicURL string) Option {
	return func(s *Service) { s.publicURL = strings.TrimRight(publicURL, "/") }
}

// Option configures connection side effects.
type Option func(*Service)

// WithArrAdded starts a current-library import after a new or replacement arr source
// is committed.
func WithArrAdded(notify func(string)) Option {
	return func(s *Service) { s.arrAdded = notify }
}

// WithServerSaved wakes the state-only first compare after registry commit.
func WithServerSaved(notify func()) Option {
	return func(s *Service) { s.serverSaved = notify }
}

// New uses the native HTTP clients unless a Remote is supplied.
func New(db *store.Store, remote Remote, log zerolog.Logger, options ...Option) *Service {
	if remote == nil {
		const timeout = 15 * time.Second
		remote = HTTPRemote{SiloTimeout: timeout, PlexTimeout: timeout, JellyfinTimeout: timeout, EmbyTimeout: timeout, Log: log}
	}
	s := &Service{db: db, remote: remote, log: log}
	for _, option := range options {
		option(s)
	}
	return s
}

type input struct {
	Uses              *groups.Uses       `json:"uses"`
	GroupVersion      *string            `json:"groupVersion"`
	Kind              string             `json:"kind"`
	Name              string             `json:"name"`
	URL               string             `json:"url"`
	ProfileID         string             `json:"profileId"`
	Mapping           *store.PathMapping `json:"pathMapping"`
	SelectedLibraries []string           `json:"selectedLibraries"`
	Credential        *string            `json:"credential"`
	Login             *loginInput        `json:"login"`
	WebhookUsername   *string            `json:"webhookUsername"`
	WebhookPassword   *string            `json:"webhookPassword"`
	PlexPIN           *plex.PIN          `json:"plexPin"`
	plexGrant         *plexGrant
}

// Routes exposes connection metadata and write-only credential updates.
func (s *Service) Routes() chi.Router {
	r := chi.NewRouter()
	r.Get("/", s.list)
	r.Post("/", s.save)
	r.Post("/libraries", s.libraries)
	r.Post("/profiles", s.profiles)
	r.Post("/plex/pins", s.startPlexPIN)
	r.Post("/sign-in", s.checkLogin)
	r.Post("/{id}/sign-in", s.checkLogin)
	r.Get("/{id}", s.get)
	r.Post("/{id}/libraries", s.libraries)
	r.Post("/{id}/profiles", s.profiles)
	r.Put("/{id}", s.save)
	r.Delete("/{id}", s.remove)
	r.Post("/{id}/test", s.test)
	return r
}

func decode(w http.ResponseWriter, r *http.Request, input any) bool {
	contentType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || contentType != "application/json" {
		fail(w, http.StatusUnsupportedMediaType, "Use application/json")
		return false
	}
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(input); err != nil {
		fail(w, http.StatusBadRequest, "Invalid connection request")
		return false
	}
	var extra json.RawMessage
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		fail(w, http.StatusBadRequest, "Invalid connection request")
		return false
	}
	return true
}

func connectionInput(w http.ResponseWriter, r *http.Request) (input, bool) {
	var in input
	if !decode(w, r, &in) {
		return in, false
	}
	if !slices.Contains([]string{"plex", "silo", "jellyfin", "emby", "radarr", "sonarr", "lidarr", "discord", "tautulli"}, in.Kind) {
		fail(w, http.StatusBadRequest, "Unknown connection kind")
		return in, false
	}
	if in.Uses != nil && !in.Uses.ValidFor(in.Kind) {
		fail(w, http.StatusBadRequest, "Invalid connection use")
		return in, false
	}
	return in, true
}

func (s *Service) prepareMetadata(w http.ResponseWriter, r *http.Request, in input, id string) (store.Connection, string, bool, bool) {
	c := store.Connection{ID: id, Uses: in.Uses, GroupVersion: in.GroupVersion, Kind: in.Kind, Name: in.Name, URL: in.URL, ProfileID: in.ProfileID,
		Libraries: []store.Library{}, SelectedLibraries: []string{}}
	if in.Mapping != nil {
		c.Mapping = *in.Mapping
	}
	if c.FileRefreshServer() && c.ProfileID != "" {
		fail(w, http.StatusBadRequest, "This server does not support profile selection")
		return c, "", false, false
	}
	credential := ""
	backfill := id == ""
	if id != "" {
		stored, savedCredential, err := s.db.ConnectionWithCredential(r.Context(), id)
		if err != nil {
			s.storeError(w, err)
			return c, "", false, false
		}
		if in.Credential == nil && !c.AcceptsSavedCredential(stored.Kind, stored.URL) {
			fail(w, http.StatusBadRequest, "Enter the credential again when changing the server or its URL")
			return c, "", false, false
		}
		if stored.Kind == "discord" && c.Kind == "discord" {
			if c.URL == "" {
				c.URL = stored.URL
			}
		} else if in.Credential == nil && !sameOrigin(stored.URL, c.URL) {
			fail(w, http.StatusBadRequest, "Enter the credential again when changing the server address")
			return c, "", false, false
		}
		c.CredentialRevision = stored.CredentialRevision
		credential = savedCredential
		if in.WebhookUsername != nil || in.WebhookPassword != nil {
			c.Webhook = stored.Webhook
			c.WebhookRevision = stored.WebhookRevision
		}
		backfill = stored.Kind != c.Kind || stored.URL != c.URL
	}
	if in.Credential != nil {
		credential = *in.Credential
	}
	if c.Kind == "emby" && strings.TrimSpace(credential) == "" {
		fail(w, http.StatusBadRequest, "Enter an Emby profile ID and access token")
		return c, "", false, false
	}
	if c.Kind == "jellyfin" && strings.TrimSpace(credential) == "" {
		fail(w, http.StatusBadRequest, "Enter a Jellyfin access token")
		return c, "", false, false
	}
	if (c.Kind == "radarr" || c.Kind == "sonarr" || c.Kind == "lidarr") && (in.WebhookUsername != nil || in.WebhookPassword != nil) {
		if in.WebhookUsername != nil && in.WebhookPassword != nil && strings.TrimSpace(*in.WebhookUsername) == "" && *in.WebhookPassword == "" {
			// An explicit empty pair clears; omitted fields retain saved values.
			c.Webhook = &store.WebhookCredentials{}
		} else {
			if c.Webhook == nil {
				c.Webhook = &store.WebhookCredentials{}
			}
			if in.WebhookUsername != nil {
				c.Webhook.Username = *in.WebhookUsername
			}
			if strings.TrimSpace(c.Webhook.Username) == "" || (in.WebhookPassword != nil && *in.WebhookPassword == "") || (in.WebhookPassword == nil && c.Webhook.PasswordHash == "") {
				fail(w, http.StatusBadRequest, "Webhook credentials require a non-empty username and password")
				return c, "", false, false
			}
			if in.WebhookPassword != nil {
				c.Webhook.PasswordHash = auth.HashPassword(*in.WebhookPassword)
			}
		}
	}
	return c, credential, backfill, true
}

func (s *Service) prepare(w http.ResponseWriter, r *http.Request, in input, id string) (store.Connection, string, bool, bool) {
	c, credential, backfill, ok := s.prepareMetadata(w, r, in, id)
	if !ok {
		return c, "", false, false
	}
	if c.MediaServer() {
		libraries, err := s.remote.Libraries(r.Context(), c, credential)
		if err != nil {
			s.activity("libraries", c, err)
			failRemote(w, err, "Media server libraries unavailable")
			return c, "", false, false
		}
		c.Libraries = libraries
		for _, id := range in.SelectedLibraries {
			if !slices.ContainsFunc(libraries, func(l store.Library) bool { return l.ID == id }) {
				fail(w, http.StatusBadRequest, "Select libraries listed by the media server")
				return c, "", false, false
			}
			if !slices.Contains(c.SelectedLibraries, id) {
				c.SelectedLibraries = append(c.SelectedLibraries, id)
			}
		}
	}
	return c, credential, backfill, true
}

func sameOrigin(a, b string) bool {
	left, err := url.Parse(a)
	if err != nil {
		return false
	}
	right, err := url.Parse(b)
	if err != nil {
		return false
	}
	return left.Hostname() != "" && strings.EqualFold(left.Scheme, right.Scheme) &&
		strings.EqualFold(left.Hostname(), right.Hostname()) && effectivePort(left) == effectivePort(right)
}

func effectivePort(address *url.URL) string {
	if port := address.Port(); port != "" {
		return port
	}
	if strings.EqualFold(address.Scheme, "https") {
		return "443"
	}
	if strings.EqualFold(address.Scheme, "http") {
		return "80"
	}
	return ""
}

func (s *Service) libraries(w http.ResponseWriter, r *http.Request) {
	in, ok := s.readInput(w, r)
	if !ok {
		return
	}
	login := s.temporary(w, r, in)
	defer login.end()
	w = login
	c, _, _, ok := s.prepare(w, r, in, chi.URLParam(r, "id"))
	if !ok {
		return
	}
	respond(w, http.StatusOK, c.Libraries)
}

func (s *Service) save(w http.ResponseWriter, r *http.Request) {
	in, ok := s.readInput(w, r)
	if !ok {
		return
	}
	login := s.temporary(w, r, in)
	defer login.end()
	w = login
	id := chi.URLParam(r, "id")
	c, credential, backfill, ok := s.prepare(w, r, in, id)
	if !ok {
		return
	}
	if in.Login != nil {
		account, ok := s.readAccount(w, r, c, credential)
		if !ok {
			return
		}
		c.Account = &account
	}
	var old store.Connection
	var oldCredential string
	var err error
	if id != "" && in.Credential != nil {
		if old, oldCredential, err = s.db.ConnectionWithCredential(r.Context(), id); err != nil {
			s.storeError(w, err)
			return
		}
	}
	status := http.StatusOK
	switch {
	case id == "":
		c, err = s.db.CreateConnection(r.Context(), c, credential)
		status = http.StatusCreated
	case in.Mapping == nil:
		c, err = s.db.UpdateConnectionKeepingMapping(r.Context(), c, in.Credential)
	default:
		c, err = s.db.UpdateConnection(r.Context(), c, in.Credential)
	}
	if err != nil {
		s.storeError(w, err)
		return
	}
	login.keep()
	if oldCredential != credential {
		s.signOut(w, r, old, oldCredential)
	}
	s.consumePlexGrant(in)
	s.activity("save", c, nil)
	rt, err := s.db.Runtime(r.Context())
	if err != nil {
		s.storeError(w, err)
		return
	}
	if s.health != nil && c.MediaServer() && rt.Active(c.ID) {
		if err := s.health.Probe(r.Context(), c, credential); err != nil {
			s.log.Warn().Str("connectionId", c.ID).Msg("Media server probe failed")
		}
		current, err := s.db.Connection(r.Context(), c.ID)
		if err != nil {
			s.log.Warn().Str("connectionId", c.ID).Msg("Could not read health after connection save")
		} else if current.CredentialRevision == c.CredentialRevision {
			c.Health, c.Account = current.Health, current.Account
		}
	}
	if rt.Active(c.ID) && backfill && s.arrAdded != nil && (c.Kind == "radarr" || c.Kind == "sonarr") {
		s.arrAdded(c.ID)
	}
	if rt.Active(c.ID) && (c.Kind == "plex" || c.Kind == "silo") && s.serverSaved != nil {
		s.serverSaved()
	}
	if value := rt.OutsideSources().BrowserSources(false); value != "" {
		w.Header().Set("Curatebrr-Sources", value)
	}
	respond(w, status, s.connectionMetadata(c))
}

func (s *Service) list(w http.ResponseWriter, r *http.Request) {
	all, err := s.db.Connections(r.Context())
	if err != nil {
		s.storeError(w, err)
		return
	}
	for i := range all {
		all[i] = s.connectionMetadata(all[i])
	}
	respond(w, http.StatusOK, all)
}

func (s *Service) get(w http.ResponseWriter, r *http.Request) {
	c, err := s.db.Connection(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		s.storeError(w, err)
		return
	}
	respond(w, http.StatusOK, s.connectionMetadata(c))
}

func (s *Service) connectionMetadata(c store.Connection) store.Connection {
	if s.publicURL != "" && (c.Kind == "radarr" || c.Kind == "sonarr" || c.Kind == "lidarr") {
		c.WebhookURL = s.publicURL + "/webhooks/arr/" + url.PathEscape(c.ID)
	}
	return c
}

func (s *Service) remove(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	old, credential, err := s.db.ConnectionWithCredential(r.Context(), id)
	if err != nil && !errors.Is(err, store.ErrConnectionNotFound) {
		s.log.Warn().Str("connectionId", id).Msg("Removing a connection whose saved login cannot be read")
	}
	if err := s.db.DeleteConnection(r.Context(), id); err != nil {
		s.storeError(w, err)
		return
	}
	s.signOut(w, r, old, credential)
	s.activity("delete", store.Connection{ID: id}, nil)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Service) test(w http.ResponseWriter, r *http.Request) {
	var probe Probe
	if !decode(w, r, &probe) {
		return
	}
	id := chi.URLParam(r, "id")
	c, credential, err := s.db.ConnectionWithCredential(r.Context(), id)
	if err != nil {
		s.storeError(w, err)
		return
	}
	if probe.Path != "" {
		probe.Path = MappedPath(c.Mapping, probe.Path)
	}
	var resolved bool
	if s.health != nil && (c.FileRefreshServer() || (c.Kind == "silo" && probe.TitleID == "")) {
		// Probe already records its health observation. Using it directly also
		// validates the chosen profile without a second system-info request.
		err = s.health.Probe(r.Context(), c, credential)
	} else {
		resolved, err = s.remote.Test(r.Context(), c, credential, probe)
		if s.health != nil && c.MediaServer() {
			if observeErr := s.health.Observe(r.Context(), c, err); observeErr != nil {
				s.storeError(w, observeErr)
				return
			}
			if err == nil && c.Kind == "silo" {
				if probeErr := s.health.Probe(r.Context(), c, credential); probeErr != nil {
					s.activity("test", c, probeErr)
					failRemote(w, probeErr, "Connection probe failed")
					return
				}
			}
		}
	}
	if c.FileRefreshServer() {
		current, readErr := s.db.Connection(r.Context(), id)
		if readErr != nil {
			s.storeError(w, readErr)
			return
		}
		if current.CredentialRevision != c.CredentialRevision {
			s.storeError(w, store.ErrConnectionChanged)
			return
		}
	}
	s.activity("test", c, err)
	if err != nil {
		failRemote(w, err, "Connection test failed")
		return
	}
	respond(w, http.StatusOK, struct {
		OK       bool `json:"ok"`
		Resolved bool `json:"resolved"`
	}{OK: true, Resolved: resolved})
}

func (s *Service) activity(action string, c store.Connection, err error) {
	event := s.log.Info().Str("connectionId", c.ID).Str("action", action).Bool("ok", err == nil)
	var siloErr *silo.Error
	if errors.As(err, &siloErr) {
		event.Str("error", siloErr.Error())
	}
	event.Msg("Connection activity")
}

func failRemote(w http.ResponseWriter, err error, fallback string) {
	if errors.Is(err, emby.ErrCredential) {
		fail(w, http.StatusBadRequest, "Enter the Emby profile ID and access token as profileID:token")
		return
	}
	if emby.AccessDenied(err) {
		respond(w, http.StatusBadGateway, map[string]string{"code": "emby_access_denied", "error": "Emby denied access. Check the profile’s permissions or sign in again."})
		return
	}
	if jellyfin.AccessDenied(err) {
		respond(w, http.StatusBadGateway, map[string]string{"code": "jellyfin_access_denied", "error": "Jellyfin denied access. Check the profile’s permissions or sign in again."})
		return
	}
	var siloErr *silo.Error
	if errors.As(err, &siloErr) {
		respond(w, http.StatusBadGateway, map[string]string{"code": "silo_request_failed", "error": siloErr.Error()})
		return
	}
	fail(w, http.StatusBadGateway, fallback)
}

func (s *Service) storeError(w http.ResponseWriter, err error) {
	if errors.Is(err, store.ErrConnectionChanged) || errors.Is(err, store.ErrGroupsChanged) {
		fail(w, http.StatusConflict, "Connection changed, reload and try again")
		return
	}
	if errors.Is(err, store.ErrConnectionNotFound) {
		fail(w, http.StatusNotFound, "Connection not found")
		return
	}
	fail(w, http.StatusInternalServerError, "Connection storage unavailable")
}

func fail(w http.ResponseWriter, status int, message string) {
	respond(w, status, map[string]string{"error": message})
}

func respond(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}
