// SPDX-License-Identifier: GPL-2.0-or-later

package musicart

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"image"
	_ "image/gif" // Register the accepted raster formats with image.DecodeConfig.
	_ "image/jpeg"
	_ "image/png"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/google/uuid"

	"github.com/curatebrr/curatebrr/internal/buildinfo"
)

const maxResponseBytes = 2 << 20

type fetcher struct {
	client    http.Client
	fanartKey string
}

type permittedReads struct {
	base  http.RoundTripper
	allow func(*http.Request) bool
}

func (p permittedReads) RoundTrip(r *http.Request) (*http.Response, error) {
	if !p.allow(r) {
		return nil, errors.New("artwork source unavailable")
	}
	if p.base == nil {
		return http.DefaultTransport.RoundTrip(r)
	}
	return p.base.RoundTrip(r)
}

func (s *fetcher) fetch(ctx context.Context, src Sources) []byte {
	if src.PlexURL != "" {
		if body := s.picture(ctx, src.PlexURL, src.PlexToken); body != nil {
			return body
		}
	}
	if src.Fallback != nil {
		src = src.Fallback(ctx)
	}
	if src.ReleaseID != "" || src.ReleaseGroupID != "" || len(src.PlexAlbumIDs) > 0 {
		if body := s.cover(ctx, src); body != nil {
			return body
		}
	} else if s.fanartKey != "" && validID(src.ArtistID) {
		if body := s.artist(ctx, src.ArtistID); body != nil {
			return body
		}
	}
	if src.LidarrURL == "" && src.Lidarr != nil {
		src.LidarrURL = src.Lidarr(ctx)
	}
	if address := publicImage(src.LidarrURL); address != "" {
		return s.picture(ctx, address, "")
	}
	return nil
}

func (s *fetcher) cover(ctx context.Context, src Sources) []byte {
	// Plex album GUIDs don't distinguish editions from release groups.
	// Try every edition before falling back to a group's representative cover.
	for _, target := range []struct{ kind, id string }{{"release", src.ReleaseID}, {"release-group", src.ReleaseGroupID}} {
		ids := src.PlexAlbumIDs
		if len(ids) == 0 {
			ids = []string{target.id}
		}
		for _, id := range ids {
			if !validID(id) {
				continue
			}
			address := "https://coverartarchive.org/" + target.kind + "/" + id + "/front-500"
			if body := s.picture(ctx, address, ""); body != nil {
				return body
			}
		}
	}
	return nil
}

func validID(id string) bool {
	return len(id) == 36 && uuid.Validate(id) == nil
}

func (s *fetcher) artist(ctx context.Context, id string) []byte {
	body, _ := s.get(ctx, "https://webservice.fanart.tv/v3.2/music/"+id, "api-key", s.fanartKey)
	var artist struct {
		Photos []struct {
			URL string `json:"url"`
		} `json:"artistthumb"`
	}
	if json.Unmarshal(body, &artist) != nil {
		return nil
	}
	for _, photo := range artist.Photos {
		if address := publicImage(photo.URL); strings.HasPrefix(address, "https://assets.fanart.tv/") {
			return s.picture(ctx, address, "")
		}
	}
	return nil
}

func publicImage(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.User != nil || (u.Scheme != "http" && u.Scheme != "https") || u.RawQuery != "" || u.Fragment != "" {
		return ""
	}
	switch u.Host {
	case "assets.fanart.tv", "coverartarchive.org", "images.lidarr.audio", "www.theaudiodb.com", "images.theaudiodb.com", "cdn.theaudiodb.com":
		u.Scheme = "https"
		return u.String()
	}
	return ""
}

func archiveRedirect(req *http.Request, via []*http.Request) error {
	// Cover Art Archive redirects to archive.org and its download mirrors.
	// Keep Go's default redirect limit and never redirect authenticated reads.
	if len(via) >= 10 || via[0].URL.Host != "coverartarchive.org" || via[0].Header.Get("X-Plex-Token") != "" ||
		(req.URL.Scheme != "https" && req.URL.Scheme != "http") || req.URL.User != nil {
		return http.ErrUseLastResponse
	}
	host := req.URL.Host
	if host == "coverartarchive.org" || host == "archive.org" || strings.HasSuffix(host, ".archive.org") {
		req.URL.Scheme = "https"
		return nil
	}
	return http.ErrUseLastResponse
}

func (s *fetcher) picture(ctx context.Context, address, token string) []byte {
	body, oversized := s.get(ctx, address, "X-Plex-Token", token)
	if oversized && token != "" {
		// Ask the same Plex server to scale a large original. Only a server-local
		// metadata path goes in the image parameter, never a credential.
		base, item, ok := strings.Cut(address, "/library/metadata/")
		if ok {
			params := url.Values{"height": {"500"}, "width": {"500"}, "url": {"/library/metadata/" + item}}
			body, _ = s.get(ctx, base+"/photo/:/transcode?"+params.Encode(), "X-Plex-Token", token)
		}
	}
	if !validImage(body) {
		return nil
	}
	return body
}

func (s *fetcher) get(ctx context.Context, address, header, value string) ([]byte, bool) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return nil, false
	}
	req.Header.Set("User-Agent", "curatebrr/"+buildinfo.Version+" ( https://github.com/curatebrr/curatebrr )")
	if value != "" {
		req.Header.Set(header, value)
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return nil, false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, false
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if len(body) > maxResponseBytes {
		return nil, true
	}
	if err != nil {
		return nil, false
	}
	return body, false
}

func validImage(data []byte) bool {
	if len(data) == 0 || len(data) > maxResponseBytes {
		return false
	}
	cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || cfg.Width <= 0 || cfg.Height <= 0 {
		return false
	}
	switch format {
	case "jpeg":
		return bytes.HasSuffix(bytes.TrimRight(data, "\x00"), []byte{0xff, 0xd9})
	case "png":
		return bytes.HasSuffix(data, []byte("IEND\xaeB\x60\x82"))
	case "gif":
		return data[len(data)-1] == 0x3b
	}
	return false
}
