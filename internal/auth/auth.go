// SPDX-License-Identifier: GPL-2.0-or-later

// Package auth owns local credentials, integration keys, and persisted sessions.
package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/alexedwards/scs/v2"
	"github.com/go-chi/chi/v5"
	"github.com/rs/zerolog"

	"github.com/curatebrr/curatebrr/internal/store"
)

// Service keeps authentication details out of the application router. Its private
// method restricts direct implementations to this package; the architecture test
// also detects implementations introduced through embedding elsewhere.
type Service interface {
	Middleware(http.Handler) http.Handler
	RequireOwner(http.Handler) http.Handler
	RequireRequester(http.Handler) http.Handler
	RequesterSignOut(http.ResponseWriter, *http.Request)
	PasswordWork(http.Handler) http.Handler
	RunProfileCleanup(context.Context, <-chan time.Time)
	CancelCleanup()
	WaitForCleanup()
	PublicRoutes() chi.Router
	ProtectedRoutes() chi.Router
	seal()
}

type service struct {
	db                *store.Store
	sessions          *scs.SessionManager
	secure            bool
	hashPassword      func(string) string
	verifyPassword    func(string, string) bool
	dummyPasswordHash string
	publicURL         string
	passwordWork      chan struct{}
	transport         http.RoundTripper
	starts            starts
	profileStarts     starts
	providerMu        sync.Mutex
	providerSaves     map[string]*http.Request
	attempts          attempts
	log               zerolog.Logger
	now               func() time.Time
	cleanupBackoff    []time.Duration
	cleanups          sync.WaitGroup
	cleanupCtx        context.Context
	cancelCleanup     context.CancelFunc
}

var _ Service = (*service)(nil)

type userContextKey struct{}

// CurrentUserID returns the identity already established by RequireOwner or RequireRequester. It never
// reads caller-supplied ownership fields.
func CurrentUserID(ctx context.Context) string {
	user, _ := ctx.Value(userContextKey{}).(store.User)
	return user.ID
}

// IsOwner reports whether RequireOwner established an owner for this request.
func IsOwner(ctx context.Context) bool {
	user, _ := ctx.Value(userContextKey{}).(store.User)
	return user.IsOwner()
}

// Option configures the sign-in layer without exposing its implementation.
type Option func(*service)

// WithCookiePath scopes session creation and removal to the configured app.
func WithCookiePath(path string) Option {
	return func(s *service) { s.sessions.Cookie.Path = path }
}

// WithPublicURL sets the browser origin when TLS terminates at a reverse proxy.
// The server configuration validates this URL before constructing the service.
func WithPublicURL(publicURL string) Option {
	return func(s *service) { s.publicURL = publicURL }
}

// New keeps sessions in db. secureCookie sends the session cookie only over HTTPS.
func New(db *store.Store, secureCookie bool, options ...Option) Service {
	sessions := scs.New()
	sessions.Store = db
	sessions.HashTokenInStore = true
	sessions.Cookie.Name = "curatebrr_session"
	sessions.Cookie.HttpOnly = true
	sessions.Cookie.SameSite = http.SameSiteLaxMode
	sessions.Cookie.Secure = secureCookie
	sessions.ErrorFunc = func(w http.ResponseWriter, _ *http.Request, _ error) {
		failure(w, http.StatusInternalServerError, "Session storage unavailable")
	}
	s := &service{
		db: db, sessions: sessions, secure: secureCookie,
		hashPassword: hashPassword, verifyPassword: verifyPassword,
		dummyPasswordHash: dummyPasswordHash(),
		passwordWork:      make(chan struct{}, maxPasswordWork),
		transport:         http.DefaultTransport,
		log:               zerolog.Nop(),
		now:               time.Now,
		cleanupBackoff:    []time.Duration{time.Second, 2 * time.Second, 4 * time.Second},
	}
	// Cleanup outlives a browser disconnect, but not application shutdown.
	s.cleanupCtx, s.cancelCleanup = context.WithCancel(context.Background())
	for _, option := range options {
		option(s)
	}
	return s
}

func (*service) seal() {}

type streamCheckKey struct{}

// OwnerStreamCurrent rechecks the original credentials before each event.
func OwnerStreamCurrent(ctx context.Context) bool {
	check, ok := ctx.Value(streamCheckKey{}).(func() bool)
	return ok && check()
}

func (s *service) streamCheck(r *http.Request) func() bool {
	return func() bool {
		if r.Header.Get("X-API-Key") != "" {
			return s.hasOwnerKey(r)
		}
		cookie, err := r.Cookie(s.sessions.Cookie.Name)
		if err != nil {
			return false
		}
		ctx, err := s.sessions.Load(r.Context(), cookie.Value)
		if err != nil {
			return false
		}
		user, err := s.authenticate(r.WithContext(ctx))
		return err == nil && user.IsOwner()
	}
}

func (s *service) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/auth/") || strings.HasPrefix(r.URL.Path, "/api/") {
			w.Header().Set("Cache-Control", "no-store")
		}
		if strings.HasPrefix(r.URL.Path, "/auth/") && unsafeMethod(r.Method) && !s.sameOrigin(r) && !s.hasOwnerKey(r) {
			failure(w, http.StatusForbidden, "Cross-origin request refused")
			return
		}
		if r.URL.Path == "/api/events" {
			r = r.WithContext(context.WithValue(r.Context(), streamCheckKey{}, s.streamCheck(r)))
		}
		s.sessions.LoadAndSave(next).ServeHTTP(w, r.WithContext(store.TrackSession(r.Context())))
	})
}

func (s *service) hasOwnerKey(r *http.Request) bool {
	key := r.Header.Get("X-API-Key")
	if key == "" {
		return false
	}
	user, err := s.db.UserByAPIKeyHash(r.Context(), keyHash(key))
	return err == nil && user.IsOwner()
}

func (s *service) sameOrigin(r *http.Request) bool {
	if r.Header.Get("Sec-Fetch-Site") == "cross-site" {
		return false
	}
	origin := r.Header.Get("Origin")
	if origin == "" {
		return true
	}
	host := r.Host
	scheme := "http"
	if s.secure || r.TLS != nil {
		scheme = "https"
	}
	if s.publicURL != "" {
		public, err := url.Parse(s.publicURL)
		if err != nil || public.Host == "" || (public.Scheme != "http" && public.Scheme != "https") {
			return false
		}
		host, scheme = public.Host, public.Scheme
	}
	u, err := url.Parse(origin)
	if err != nil || u.User != nil || u.Host != host || u.Path != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return false
	}
	return u.Scheme == scheme
}

func (s *service) RequireOwner(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, err := s.authenticate(r)
		if errors.Is(err, store.ErrUserNotFound) {
			failure(w, http.StatusUnauthorized, "Sign in required")
			return
		}
		if err != nil {
			failure(w, http.StatusInternalServerError, "Authentication unavailable")
			return
		}
		if !user.IsOwner() {
			failure(w, http.StatusForbidden, "Owner access required")
			return
		}
		if unsafeMethod(r.Method) && r.Header.Get("X-API-Key") == "" && !s.sameOrigin(r) {
			failure(w, http.StatusForbidden, "Cross-origin request refused")
			return
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), userContextKey{}, user)))
	})
}

func unsafeMethod(method string) bool {
	return method != http.MethodGet && method != http.MethodHead && method != http.MethodOptions
}

func (s *service) authenticate(r *http.Request) (store.User, error) {
	if key := r.Header.Get("X-API-Key"); key != "" {
		return s.db.UserByAPIKeyHash(r.Context(), keyHash(key))
	}
	id := s.sessions.GetString(r.Context(), "userID")
	if id == "" {
		return store.User{}, store.ErrUserNotFound
	}
	user, err := s.db.UserByID(r.Context(), id)
	if err != nil {
		return store.User{}, err
	}
	epoch := s.sessions.Get(r.Context(), requesterEpochKey)
	if user.Role == store.RoleRequester {
		if !user.Permissions.Enabled || epoch != user.RequesterEpoch {
			return store.User{}, store.ErrUserNotFound
		}
	} else if epoch != nil {
		return store.User{}, store.ErrUserNotFound
	}
	return user, nil
}

func (s *service) PublicRoutes() chi.Router {
	r := chi.NewRouter()
	r.Get("/status", s.status)
	r.Post("/setup", s.setup)
	r.Post("/sign-in", s.signIn)
	s.signInRoutes(r)
	s.profileRoutes(r)
	return r
}

func (s *service) ProtectedRoutes() chi.Router {
	r := chi.NewRouter()
	r.Get("/me", func(w http.ResponseWriter, r *http.Request) {
		user := r.Context().Value(userContextKey{}).(store.User)
		s.ownerResponse(w, r, map[string]any{"username": user.Username, "apiKeySet": user.APIKeySet})
	})
	r.Post("/api-key", s.rotateKey)
	r.Post("/sign-out", s.signOut)
	r.Get("/requesters", s.listRequesters)
	r.Post("/requesters", s.createRequester)
	r.Put("/requesters/{id}", s.updateRequester)
	s.accountRoutes(r)
	return r
}

func (s *service) status(w http.ResponseWriter, r *http.Request) {
	exists, err := s.db.HasUsers(r.Context())
	if err != nil {
		failure(w, http.StatusInternalServerError, "Setup status unavailable")
		return
	}
	user, err := s.authenticate(r)
	if err != nil && !errors.Is(err, store.ErrUserNotFound) {
		failure(w, http.StatusInternalServerError, "Authentication unavailable")
		return
	}
	if err == nil && user.Role == store.RoleRequester && s.requesterBrowser(r) {
		access, err := s.db.OutsideSources(r.Context())
		if err != nil {
			failure(w, http.StatusInternalServerError, "Screen settings unavailable")
			return
		}
		if value := access.BrowserSources(true); value != "" {
			w.Header().Set("Curatebrr-Sources", value)
		}
		respond(w, http.StatusOK, map[string]any{
			"authenticated": true, "setupRequired": false,
			"requester": map[string]any{"username": user.Username, "movies": user.Permissions.Movies, "tv": user.Permissions.TV},
		})
		return
	}
	if err == nil && user.IsOwner() {
		s.ownerResponse(w, r, map[string]any{"setupRequired": !exists, "authenticated": true})
		return
	}
	respond(w, http.StatusOK, map[string]bool{"setupRequired": !exists, "authenticated": false})
}

func (s *service) ownerResponse(w http.ResponseWriter, r *http.Request, body map[string]any) {
	view, err := s.db.OwnerGroups(r.Context())
	if err != nil {
		failure(w, http.StatusInternalServerError, "Group settings unavailable")
		return
	}
	body["groups"] = view
	w.Header().Set("Curatebrr-Sources", view.BrowserSources())
	respond(w, http.StatusOK, body)
}

type credentials struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

const maxCredentialBodyBytes = 16 * 1024

func decodeJSON(w http.ResponseWriter, r *http.Request, target any, invalid string) bool {
	r.Body = http.MaxBytesReader(w, r.Body, maxCredentialBodyBytes)
	contentType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || contentType != "application/json" {
		failure(w, http.StatusUnsupportedMediaType, "Use application/json")
		return false
	}
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		failure(w, http.StatusBadRequest, invalid)
		return false
	}
	var extra json.RawMessage
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		failure(w, http.StatusBadRequest, invalid)
		return false
	}
	return true
}

func decodeCredentials(w http.ResponseWriter, r *http.Request) (credentials, bool) {
	var input credentials
	if !decodeJSON(w, r, &input, "Invalid credentials request") {
		return credentials{}, false
	}
	input.Username = strings.TrimSpace(input.Username)
	if input.Username == "" {
		failure(w, http.StatusBadRequest, "Username and password are required")
		return credentials{}, false
	}
	return input, true
}

func validNewPassword(w http.ResponseWriter, password string) bool {
	if utf8.RuneCountInString(password) < 12 {
		failure(w, http.StatusBadRequest, "Password must contain at least 12 characters")
		return false
	}
	return true
}

func (s *service) setup(w http.ResponseWriter, r *http.Request) {
	exists, err := s.db.HasUsers(r.Context())
	if err != nil {
		failure(w, http.StatusInternalServerError, "Setup unavailable")
		return
	}
	if exists {
		failure(w, http.StatusConflict, "Setup already completed")
		return
	}
	input, ok := decodeCredentials(w, r)
	if !ok {
		return
	}
	if !validNewPassword(w, input.Password) {
		return
	}
	if !s.beginPasswordWork(w) {
		return
	}
	defer func() { <-s.passwordWork }()
	hash := s.hashPassword(input.Password)
	user, err := s.db.CreateOwner(r.Context(), rand.Text(), input.Username, hash)
	if errors.Is(err, store.ErrSetupClosed) {
		failure(w, http.StatusConflict, "Setup already completed")
		return
	}
	if err != nil {
		failure(w, http.StatusInternalServerError, "Owner creation failed")
		return
	}
	s.startSession(w, r, user, http.StatusCreated)
}

func (s *service) signIn(w http.ResponseWriter, r *http.Request) {
	input, ok := decodeCredentials(w, r)
	if !ok {
		return
	}
	if input.Password == "" {
		failure(w, http.StatusBadRequest, "Username and password are required")
		return
	}
	if !s.beginPasswordWork(w) {
		return
	}
	defer func() { <-s.passwordWork }()
	user, err := s.db.UserByUsername(r.Context(), input.Username)
	if errors.Is(err, store.ErrUserNotFound) {
		// Match the password work for a known username without accepting the
		// dummy password, even if verification happens to succeed.
		s.verifyPassword(input.Password, s.dummyPasswordHash)
		failure(w, http.StatusUnauthorized, "Invalid username or password")
		return
	}
	if err != nil {
		failure(w, http.StatusInternalServerError, "Sign-in unavailable")
		return
	}
	if !s.verifyPassword(input.Password, user.PasswordHash) {
		failure(w, http.StatusUnauthorized, "Invalid username or password")
		return
	}
	if user.Role == store.RoleRequester {
		if !user.Permissions.Enabled || !s.requesterBrowser(r) {
			failure(w, http.StatusForbidden, "Requester access required")
			return
		}
		s.replaceSession(w, r, user, http.StatusOK)
		return
	}
	s.startSession(w, r, user, http.StatusOK)
}

func (s *service) startSession(w http.ResponseWriter, r *http.Request, user store.User, status int) {
	if !user.IsOwner() {
		failure(w, http.StatusForbidden, "Owner access required")
		return
	}
	s.replaceSession(w, r, user, status)
}

// signedInLifetime is how long a browser stays signed in, counted from sign-in. Signed-out
// sessions that only hold a pending approval keep the scs default of one day.
const signedInLifetime = 30 * 24 * time.Hour

func (s *service) replaceSession(w http.ResponseWriter, r *http.Request, user store.User, status int) {
	s.endAttempt(r)
	previous := s.sessions.Token(r.Context())
	if err := s.sessions.Clear(r.Context()); err != nil {
		failure(w, http.StatusInternalServerError, "Session creation failed")
		return
	}
	if err := s.sessions.RenewToken(r.Context()); err != nil {
		failure(w, http.StatusInternalServerError, "Session creation failed")
		return
	}
	s.sessions.SetDeadline(r.Context(), s.now().Add(signedInLifetime).UTC())
	s.sessions.Put(r.Context(), "userID", user.ID)
	if user.Role == store.RoleRequester {
		s.sessions.Put(r.Context(), requesterEpochKey, user.RequesterEpoch)
	}
	if previous != "" {
		s.db.NotifyUI()
	}
	respond(w, status, map[string]string{"username": user.Username})
}

func (s *service) signOut(w http.ResponseWriter, r *http.Request) {
	live := s.attempts.remove(s.sessions.GetString(r.Context(), attemptKey))
	err := s.sessions.Destroy(r.Context())
	if live != nil && live.Kind == "silo" {
		ended := live.attempt
		s.cleanups.Go(func() { s.withdraw(ended) })
	}
	if err != nil {
		failure(w, http.StatusInternalServerError, "Sign-out failed")
		return
	}
	s.db.NotifyUI()
	w.WriteHeader(http.StatusNoContent)
}

func (s *service) rotateKey(w http.ResponseWriter, r *http.Request) {
	user := r.Context().Value(userContextKey{}).(store.User)
	key := rand.Text()
	if err := s.db.RotateAPIKey(r.Context(), user.ID, keyHash(key)); err != nil {
		failure(w, http.StatusInternalServerError, "API key generation failed")
		return
	}
	s.db.NotifyUI()
	respond(w, http.StatusOK, map[string]string{"key": key})
}

func keyHash(key string) string {
	hash := sha256.Sum256([]byte(key))
	return hex.EncodeToString(hash[:])
}

func failure(w http.ResponseWriter, status int, message string) {
	respond(w, status, map[string]string{"error": message})
}

func respond(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	// Encoding only fixed-shape strings and booleans cannot fail before writing;
	// transport errors after headers are handled by the HTTP server.
	_ = json.NewEncoder(w).Encode(value)
}
