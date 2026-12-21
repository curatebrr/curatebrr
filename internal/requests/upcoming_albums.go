// SPDX-License-Identifier: GPL-2.0-or-later

package requests

import (
	"context"
	"net/url"

	"github.com/curatebrr/curatebrr/internal/groups"
)

type upcomingAlbum struct {
	Album
	ConnectionID string `json:"connectionId"`
}

func (s *Service) upcomingAlbums(ctx context.Context) discoveryRow {
	row := discoveryRow{Name: "Upcoming albums", Kind: "album", Row: "upcoming", Status: "unknown", Cards: []discoveryCard{}, Albums: []upcomingAlbum{}, Source: "Lidarr calendar", Coverage: "Lidarr-only: releases by artists already known to your connected Lidarr instances, including unmonitored artists", Window: "Lidarr default calendar window: today through two days from today, using each Lidarr server's local date"}
	rt, err := s.db.Runtime(ctx)
	if err != nil || rt.Chosen && !rt.Resolution.AlbumDiscovery {
		return row
	}
	ctx = pinRequest(ctx, rt)
	connections, err := s.db.Connections(ctx)
	if err != nil {
		row.Reason = "Lidarr calendar connections unavailable"
		return row
	}
	found, failed := false, false
	for _, saved := range connections {
		if saved.Kind != "lidarr" || !rt.Allows(groups.Requests, saved.ID) {
			continue
		}
		found = true
		c, key, err := s.db.ConnectionWithCredential(ctx, saved.ID)
		var albums []Album
		if err == nil {
			err = s.exchange(ctx, c, key, "GET", "/api/v1/calendar", url.Values{"unmonitored": {"true"}, "includeArtist": {"true"}}, nil, &albums)
		}
		if err != nil || albums == nil {
			failed = true
			continue
		}
		for _, album := range albums {
			album.Source = row.Source
			album.ArrURL = musicLink(c, "album", album.ForeignAlbumID)
			album.Artist.ArrURL = musicLink(c, "artist", album.Artist.ForeignArtistID)
			row.Albums = append(row.Albums, upcomingAlbum{Album: album, ConnectionID: c.ID})
		}
	}
	if !found {
		row.Reason = "No Lidarr connection configured"
		return row
	}
	if failed {
		row.Reason = "Lidarr calendar unavailable for one or more connections; coverage is incomplete"
		return row
	}
	row.Status = "available"
	if len(row.Albums) == 0 {
		row.Reason = "No known releases in the Lidarr calendar window"
	}
	return row
}
