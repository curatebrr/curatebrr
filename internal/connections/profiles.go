// SPDX-License-Identifier: GPL-2.0-or-later

package connections

import (
	"context"
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/curatebrr/curatebrr/internal/silo"
	"github.com/curatebrr/curatebrr/internal/store"
)

type siloRemote interface {
	Profiles(context.Context, store.Connection, string) ([]silo.Profile, error)
}

func (h HTTPRemote) Profiles(ctx context.Context, c store.Connection, credential string) ([]silo.Profile, error) {
	client, err := silo.New(c, credential, h.SiloTimeout, h.Log, h.Transport)
	if err != nil {
		return nil, err
	}
	return client.Profiles(ctx)
}

func (s *Service) profiles(w http.ResponseWriter, r *http.Request) {
	in, ok := connectionInput(w, r)
	if !ok {
		return
	}
	if in.Kind != "silo" {
		fail(w, http.StatusBadRequest, "Profile discovery requires a Silo connection")
		return
	}
	c, credential, _, ok := s.prepareMetadata(w, r, in, chi.URLParam(r, "id"))
	if !ok {
		return
	}
	remote, ok := s.remote.(siloRemote)
	if !ok {
		fail(w, http.StatusBadGateway, "Silo profiles unavailable")
		return
	}
	profiles, err := remote.Profiles(r.Context(), c, credential)
	s.activity("profiles", c, err)
	if err != nil {
		failRemote(w, err, "Silo profiles unavailable")
		return
	}
	respond(w, http.StatusOK, profiles)
}
