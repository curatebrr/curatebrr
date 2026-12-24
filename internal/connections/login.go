// SPDX-License-Identifier: GPL-2.0-or-later

package connections

import (
	"context"
	"errors"
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/curatebrr/curatebrr/internal/emby"
	"github.com/curatebrr/curatebrr/internal/jellyfin"
	"github.com/curatebrr/curatebrr/internal/mediasession"
	"github.com/curatebrr/curatebrr/internal/profile"
	"github.com/curatebrr/curatebrr/internal/store"
)

type loginInput struct {
	Username string `json:"username"`
	Password string `json:"password"` //nolint:gosec // Request input only. It is never stored or logged.
}

type loginRemote interface {
	SignIn(context.Context, store.Connection, string, string) (string, error)
	SignOut(context.Context, store.Connection, string) error
	Account(context.Context, store.Connection, string) (store.Account, error)
}

var serverNames = map[string]string{"jellyfin": "Jellyfin", "emby": "Emby"}

func (h HTTPRemote) loginDevice(c store.Connection) (profile.Device, error) {
	timeout := h.JellyfinTimeout
	if c.Kind == "emby" {
		timeout = h.EmbyTimeout
	}
	return profile.LoginDevice(c.URL, c.Kind == "emby", timeout, h.Transport)
}

// SignIn creates a device login for this connection and returns its credential.
func (h HTTPRemote) SignIn(ctx context.Context, c store.Connection, username, password string) (string, error) {
	device, err := h.loginDevice(c)
	if err != nil {
		return "", err
	}
	login, err := device.SignIn(ctx, username, password)
	if err != nil {
		return "", err
	}
	return login.Credential(), nil
}

// errNotCreated means the credential came from someone else, who still owns it.
var errNotCreated = errors.New("credential was not created by curatebrr")

// SignOut revokes a login curatebrr created. Emby deletes an API key that signs
// out, so a supplied credential is never touched.
func (h HTTPRemote) SignOut(ctx context.Context, c store.Connection, credential string) error {
	login, created := profile.ParseLogin(credential)
	if !created {
		return errNotCreated
	}
	device, err := h.loginDevice(c)
	if err != nil {
		return err
	}
	return device.SignOut(ctx, login)
}

// Account reads whose playback a login can see.
func (h HTTPRemote) Account(ctx context.Context, c store.Connection, credential string) (store.Account, error) {
	var account mediasession.Account
	if c.Kind == "emby" {
		client, err := emby.New(c, credential, h.EmbyTimeout, h.Transport)
		if err != nil {
			return store.Account{}, err
		}
		if _, account, err = client.Account(ctx); err != nil {
			return store.Account{}, err
		}
	} else {
		client, err := jellyfin.New(c, credential, h.JellyfinTimeout, h.Transport)
		if err != nil {
			return store.Account{}, err
		}
		if _, account, err = client.Account(ctx); err != nil {
			return store.Account{}, err
		}
	}
	return store.Account{Name: account.Name, Administrator: account.Administrator, EveryProfile: account.Everyone}, nil
}

func (s *Service) readLogin(w http.ResponseWriter, r *http.Request, in input) (input, bool) {
	server := store.Connection{ID: chi.URLParam(r, "id"), Kind: in.Kind, URL: in.URL}
	if !server.FileRefreshServer() {
		if in.Login != nil {
			fail(w, http.StatusBadRequest, "This server does not support signing in with a password")
			return in, false
		}
		return in, true
	}
	if in.Credential != nil {
		if _, created := profile.ParseLogin(*in.Credential); created || in.Login != nil {
			fail(w, http.StatusBadRequest, "Use either login or your own credential")
			return in, false
		}
	}
	if in.Login == nil {
		return in, true
	}
	w.Header().Set("Cache-Control", "no-store")
	remote, ok := s.remote.(loginRemote)
	if !ok {
		fail(w, http.StatusBadGateway, "Sign-in unavailable")
		return in, false
	}
	credential, err := remote.SignIn(r.Context(), server, in.Login.Username, in.Login.Password)
	in.Login.Password = ""
	s.nameActive(w, server, err)
	name := serverNames[in.Kind]
	switch {
	case errors.Is(err, profile.ErrInvalidProfile):
		respond(w, http.StatusBadRequest, map[string]string{"code": "sign_in_refused", "error": name + " refused that username or password."})
	case errors.Is(err, profile.ErrAddress):
		fail(w, http.StatusBadRequest, "Enter the "+name+" address without credentials, queries or fragments")
	case err != nil:
		fail(w, http.StatusBadGateway, "Could not sign in to "+name+". Check the address and try again.")
	default:
		in.Credential = &credential
		return in, true
	}
	return in, false
}

// These headers tell the owner that a login still works. The device is named
// only when curatebrr created the login.
const (
	signOutHeader       = "Curatebrr-Sign-Out"
	signOutDeviceHeader = "Curatebrr-Sign-Out-Device"
)

// signOut ends a login that is no longer saved, or warns that it still works
// because curatebrr did not create it or the server did not confirm.
func (s *Service) signOut(w http.ResponseWriter, r *http.Request, c store.Connection, credential string) {
	if !c.FileRefreshServer() {
		return
	}
	err := errNotCreated
	if remote, ok := s.remote.(loginRemote); ok {
		err = remote.SignOut(context.WithoutCancel(r.Context()), c, credential)
	}
	if err != nil {
		w.Header().Set(signOutHeader, "incomplete")
		s.nameActive(w, c, err)
	}
}

func (s *Service) nameActive(w http.ResponseWriter, c store.Connection, err error) {
	if active, ok := errors.AsType[*profile.ActiveLoginError](err); ok {
		w.Header().Set(signOutHeader, "incomplete")
		w.Header().Set(signOutDeviceHeader, active.Device)
		s.log.Warn().Str("connectionId", c.ID).Str("kind", c.Kind).Msg("Media server sign-out unconfirmed")
	}
}

// temporaryLogin signs a request's login out before the response is written,
// so the response can carry the warning. Keeping it hands it to a saved connection.
type temporaryLogin struct {
	http.ResponseWriter
	signOut func()
}

func (t *temporaryLogin) WriteHeader(status int) {
	t.end()
	t.ResponseWriter.WriteHeader(status)
}

func (t *temporaryLogin) end() {
	signOut := t.signOut
	t.keep()
	signOut()
}

func (t *temporaryLogin) keep() { t.signOut = func() {} }

func (s *Service) temporary(w http.ResponseWriter, r *http.Request, in input) *temporaryLogin {
	t := &temporaryLogin{ResponseWriter: w}
	t.keep()
	if in.Login != nil {
		t.signOut = func() {
			s.signOut(w, r, store.Connection{ID: chi.URLParam(r, "id"), Kind: in.Kind, URL: in.URL}, *in.Credential)
		}
	}
	return t
}

// checkLogin signs in, reports what the account can see and signs out again.
func (s *Service) checkLogin(w http.ResponseWriter, r *http.Request) {
	in, ok := s.readInput(w, r)
	if !ok {
		return
	}
	login := s.temporary(w, r, in)
	defer login.end()
	w = login
	if in.Login == nil {
		fail(w, http.StatusBadRequest, "Enter a username and password")
		return
	}
	c, credential, _, ok := s.prepare(w, r, in, chi.URLParam(r, "id"))
	if !ok {
		return
	}
	account, ok := s.readAccount(w, r, c, credential)
	if !ok {
		return
	}
	respond(w, http.StatusOK, struct {
		Account   store.Account   `json:"account"`
		Libraries []store.Library `json:"libraries"`
	}{account, c.Libraries})
}

func (s *Service) readAccount(w http.ResponseWriter, r *http.Request, c store.Connection, credential string) (store.Account, bool) {
	remote, ok := s.remote.(loginRemote)
	if !ok {
		fail(w, http.StatusBadGateway, "Sign-in unavailable")
		return store.Account{}, false
	}
	account, err := remote.Account(r.Context(), c, credential)
	if err != nil {
		failRemote(w, err, "Media server account unavailable")
		return store.Account{}, false
	}
	return account, true
}

var _ loginRemote = HTTPRemote{}
