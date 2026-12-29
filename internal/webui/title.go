// SPDX-License-Identifier: GPL-2.0-or-later

package webui

import (
	"cmp"
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/curatebrr/curatebrr/internal/connections"
	"github.com/curatebrr/curatebrr/internal/store"
)

// titleEventLimit is the title page's slice of the event log; Activity keeps all of it.
const titleEventLimit = 5

type albumSummary struct {
	Confirmed int       `json:"confirmed"`
	Latest    string    `json:"latest"`
	LatestAt  time.Time `json:"latestAt"`
}

type titleRefreshRow struct {
	ID         string          `json:"id"`
	ServerID   string          `json:"serverId"`
	Server     string          `json:"server"`
	ServerKind string          `json:"serverKind"`
	Library    string          `json:"library,omitempty"`
	Arr        string          `json:"arr"`
	SourceKind string          `json:"sourceKind"`
	State      string          `json:"state"`
	Note       string          `json:"note"`
	Folder     string          `json:"folder"`
	At         *time.Time      `json:"at"`
	SentAt     *time.Time      `json:"sentAt"`
	RetryAt    *time.Time      `json:"retryAt"`
	FinishedAt *time.Time      `json:"finishedAt"`
	Receipt    []store.ArrFile `json:"receipt"`
	Mismatch   *mismatch       `json:"mismatch"`
	Albums     *albumSummary   `json:"albums,omitempty"`
}

type titleRefresh struct {
	Rows   []titleRefreshRow `json:"rows"`
	Events []timelineEvent   `json:"events"`
}

func optionalTime(at time.Time) *time.Time {
	if at.IsZero() {
		return nil
	}
	return &at
}

func under(folder, root string) bool {
	return folder == root || strings.HasPrefix(folder, strings.TrimRight(root, "/")+"/")
}

// titleRef is the title page a row's name opens.
type titleRef struct {
	Kind            string `json:"kind"`
	TMDBID          int64  `json:"tmdbId,omitempty"`
	TVDBID          int64  `json:"tvdbId,omitempty"`
	ForeignArtistID string `json:"foreignArtistId,omitempty"`
}

// eventTitle names the title an arr event belongs to: a movie or series by its
// arr title's external ID, an artist by the MusicBrainz ID Lidarr sent. Nil when unknown.
func eventTitle(source store.Connection, external string, event store.ArrEvent) *titleRef {
	if source.Kind == "lidarr" {
		var payload struct {
			Artist struct {
				MBId string `json:"mbId"`
			} `json:"artist"`
		}
		if json.Unmarshal(event.Payload, &payload) != nil || strings.TrimSpace(payload.Artist.MBId) == "" {
			return nil
		}
		return &titleRef{Kind: "artist", ForeignArtistID: strings.TrimSpace(payload.Artist.MBId)}
	}
	prefix, kind := "tmdb:", "movie"
	if source.Kind == "sonarr" {
		prefix, kind = "tvdb:", "series"
	}
	digits, found := strings.CutPrefix(external, prefix)
	id, err := strconv.ParseInt(digits, 10, 64)
	if !found || err != nil || id <= 0 {
		return nil
	}
	if kind == "movie" {
		return &titleRef{Kind: kind, TMDBID: id}
	}
	return &titleRef{Kind: kind, TVDBID: id}
}

// heldReason names why a refresh is held: a missing anchor or an unanswering
// server now, or an outage that has since recovered.
func heldReason(server store.Connection, anchorPresent bool) string {
	switch {
	case !anchorPresent:
		return "Anchor missing on " + server.Name + "'s storage. Held work resumes after recovery and the folder's quiet period."
	case server.Health != nil && server.Health.Unhealthy:
		return server.Name + " is not answering. Held work resumes after recovery and the folder's quiet period."
	}
	return server.Name + " was unavailable when this refresh was due. Held work resumes after the folder's quiet period."
}

// eventDetail says what one arr event did. Subject names what it acted on,
// such as the file or an album; owner is the title or the artist.
func eventDetail(arr, label, subject, owner string) string {
	switch label {
	case "Import":
		return arr + " imported " + subject + "."
	case "Upgrade":
		return arr + " upgraded " + subject + "."
	case "Rename":
		return arr + " renamed " + subject + "."
	case "File removal":
		return arr + " deleted " + subject + "."
	}
	return arr + " removed the " + owner + "."
}

// title reads one title's refresh, confirmation and event state per media server.
func (s *Service) title(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	var arrKind, external string
	switch chi.URLParam(r, "kind") {
	case "movie", "series":
		n, err := strconv.ParseInt(id, 10, 64)
		if err != nil || n <= 0 {
			failed(w, http.StatusBadRequest, "Invalid title id")
			return
		}
		arrKind, external = "radarr", "tmdb:"+id
		if chi.URLParam(r, "kind") == "series" {
			arrKind, external = "sonarr", "tvdb:"+id
		}
	case "artist":
		if strings.TrimSpace(id) == "" {
			failed(w, http.StatusBadRequest, "Invalid artist id")
			return
		}
		arrKind = "lidarr"
	default:
		http.NotFound(w, r)
		return
	}
	data, err := s.configuration(r.Context(), false)
	if err != nil {
		unavailable(w)
		return
	}
	present, err := s.anchor.AnchorState(r.Context())
	if err != nil {
		unavailable(w)
		return
	}
	result := titleRefresh{Rows: []titleRefreshRow{}, Events: []timelineEvent{}}
	for _, source := range data.connections {
		if source.Kind != arrKind {
			continue
		}
		if arrKind == "lidarr" {
			err = s.artistRefresh(r.Context(), data, source, id, present, &result)
		} else {
			err = s.videoRefresh(r.Context(), data, source, external, present, &result)
		}
		if err != nil {
			unavailable(w)
			return
		}
	}
	sort.SliceStable(result.Rows, func(i, j int) bool { return result.Rows[i].Server < result.Rows[j].Server })
	result.Events = latestEvents(result.Events)
	respond(w, http.StatusOK, result)
}

// latestEvents keeps the newest events, newest first, and every unresolved
// mismatch among them, so later work cannot push a mismatch off the page.
func latestEvents(events []timelineEvent) []timelineEvent {
	sort.SliceStable(events, func(i, j int) bool { return events[i].OccurredAt.After(events[j].OccurredAt) })
	mismatches := 0
	for _, event := range events {
		if event.State == "Mismatch" {
			mismatches++
		}
	}
	others := max(0, titleEventLimit-mismatches)
	kept := make([]timelineEvent, 0, titleEventLimit)
	for _, event := range events {
		if event.State != "Mismatch" {
			if others == 0 {
				continue
			}
			others--
		}
		kept = append(kept, event)
	}
	return kept[:min(len(kept), titleEventLimit)]
}

func (s *Service) videoRefresh(ctx context.Context, data snapshot, source store.Connection, external string, anchorPresent bool, result *titleRefresh) error {
	title, err := s.db.RequestTitle(ctx, source, external)
	if err != nil || title == nil {
		return err
	}
	scope := store.QueueScope{SourceID: source.ID, Title: title}
	if err := s.current(ctx, &data, scope, false); err != nil {
		return err
	}
	if err := s.queue(ctx, &data, scope); err != nil {
		return err
	}
	arr := sourceName(source)
	events, err := s.db.ArrTitleEvents(ctx, source.ID, title.Key)
	if err != nil {
		return err
	}
	for _, event := range events {
		if label := eventLabel(event); label != "" {
			result.Events = append(result.Events, timelineEvent{event.Key, event.Date, arr, label, eventDetail(arr, label, "the file", "title")})
		}
	}
	for _, server := range data.connections {
		mapped, eligible := connections.RefreshPath(server, title.Path)
		if !server.MediaServer() || !eligible {
			continue
		}
		if server.FileRefreshServer() && latestConfirmation(data, source.ID, title.ID, server, title.Path) == nil {
			continue
		}
		row := titleRefreshRow{ID: encodeID(activityID{Source: source.ID, TitleKey: title.Key, Server: server.ID}), ServerID: server.ID, Server: server.Name, ServerKind: server.Kind,
			Arr: arr, SourceKind: source.Kind, Folder: mapped, Receipt: []store.ArrFile{}}
		for _, h := range data.held {
			// A retry hold is the confirmation's own retry, which the Retried state reports.
			if h.ServerID == server.ID && !h.Retry && under(h.Folder, title.Path) {
				row.State, row.Note, row.At = "Held", heldReason(server, anchorPresent), optionalTime(h.ActivityAt)
				break
			}
		}
		for _, p := range data.pending {
			if row.State == "" && p.ConnectionID == source.ID && under(p.Folder, title.Path) {
				row.State, row.Note, row.At = "Waiting", "Folder quiet period is running.", optionalTime(p.ActivityAt.Add(s.quiet))
			}
		}
		var c *store.RefreshConfirmation
		var cState, cNote string
		for _, folder := range titleConfirmations(data, source.ID, title.ID, server, title.Path) {
			receipt := folder
			if original, ok := data.historical[receiptOf(folder)]; ok {
				receipt = original
			}
			for version, event := range data.runtime.RecordHistory(receipt) {
				if version > 0 || event.Origin != receipt.Origin {
					event.State = connections.RecordedState(server, event)
				}
				result.Events = append(result.Events, confirmationEvents(event, server.Name, version)...)
			}
			state, note := confirmationState(folder)
			if data.fallback[receiptOf(folder)] && (folder.State == store.ConfirmationPending || folder.State == store.ConfirmationRetry) {
				state, note = "Sent to new location", "Old folder missing. New folder refreshed."
			}
			// The row shows the folder needing the most attention, then the latest sent.
			rank, current := slices.Index(statePriority, state), slices.Index(statePriority, cState)
			if c == nil || rank < current || (rank == current && folder.FirstSentAt.After(c.FirstSentAt)) {
				c, cState, cNote = &folder, state, note
			}
		}
		if c != nil {
			if row.State == "" {
				row.State, row.Note, row.At = cState, cNote, optionalTime(c.FinishedAt)
			}
			row.SentAt, row.RetryAt, row.FinishedAt = optionalTime(c.FirstSentAt), optionalTime(c.RetryAt), optionalTime(c.FinishedAt)
			for _, library := range server.Libraries {
				if library.ID == c.LibraryID {
					row.Library = library.Name
				}
			}
			for _, f := range c.Expected {
				if path, ok := connections.RefreshPath(server, f.Path); ok {
					row.Receipt = append(row.Receipt, store.ArrFile{Path: path, Size: f.Size})
				}
			}
			if c.State == store.ConfirmationMismatch {
				m := mismatchFor(*c, server, source)
				row.Mismatch = &m
			}
		}
		if row.State != "" {
			result.Rows = append(result.Rows, row)
		}
	}
	return nil
}

// titleConfirmations are one title's confirmations on one server, one per folder
// under the title's path, recorded against the server's current revision.
func titleConfirmations(data snapshot, source string, title int64, server store.Connection, path string) []store.RefreshConfirmation {
	var rows []store.RefreshConfirmation
	for _, row := range data.confirmations {
		if row.ConnectionID == source && row.TitleID == title && row.ServerID == server.ID && row.ServerRevision == server.Revision && under(row.Folder, path) {
			rows = append(rows, row)
		}
	}
	return rows
}

func confirmationEvents(c store.RefreshConfirmation, server string, version int) []timelineEvent {
	var events []timelineEvent
	key := c.ServerID + receiptVersion(c.Folder, version)
	if !c.FirstSentAt.IsZero() {
		events = append(events, timelineEvent{"sent:" + key, c.FirstSentAt, server, "Refresh sent", "Targeted refresh recorded."})
	}
	if !c.RetryAt.IsZero() {
		events = append(events, timelineEvent{"retry:" + key, c.RetryAt, server, "Retry sent", "One targeted retry recorded."})
	}
	if !c.FinishedAt.IsZero() {
		state, note := confirmationState(c)
		events = append(events, timelineEvent{"finished:" + key, c.FinishedAt, server, state, note})
	}
	return events
}

// artistRefresh reads an artist's Lidarr-triggered refreshes, one row per Plex
// server showing the album folder needing the most attention.
func (s *Service) artistRefresh(ctx context.Context, data snapshot, source store.Connection, mbid string, anchorPresent bool, result *titleRefresh) error {
	events, err := s.db.ArtistEvents(ctx, source.ID, mbid)
	if err != nil {
		return err
	}
	arr := sourceName(source)
	folders := map[string]time.Time{}
	for _, event := range events {
		var payload struct {
			Artist struct {
				MBId string `json:"mbId"`
			} `json:"artist"`
			Album struct {
				Title string `json:"title"`
			} `json:"album"`
		}
		if json.Unmarshal(event.Payload, &payload) != nil || !strings.EqualFold(strings.TrimSpace(payload.Artist.MBId), mbid) {
			continue
		}
		if event.Date.After(folders[event.TitleKey]) || folders[event.TitleKey].IsZero() {
			folders[event.TitleKey] = event.Date
		}
		if label := eventLabel(event); label != "" {
			result.Events = append(result.Events, timelineEvent{event.Key, event.Date, arr, label, eventDetail(arr, label, cmp.Or(payload.Album.Title, "the files"), "artist")})
		}
	}
	if len(folders) > 0 {
		scope := store.QueueScope{SourceID: source.ID, Folders: slices.Collect(maps.Keys(folders))}
		if err := s.queue(ctx, &data, scope); err != nil {
			return err
		}
		data.receipts, err = s.db.MusicReceipts(ctx, data.runtime, scope)
		if err != nil {
			return err
		}
	}
	var albums []store.AlbumConfirmation
	if data.runtime.Resolution.AlbumConfirmation {
		albums, err = s.db.ArtistConfirmations(ctx, source.ID, mbid)
	}
	if err != nil {
		return err
	}
	for _, server := range data.connections {
		if server.Kind != "plex" {
			continue
		}
		row := titleRefreshRow{ID: encodeID(activityID{Source: source.ID, TitleKey: mbid, Server: server.ID}), ServerID: server.ID, Server: server.Name, ServerKind: server.Kind,
			Arr: arr, SourceKind: source.Kind, Receipt: []store.ArrFile{}}
		for _, receipt := range data.receipts {
			if _, ok := folders[receipt.Folder]; ok && receipt.ServerID == server.ID {
				result.Events = append(result.Events, timelineEvent{"sent:" + server.ID + receipt.Folder, receipt.SentAt, server.Name, "Refresh sent", "Lidarr triggered a refresh of " + receipt.Folder + "."})
			}
		}
		for folder, imported := range folders {
			if _, eligible := connections.EligiblePath(server, folder); !eligible {
				continue
			}
			next := s.lidarrFolder(data, source, server, folder, imported, anchorPresent)
			if next.State == "" {
				continue
			}
			rank, current := slices.Index(statePriority, next.State), slices.Index(statePriority, row.State)
			if row.State == "" || rank < current || (rank == current && next.At.After(*row.At)) {
				row.State, row.Note, row.Folder, row.SentAt, row.At = next.State, next.Note, folder, next.SentAt, next.At
			}
		}
		for _, album := range albums {
			if album.ServerID != server.ID || album.ConnectionID != source.ID || !strings.EqualFold(album.ArtistID, mbid) {
				continue
			}
			result.Events = append(result.Events, timelineEvent{"album:" + server.ID + album.ReleaseGroupID, album.ConfirmedAt, server.Name, "Confirmed", "Album confirmation for " + album.Title + "."})
			if row.Albums == nil {
				row.Albums = &albumSummary{}
			}
			row.Albums.Confirmed++
			if album.ConfirmedAt.After(row.Albums.LatestAt) {
				row.Albums.Latest, row.Albums.LatestAt = album.Title, album.ConfirmedAt
			}
		}
		if row.Albums != nil && row.State != "Held" && row.State != "Waiting" && (row.SentAt == nil || !row.Albums.LatestAt.Before(*row.SentAt)) {
			row.State, row.Note, row.At = "Confirmed", "Album confirmation holds every expected track.", optionalTime(row.Albums.LatestAt)
		}
		if row.State != "" {
			result.Rows = append(result.Rows, row)
		}
	}
	return nil
}

// lidarrFolder is one album folder's refresh state on one Plex server: held or
// pending work first, then a receipt sent no earlier than the folder's latest import.
func (s *Service) lidarrFolder(data snapshot, source, server store.Connection, folder string, imported time.Time, anchorPresent bool) titleRefreshRow {
	for _, h := range data.held {
		if h.ServerID == server.ID && h.Folder == folder {
			return titleRefreshRow{State: "Held", Note: heldReason(server, anchorPresent), At: optionalTime(h.ActivityAt)}
		}
	}
	for _, p := range data.pending {
		if p.ConnectionID == source.ID && p.Folder == folder {
			return titleRefreshRow{State: "Waiting", Note: "Folder quiet period is running.", At: optionalTime(p.ActivityAt.Add(s.quiet))}
		}
	}
	var row titleRefreshRow
	for _, receipt := range data.receipts {
		if receipt.ServerID == server.ID && receipt.Folder == folder && !receipt.SentAt.Before(imported) && (row.SentAt == nil || receipt.SentAt.After(*row.SentAt)) {
			row = titleRefreshRow{State: "Sent", Note: "Lidarr triggers refreshes only.", SentAt: optionalTime(receipt.SentAt), At: optionalTime(receipt.SentAt)}
		}
	}
	return row
}
