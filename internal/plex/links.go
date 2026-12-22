// SPDX-License-Identifier: GPL-2.0-or-later

package plex

import (
	"context"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/curatebrr/curatebrr/internal/store"
)

// VideoKey resolves a native identity in a selected library for this read only.
func (c *Client) VideoKey(ctx context.Context, library, identity string, series bool) (string, string, error) {
	if !slices.Contains(c.connection.SelectedLibraries, library) {
		return "", "", &Error{Kind: ErrNotFound}
	}
	provider, id, ok := strings.Cut(identity, ":")
	if !ok || id == "" {
		return "", "", &Error{Kind: ErrNotFound}
	}
	guid := provider + "://" + id
	kind := "1"
	if series {
		kind = "2"
	}
	key, observedGUID := "", ""
	ambiguous := false
	err := c.readMetadata(ctx, "/library/sections/"+url.PathEscape(library)+"/all", url.Values{"type": {kind}, "includeGuids": {"1"}}, func(item metadata) error {
		if item.matches(guid) {
			ambiguous = ambiguous || (key != "" && key != item.RatingKey)
			key = item.RatingKey
			observedGUID = titleGUID(library, identity, item.GUID).GUID
		}
		return nil
	})
	if err != nil {
		return "", "", err
	}
	if key == "" || ambiguous {
		return "", "", &Error{Kind: ErrNotFound}
	}
	return key, observedGUID, nil
}

func titleGUID(library, identity, guid string) store.PlexGUID {
	if !strings.HasPrefix(guid, "plex://") {
		guid = ""
	}
	return store.PlexGUID{LibraryID: library, Identity: identity, GUID: guid}
}

type guidObservation struct {
	item  string
	index int
}

type guidRead struct {
	seen         map[string]guidObservation
	observations []store.PlexGUID
}

func (r *guidRead) add(library, identity, item, guid string) {
	if r.seen == nil {
		r.seen = map[string]guidObservation{}
	}
	key := library + "\x00" + identity
	observation := titleGUID(library, identity, guid)
	if previous, ok := r.seen[key]; ok {
		if previous.item != item || r.observations[previous.index].GUID != observation.GUID {
			r.observations[previous.index].GUID = ""
		}
		return
	}
	r.seen[key] = guidObservation{item: item, index: len(r.observations)}
	r.observations = append(r.observations, observation)
}

// KeyByGUID resolves an unambiguous title with one filtered section request.
// A nonempty identity also requires that title to carry the provider identity.
func (c *Client) KeyByGUID(ctx context.Context, library, kind, guid, identity string) (string, error) {
	if !slices.Contains(c.connection.SelectedLibraries, library) || !strings.HasPrefix(guid, "plex://") {
		return "", &Error{Kind: ErrNotFound}
	}
	var response struct {
		Container *struct {
			Items  []metadata `json:"Metadata"`
			Total  *int       `json:"totalSize"`
			Size   *int       `json:"size"`
			Offset *int       `json:"offset"`
		} `json:"MediaContainer"`
	}
	err := c.request(ctx, http.MethodGet, "/library/sections/"+url.PathEscape(library)+"/all", url.Values{"type": {kind}, "guid": {guid}, "includeGuids": {"1"}, "X-Plex-Container-Size": {"2"}}, &response)
	if err != nil {
		return "", err
	}
	page := response.Container
	if page == nil {
		return "", &Error{Kind: ErrResponse}
	}
	if len(page.Items) != 1 || (page.Total != nil && *page.Total != 1) || (page.Size != nil && *page.Size != 1) || (page.Offset != nil && *page.Offset != 0) || page.Items[0].GUID != guid || page.Items[0].RatingKey == "" {
		return "", &Error{Kind: ErrNotFound}
	}
	if identity != "" {
		provider, id, ok := strings.Cut(identity, ":")
		if !ok || id == "" || !page.Items[0].matches(provider+"://"+id) {
			return "", &Error{Kind: ErrNotFound}
		}
	}
	return page.Items[0].RatingKey, nil
}

// NativeURL links to a live Plex item without exposing server credentials.
func NativeURL(base, machineID, key string) string {
	if machineID == "" || key == "" {
		return ""
	}
	address, err := url.Parse(base)
	if err != nil || address.Host == "" || (address.Scheme != "http" && address.Scheme != "https") {
		return ""
	}
	address.User, address.RawQuery, address.Fragment, address.RawFragment = nil, "", "", ""
	address.ForceQuery = false
	address = address.JoinPath("web/index.html")
	address.RawFragment = "!/server/" + url.PathEscape(machineID) + "/details?key=" + url.QueryEscape("/library/metadata/"+key)
	address.Fragment, _ = url.PathUnescape(address.RawFragment)
	return address.String()
}
