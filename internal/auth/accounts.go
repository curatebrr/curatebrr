// SPDX-License-Identifier: GPL-2.0-or-later

package auth

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/rs/zerolog"

	"github.com/curatebrr/curatebrr/internal/plex"
	"github.com/curatebrr/curatebrr/internal/silo"
	"github.com/curatebrr/curatebrr/internal/store"
)

const (
	signIn = "sign-in"
	link   = "link"

	attemptKey = "accountAttempt"
	choiceKey  = "siloChoice"

	accountTimeout   = 15 * time.Second
	plexPollInterval = 2 * time.Second
	// Signed-out sign-in starts reach plex.tv or Silo for anyone, so they share this budget.
	maxSignInStarts = 10
	startWindow     = time.Minute
)

// signInKinds are the accounts that can sign in to curatebrr once linked.
var signInKinds = []string{"plex"}

// attempt is one sign-in to Plex (a plex.tv PIN) or Silo (device pairing approved in Silo)
// in progress, for signing in to curatebrr or for linking the account to UserID. Only the
// browser session that started it holds its id, and it ends when plex.tv or Silo says.
type attempt struct {
	Purpose    string
	Kind       string
	UserID     string
	PIN        plex.PIN
	DeviceCode string
	Connection string
	ExpiresAt  time.Time
	Quick      *quickChallenge
}

type liveAttempt struct {
	attempt
	nextPoll time.Time
	interval time.Duration
	polling  bool
}

type claim int

const (
	claimMissing claim = iota
	claimExpired
	claimEarly
	claimed
)

type attempts struct {
	mu   sync.Mutex
	byID map[string]*liveAttempt
}

func (a *attempts) add(id string, live *liveAttempt, now time.Time) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.byID == nil {
		a.byID = map[string]*liveAttempt{}
	}
	for key, other := range a.byID {
		if !now.Before(other.ExpiresAt) {
			delete(a.byID, key)
		}
	}
	a.byID[id] = live
}

// claim lets one poll at a time reach plex.tv or Silo, no sooner than they asked.
func (a *attempts) claim(id string, now time.Time, match func(attempt) bool) (*liveAttempt, attempt, claim) {
	a.mu.Lock()
	defer a.mu.Unlock()
	live := a.byID[id]
	switch {
	case live == nil || !match(live.attempt):
		return nil, attempt{}, claimMissing
	case !now.Before(live.ExpiresAt):
		delete(a.byID, id)
		return live, live.attempt, claimExpired
	case live.polling || now.Before(live.nextPoll):
		return live, live.attempt, claimEarly
	}
	live.polling = true
	return live, live.attempt, claimed
}

func (a *attempts) release(live *liveAttempt, now time.Time, poll silo.Poll) {
	a.mu.Lock()
	defer a.mu.Unlock()
	live.polling = false
	if !poll.ExpiresAt.IsZero() {
		live.ExpiresAt = poll.ExpiresAt
	}
	live.nextPoll = now.Add(cmp.Or(poll.PollAfter, live.interval))
}

// take ends the attempt for the poll that claimed it, unless a cancel or a newer attempt
// ended it first.
func (a *attempts) take(id string, live *liveAttempt) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.byID[id] != live {
		return false
	}
	delete(a.byID, id)
	return true
}

func (a *attempts) remove(id string) *liveAttempt {
	a.mu.Lock()
	defer a.mu.Unlock()
	live := a.byID[id]
	delete(a.byID, id)
	return live
}

type siloChoice struct {
	UserID     string         `json:"userId"`
	ServerID   string         `json:"serverId"`
	ServerName string         `json:"serverName"`
	AccountID  string         `json:"accountId"`
	Username   string         `json:"username"`
	Profiles   []silo.Profile `json:"profiles"`
	ExpiresAt  time.Time      `json:"expiresAt"`
}

type starts struct {
	mu     sync.Mutex
	window time.Time
	count  int
}

func (b *starts) allow(now time.Time) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if now.Sub(b.window) >= startWindow {
		b.window, b.count = now, 0
	}
	b.count++
	return b.count <= maxSignInStarts
}

// WithTransport sends Plex and Silo account sign-ins through transport.
func WithTransport(transport http.RoundTripper) Option {
	return func(s *service) { s.transport = transport }
}

// WithLogger records account sign-in cleanups that plex.tv or Silo refused.
func WithLogger(logger zerolog.Logger) Option {
	return func(s *service) { s.log = logger }
}

func (s *service) signInRoutes(r chi.Router) {
	r.Post("/sign-in/{kind}", func(w http.ResponseWriter, r *http.Request) { s.startAttempt(w, r, signIn, nil) })
	r.Post("/sign-in/{kind}/poll", func(w http.ResponseWriter, r *http.Request) { s.pollAttempt(w, r, signIn, nil) })
	r.With(browserOnly).Post("/sign-in/cancel", s.cancelAttempt)
}

func (s *service) accountRoutes(r chi.Router) {
	r.Group(func(r chi.Router) {
		r.Use(browserOnly)
		r.Get("/profile-providers", s.providerSettings)
		r.Put("/profile-providers/{id}", s.enableProvider)
		r.Delete("/profile-providers/{id}", s.disableProvider)
		r.Get("/accounts", s.listAccounts)
		r.Post("/accounts/cancel", s.cancelAttempt)
		r.Post("/accounts/{kind}", func(w http.ResponseWriter, r *http.Request) { s.startAttempt(w, r, link, currentUser(r)) })
		r.Post("/accounts/{kind}/poll", func(w http.ResponseWriter, r *http.Request) { s.pollAttempt(w, r, link, currentUser(r)) })
		r.Put("/accounts/silo", s.chooseProfiles)
		r.Delete("/accounts/{kind}", s.unlink)
	})
}

// browserOnly keeps linked accounts to a signed-in browser: an integration API key must not
// add a way to sign in as its user.
func browserOnly(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-API-Key") != "" {
			failure(w, http.StatusForbidden, "Link accounts from a signed-in browser, not with an API key")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func currentUser(r *http.Request) *store.User {
	user := r.Context().Value(userContextKey{}).(store.User)
	return &user
}

func accountKind(w http.ResponseWriter, r *http.Request, purpose string) (string, bool) {
	kind := chi.URLParam(r, "kind")
	if kind != "plex" && kind != "silo" || purpose == signIn && !slices.Contains(signInKinds, kind) {
		failure(w, http.StatusNotFound, "Unknown account kind")
		return "", false
	}
	return kind, true
}

func (s *service) listAccounts(w http.ResponseWriter, r *http.Request) {
	accounts, err := s.db.LinkedAccounts(r.Context(), currentUser(r).ID)
	if err != nil {
		failure(w, http.StatusInternalServerError, "Linked accounts unavailable")
		return
	}
	respond(w, http.StatusOK, map[string]any{"items": accounts})
}

// siloConnection is the Silo server pairing talks to. One Silo server is the supported case;
// with more, the first by name, then id, is used.
func (s *service) siloConnection(ctx context.Context) (store.Connection, error) {
	connections, err := s.db.Connections(ctx)
	if err != nil {
		return store.Connection{}, err
	}
	connections = slices.DeleteFunc(connections, func(c store.Connection) bool { return c.Kind != "silo" })
	if len(connections) == 0 {
		return store.Connection{}, errNoSilo
	}
	return slices.MinFunc(connections, func(a, b store.Connection) int {
		return cmp.Or(strings.Compare(a.Name, b.Name), strings.Compare(a.ID, b.ID))
	}), nil
}

var errNoSilo = errors.New("no silo connection")

func (s *service) startAttempt(w http.ResponseWriter, r *http.Request, purpose string, user *store.User) {
	if purpose == signIn && isProfile(chi.URLParam(r, "kind")) {
		s.startProfile(w, r, purpose)
		return
	}
	kind, ok := accountKind(w, r, purpose)
	if !ok {
		return
	}
	now := s.now()
	if purpose == signIn && !s.starts.allow(now) {
		failure(w, http.StatusTooManyRequests, "Too many sign-ins started; retry in a minute")
		return
	}
	s.endAttempt(r)
	next := &liveAttempt{attempt: attempt{Purpose: purpose, Kind: kind}, nextPoll: now}
	if user != nil {
		next.UserID = user.ID
	}
	var answer map[string]any
	switch kind {
	case "plex":
		device, err := s.db.PlexAccountDevice(r.Context())
		if err != nil {
			failure(w, http.StatusInternalServerError, "Plex sign-in unavailable")
			return
		}
		oauth, err := plex.NewOAuth(accountTimeout, s.transport)
		if err != nil {
			failure(w, http.StatusInternalServerError, "Plex sign-in unavailable")
			return
		}
		pin, expires, err := oauth.StartDevicePIN(r.Context(), device)
		if err != nil || expires.IsZero() {
			failure(w, http.StatusBadGateway, "Plex sign-in unavailable")
			return
		}
		next.PIN, next.ExpiresAt, next.interval = pin, expires, plexPollInterval
		answer = map[string]any{"code": pin.Code, "authUrl": pin.AuthURL(), "expiresAt": expires.UTC()}
	case "silo":
		connection, err := s.siloConnection(r.Context())
		if errors.Is(err, errNoSilo) {
			failure(w, http.StatusConflict, "Connect Silo in curatebrr first")
			return
		}
		if err != nil {
			failure(w, http.StatusInternalServerError, "Silo sign-in unavailable")
			return
		}
		client, err := silo.NewPairing(connection.URL, accountTimeout, s.transport)
		if err != nil {
			failure(w, http.StatusInternalServerError, "Silo sign-in unavailable")
			return
		}
		pairing, err := client.StartPairing(r.Context())
		if err != nil {
			failure(w, http.StatusBadGateway, "Silo sign-in unavailable")
			return
		}
		next.DeviceCode, next.Connection, next.ExpiresAt = pairing.DeviceCode, connection.ID, pairing.ExpiresAt
		next.interval = time.Duration(max(pairing.Interval, 1)) * time.Second
		answer = map[string]any{"code": pairing.UserCode, "authUrl": pairing.VerificationURL, "expiresAt": pairing.ExpiresAt.UTC(), "interval": pairing.Interval}
	}
	id := rand.Text()
	s.attempts.add(id, next, now)
	s.sessions.Put(r.Context(), attemptKey, id)
	respond(w, http.StatusCreated, answer)
}

func (s *service) pollAttempt(w http.ResponseWriter, r *http.Request, purpose string, user *store.User) {
	if purpose == signIn && quickConnects(chi.URLParam(r, "kind")) {
		s.pollProfile(w, r, purpose)
		return
	}
	kind, ok := accountKind(w, r, purpose)
	if !ok {
		return
	}
	id := s.sessions.GetString(r.Context(), attemptKey)
	live, current, state := s.attempts.claim(id, s.now(), func(a attempt) bool {
		return a.Purpose == purpose && a.Kind == kind && (user == nil || a.UserID == user.ID)
	})
	switch state {
	case claimMissing:
		failure(w, http.StatusNotFound, "No sign-in in progress; start again")
		return
	case claimExpired:
		s.sessions.Remove(r.Context(), attemptKey)
		s.withdraw(r.Context(), current)
		failure(w, http.StatusGone, "The sign-in code expired; start again")
		return
	case claimEarly:
		respond(w, http.StatusAccepted, map[string]bool{"pending": true})
		return
	case claimed:
	}
	proved, poll, err := s.identify(r.Context(), current)
	if errors.Is(err, plex.ErrPINPending) || errors.Is(err, silo.ErrPairingPending) {
		s.attempts.release(live, s.now(), poll)
		respond(w, http.StatusAccepted, map[string]bool{"pending": true})
		return
	}
	if !s.attempts.take(id, live) {
		failure(w, http.StatusGone, "This sign-in was canceled; start again")
		return
	}
	s.sessions.Remove(r.Context(), attemptKey)
	switch {
	case errors.Is(err, plex.ErrPINExpired), errors.Is(err, silo.ErrPairingEnded):
		failure(w, http.StatusGone, "The sign-in was denied or expired; start again")
		return
	case err != nil:
		failure(w, http.StatusBadGateway, map[string]string{"plex": "Plex", "silo": "Silo"}[kind]+" sign-in unavailable; start again")
		return
	}
	switch {
	case purpose == signIn:
		found, err := s.db.UserByLinkedAccount(r.Context(), proved.account.Kind, proved.account.ServerID, proved.account.AccountID)
		if errors.Is(err, store.ErrUserNotFound) {
			failure(w, http.StatusForbidden, "This account is not linked to curatebrr. Sign in with your password, then link it from Account.")
			return
		}
		if err != nil {
			failure(w, http.StatusInternalServerError, "Sign-in unavailable")
			return
		}
		s.startSession(w, r, found, http.StatusOK)
	case kind == "plex":
		s.link(w, r, *user, proved.account)
	default:
		choice := siloChoice{UserID: user.ID, ServerID: proved.account.ServerID, ServerName: proved.serverName, AccountID: proved.account.AccountID, Username: proved.account.Name, Profiles: proved.profiles, ExpiresAt: current.ExpiresAt}
		data, err := json.Marshal(choice)
		if err != nil {
			failure(w, http.StatusInternalServerError, "Session storage unavailable")
			return
		}
		s.sessions.Put(r.Context(), choiceKey, string(data))
		respond(w, http.StatusOK, map[string]any{"username": choice.Username, "serverName": choice.ServerName, "profiles": choice.Profiles})
	}
}

type proof struct {
	account    store.LinkedAccount
	serverName string
	profiles   []silo.Profile
}

// identify polls plex.tv or Silo once. A token issued by the approval is revoked before it
// returns, whether or not reading with it worked.
func (s *service) identify(ctx context.Context, current attempt) (proof, silo.Poll, error) {
	if current.Kind == "plex" {
		oauth, err := plex.NewOAuth(accountTimeout, s.transport)
		if err != nil {
			return proof{}, silo.Poll{}, err
		}
		account, revoke, err := oauth.Identify(ctx, current.PIN)
		if revoke != nil {
			s.cleanup(ctx, "plex", "revoke", "", revoke)
		}
		if err != nil {
			return proof{}, silo.Poll{}, err
		}
		linked := store.LinkedAccount{Kind: "plex", AccountID: account.ID, Name: account.Name, Viewers: []store.LinkedViewer{}}
		for _, server := range account.Servers {
			native := account.ID
			if server.Owned {
				native = "1"
			}
			linked.Viewers = append(linked.Viewers, store.LinkedViewer{ServerID: server.ID, ServerName: server.Name, NativeID: native, Name: account.Name})
		}
		return proof{account: linked}, silo.Poll{}, nil
	}
	connection, err := s.db.Connection(ctx, current.Connection)
	if err != nil {
		return proof{}, silo.Poll{}, err
	}
	client, err := silo.NewPairing(connection.URL, accountTimeout, s.transport)
	if err != nil {
		return proof{}, silo.Poll{}, err
	}
	poll, err := client.PollPairing(ctx, current.DeviceCode)
	if poll.Revoke != nil {
		s.cleanup(ctx, "silo", "revoke", current.Connection, poll.Revoke)
	}
	if err != nil {
		return proof{}, poll, err
	}
	paired := poll.Account
	return proof{account: store.LinkedAccount{Kind: "silo", ServerID: paired.ServerID, AccountID: paired.ID, Name: cmp.Or(paired.Username, paired.ID)},
		serverName: connection.Name, profiles: paired.Profiles}, poll, nil
}

// cleanup revokes a token or withdraws a code at plex.tv or Silo. It tries once now, then a
// few more times in the background, and logs a cleanup that never succeeded with the Silo
// connection it was for, never a code or token.
func (s *service) cleanup(ctx context.Context, kind, action, connection string, call func(context.Context) error) {
	ctx = context.WithoutCancel(ctx)
	if call(ctx) == nil {
		return
	}
	go func() {
		var err error
		for _, wait := range s.cleanupBackoff {
			time.Sleep(wait)
			if err = call(ctx); err == nil {
				return
			}
		}
		event := s.log.Warn().Str("account", kind).Str("action", action)
		if connection != "" {
			event = event.Str("connection", connection)
		}
		event.Int("attempts", len(s.cleanupBackoff)+1).Err(err).Msg("account sign-in cleanup failed")
	}()
}

func (s *service) chooseProfiles(w http.ResponseWriter, r *http.Request) {
	user := currentUser(r)
	var input struct {
		Profiles []string `json:"profiles"`
	}
	if !decodeJSON(w, r, &input, "Invalid profiles request") {
		return
	}
	var choice siloChoice
	data := s.sessions.GetString(r.Context(), choiceKey)
	if data == "" || json.Unmarshal([]byte(data), &choice) != nil || choice.UserID != user.ID || !s.now().Before(choice.ExpiresAt) {
		s.sessions.Remove(r.Context(), choiceKey)
		failure(w, http.StatusNotFound, "No Silo sign-in waiting; start again")
		return
	}
	if len(input.Profiles) == 0 {
		failure(w, http.StatusBadRequest, "Choose at least one profile")
		return
	}
	account := store.LinkedAccount{Kind: "silo", ServerID: choice.ServerID, AccountID: choice.AccountID, Name: choice.Username, Viewers: []store.LinkedViewer{}}
	for _, id := range input.Profiles {
		index := slices.IndexFunc(choice.Profiles, func(p silo.Profile) bool { return p.ID == id })
		if index < 0 {
			failure(w, http.StatusBadRequest, "Choose profiles of the Silo account you signed in to")
			return
		}
		account.Viewers = append(account.Viewers, store.LinkedViewer{ServerID: choice.ServerID, ServerName: choice.ServerName, NativeID: choice.AccountID + "/" + id, Name: choice.Profiles[index].Name})
	}
	s.sessions.Remove(r.Context(), choiceKey)
	s.link(w, r, *user, account)
}

func (s *service) link(w http.ResponseWriter, r *http.Request, user store.User, account store.LinkedAccount) {
	err := s.db.LinkAccount(r.Context(), user, account)
	if errors.Is(err, store.ErrAccountLinked) {
		failure(w, http.StatusConflict, "This account is linked to another curatebrr user")
		return
	}
	if err != nil {
		failure(w, http.StatusInternalServerError, "Linking failed")
		return
	}
	s.listAccounts(w, r)
}

func (s *service) unlink(w http.ResponseWriter, r *http.Request) {
	kind, ok := accountKind(w, r, link)
	if !ok {
		return
	}
	err := s.db.UnlinkAccount(r.Context(), currentUser(r).ID, kind)
	if errors.Is(err, store.ErrAccountNotLinked) {
		failure(w, http.StatusNotFound, "No account of that kind is linked")
		return
	}
	if err != nil {
		failure(w, http.StatusInternalServerError, "Unlinking failed")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *service) cancelAttempt(w http.ResponseWriter, r *http.Request) {
	s.endAttempt(r)
	s.sessions.Remove(r.Context(), choiceKey)
	w.WriteHeader(http.StatusNoContent)
}

// endAttempt ends the session's attempt here at once, so a poll still in flight cannot
// complete it, and withdraws a Silo pairing request. Plex PINs have no withdrawal and lapse
// on their own.
func (s *service) endAttempt(r *http.Request) {
	s.detachAttempt(r)
	s.sessions.Remove(r.Context(), attemptKey)
}

func (s *service) detachAttempt(r *http.Request) {
	id := s.sessions.GetString(r.Context(), attemptKey)
	if live := s.attempts.remove(id); live != nil {
		s.withdraw(r.Context(), live.attempt)
	}
}

func (s *service) withdraw(ctx context.Context, ended attempt) {
	if ended.Kind != "silo" || ended.Quick != nil {
		return
	}
	s.cleanup(ctx, "silo", "withdraw", ended.Connection, func(ctx context.Context) error {
		connection, err := s.db.Connection(ctx, ended.Connection)
		if err != nil {
			return err
		}
		client, err := silo.NewPairing(connection.URL, accountTimeout, s.transport)
		if err != nil {
			return err
		}
		return client.CancelPairing(ctx, ended.DeviceCode)
	})
}
