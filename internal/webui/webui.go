// SPDX-License-Identifier: GPL-2.0-or-later

// Package webui adapts existing agreement state and commands to the web UI.
package webui

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"path"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/curatebrr/curatebrr/internal/auth"
	"github.com/curatebrr/curatebrr/internal/connections"
	"github.com/curatebrr/curatebrr/internal/groups"
	"github.com/curatebrr/curatebrr/internal/store"
	"github.com/curatebrr/curatebrr/internal/watch"
)

// Commands runs the operator actions the web UI can trigger.
type Commands interface {
	RefreshNow(context.Context, string, string) error
	SendHeldNow(context.Context, string) error
}

// Anchor reports whether storage allows refreshes, including when no anchor is configured.
type Anchor interface {
	AnchorState(context.Context) (bool, error)
}

// Watch provides live stream notifications and per-server library counts.
type Watch interface {
	ListenStreams() func()
	StreamChanges() <-chan struct{}
	LibraryCounts(context.Context, string) (watch.LibraryCounts, error)
}

// Service serves the web UI's read and command endpoints.
type Service struct {
	watch        Watch
	db           *store.Store
	commands     Commands
	anchor       Anchor
	anchorPath   string
	quiet        time.Duration
	passInterval time.Duration
}

// New returns a Service backed by the store and the given command and anchor adapters.
func New(db *store.Store, commands Commands, anchor Anchor, anchorPath string, quiet, passInterval time.Duration) *Service {
	return &Service{db: db, commands: commands, anchor: anchor, anchorPath: anchorPath, quiet: quiet, passInterval: passInterval}
}

// WithWatch connects live stream events and selected library counts.
func (s *Service) WithWatch(source Watch) *Service {
	s.watch = source
	return s
}

// Routes must be mounted inside the API's existing authentication middleware.
func (s *Service) Routes() chi.Router {
	r := chi.NewRouter()
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-store")
			next.ServeHTTP(w, r)
		})
	})
	r.Get("/ui/activity", s.activity)
	r.Get("/activity/{id}/events", s.events)
	r.Get("/titles/{kind}/{id}/refresh", s.title)
	r.Get("/mismatches", s.mismatches)
	r.Post("/mismatches/{id}/refresh", s.refresh)
	r.Get("/servers", s.servers)
	if s.watch != nil {
		r.Get("/servers/{id}/libraries", s.libraries)
	}
	r.Post("/servers/{id}/send-held", s.sendHeld)
	r.Get("/events", s.stream)
	return r
}

func respond(w http.ResponseWriter, status int, data any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(data)
}
func failed(w http.ResponseWriter, status int, message string) {
	respond(w, status, struct {
		Error string `json:"error"`
	}{message})
}
func unavailable(w http.ResponseWriter) {
	failed(w, http.StatusInternalServerError, "Unable to read current state")
}

func (s *Service) stream(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("X-Accel-Buffering", "no")
	controller := http.NewResponseController(w)
	changes := feed{ui: s.db.UIChanges}
	changes.subscribe()
	rt, err := s.db.Runtime(r.Context())
	if err != nil {
		unavailable(w)
		return
	}
	if s.watch != nil && rt.Ready(groups.Playback) {
		defer s.watch.ListenStreams()()
		changes.streams = s.watch.StreamChanges
		changes.streamChanged = changes.streams()
	}
	event := "data: {}\n\n"
	for auth.OwnerStreamCurrent(r.Context()) {
		current, err := s.db.Runtime(r.Context())
		if err != nil {
			return
		}
		stop := current.Ready(groups.Playback) != rt.Ready(groups.Playback) || !current.Ready(groups.Playback) && !current.Ready(groups.Refreshes) && !current.Ready(groups.Requests) && len(current.Resolution.RecentlyAdded) == 0
		if current.Version != rt.Version {
			event = "event: groups\ndata: {}\n\n"
			rt = current
		} else if stop {
			return
		}
		if _, err := fmt.Fprint(w, event); err != nil {
			return
		}
		if err := controller.Flush(); err != nil || stop {
			return
		}
		select {
		case <-r.Context().Done():
			return
		case <-changes.changed:
		case <-changes.streamChanged:
		}
		event = changes.ready()
	}
}

type feed struct {
	ui, streams            func() <-chan struct{}
	changed, streamChanged <-chan struct{}
}

func (f *feed) subscribe() {
	f.changed = f.ui()
	if f.streams != nil {
		f.streamChanged = f.streams()
	}
}

func (f *feed) ready() string {
	var event string
	if closed(f.changed) {
		event += "data: {}\n\n"
		f.changed = f.ui()
	}
	if f.streams != nil && closed(f.streamChanged) {
		event += "event: streams\ndata: {}\n\n"
		f.streamChanged = f.streams()
	}
	return event
}

func closed(ch <-chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

type receiptKey struct {
	server, source, folder string
	title                  int64
}

func receiptOf(row store.RefreshConfirmation) receiptKey {
	return receiptKey{row.ServerID, row.ConnectionID, row.Folder, row.TitleID}
}

type snapshot struct {
	runtime       store.Runtime
	historical    map[receiptKey]store.RefreshConfirmation
	connections   []store.Connection
	confirmations []store.RefreshConfirmation
	pending       []store.PendingRefresh
	held          []store.HeldRefresh
	receipts      []store.LidarrSentReceipt
	fallback      map[receiptKey]bool
}

func (s *Service) configuration(ctx context.Context, servers bool) (snapshot, error) {
	var data snapshot
	var err error
	if data.connections, err = s.db.Connections(ctx); err != nil {
		return data, err
	}
	rt, err := s.db.Runtime(ctx)
	if err != nil {
		return data, err
	}
	data.runtime = rt
	data.connections = slices.DeleteFunc(data.connections, func(c store.Connection) bool {
		if servers {
			return !rt.Active(c.ID)
		}
		return !rt.Allows(groups.Refreshes, c.ID)
	})
	for i, c := range data.connections {
		data.connections[i] = rt.RefreshServer(c)
	}
	return data, nil
}

func (s *Service) queue(ctx context.Context, data *snapshot, scope store.QueueScope) error {
	var err error
	data.pending, data.held, err = s.db.VisibleQueue(ctx, data.runtime, scope)
	return err
}

func (s *Service) current(ctx context.Context, data *snapshot, scope store.QueueScope, mismatches bool) error {
	rt := data.runtime
	rows, err := s.db.CurrentRefreshes(ctx, rt, scope, mismatches)
	if err != nil {
		return err
	}
	data.confirmations = rows
	byID := make(map[string]store.Connection, len(data.connections))
	for _, server := range data.connections {
		byID[server.ID] = server
	}
	data.historical = make(map[receiptKey]store.RefreshConfirmation)
	for i := range data.confirmations {
		row := &data.confirmations[i]
		server := byID[row.ServerID]
		original := *row
		if row.Superseded {
			row.State, row.Expected, row.Absent = "unknown", nil, nil
		} else {
			row.State = connections.DisplayState(server, *row)
		}
		if row.Superseded || row.State == "unknown" && row.Origin == "" && server.Kind == "plex" {
			original.State = connections.RecordedState(server, original)
			data.historical[receiptOf(*row)] = original
		}
	}
	if len(data.historical) > 0 && rt.Option(groups.Refreshes, groups.Comparison) {
		if err := connections.CurrentConfirmations(ctx, s.db, byID, data.confirmations); err != nil {
			return err
		}
	}
	if mismatches || !rt.Option(groups.Refreshes, groups.Retries) {
		return nil
	}
	return s.retryLocations(ctx, data, byID)
}

func (s *Service) retryLocations(ctx context.Context, data *snapshot, byID map[string]store.Connection) error {
	batches := map[string]map[string][]int{}
	for i, row := range data.confirmations {
		if row.RetryFolder == "" || row.FirstSentAt.IsZero() || (row.State != store.ConfirmationPending && row.State != store.ConfirmationRetry) {
			continue
		}
		mapped, eligible := connections.EligiblePath(byID[row.ServerID], row.RetryFolder)
		if !eligible {
			continue
		}
		folders := batches[row.ServerID]
		if folders == nil {
			folders = make(map[string][]int)
			batches[row.ServerID] = folders
		}
		folders[mapped] = append(folders[mapped], i)
	}
	data.fallback = make(map[receiptKey]bool)
	for server, folders := range batches {
		receipts, err := s.db.RetryReceipts(ctx, byID[server], slices.Collect(maps.Keys(folders)))
		if err != nil {
			return err
		}
		for folder, at := range receipts {
			for _, i := range folders[folder] {
				row := data.confirmations[i]
				if !at.IsZero() && !at.Before(row.FirstSentAt) {
					data.fallback[receiptOf(row)] = true
				}
			}
		}
	}
	return nil
}

type activityID struct{ Source, Key, TitleKey, Server string }

func encodeID(value any) string {
	data, _ := json.Marshal(value)
	return base64.RawURLEncoding.EncodeToString(data)
}
func decodeID(value string, target any) bool {
	data, err := base64.RawURLEncoding.DecodeString(value)
	return err == nil && json.Unmarshal(data, target) == nil
}

type activityRow struct {
	ID         string    `json:"id"`
	Title      string    `json:"title"`
	Detail     string    `json:"detail"`
	Arr        string    `json:"arr"`
	SourceKind string    `json:"sourceKind"`
	ServerID   string    `json:"serverId"`
	Server     string    `json:"server"`
	State      string    `json:"state"`
	OccurredAt time.Time `json:"occurredAt"`
	Note       string    `json:"note"`
	TitleRef   *titleRef `json:"titleRef"`
}
type namedID struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}
type activitySummary struct {
	ConfirmedToday int `json:"confirmedToday"`
	Awaiting       int `json:"awaitingConfirmation"`
	Held           int `json:"held"`
	Mismatches     int `json:"mismatches"`
}
type activityResult struct {
	Items   []activityRow   `json:"items"`
	Summary activitySummary `json:"summary"`
	Arrs    []string        `json:"arrs"`
	Servers []namedID       `json:"servers"`
}

func sourceName(c store.Connection) string {
	if c.Name != "" {
		return c.Name
	}
	switch c.Kind {
	case "radarr":
		return "Radarr"
	case "sonarr":
		return "Sonarr"
	case "lidarr":
		return "Lidarr"
	}
	return "Removed source"
}

var activityLabels = map[string]string{
	"downloadFolderImported": "Import", "movieFolderImported": "Import", "seriesFolderImported": "Import", "Download": "Import",
	"movieFileRenamed": "Rename", "episodeFileRenamed": "Rename", "Rename": "Rename",
	"movieFileDeleted": "File removal", "episodeFileDeleted": "File removal", "TrackDelete": "File removal", "AlbumDelete": "File removal",
	"MovieDelete": "Title removal", "SeriesDelete": "Title removal", "ArtistDelete": "Title removal",
}

func eventLabel(event store.ArrEvent) string {
	label := activityLabels[event.Type]
	if label == "" {
		return ""
	}
	var payload struct {
		IsUpgrade bool `json:"isUpgrade"`
		Data      struct {
			Reason string `json:"reason"`
		} `json:"data"`
	}
	if json.Unmarshal(event.Payload, &payload) == nil && (payload.IsUpgrade || strings.EqualFold(payload.Data.Reason, "Upgrade")) {
		return "Upgrade"
	}
	return label
}
func latestConfirmation(data snapshot, source string, title int64, server store.Connection, folder string) *store.RefreshConfirmation {
	var latest *store.RefreshConfirmation
	for i := range data.confirmations {
		row := &data.confirmations[i]
		if row.ConnectionID == source && row.TitleID == title && row.ServerID == server.ID && row.ServerRevision == server.Revision && (row.Folder == folder || strings.HasPrefix(row.Folder, strings.TrimRight(folder, "/")+"/")) {
			if latest == nil || row.FirstSentAt.After(latest.FirstSentAt) {
				latest = row
			}
		}
	}
	return latest
}
func rowState(data snapshot, source store.Connection, event store.ArrEvent, server store.Connection, folder string) (string, string) {
	for _, h := range data.held {
		if h.ServerID == server.ID && h.Folder == folder {
			return "Held", "Waiting for this server and the folder's quiet period."
		}
	}
	for _, p := range data.pending {
		if p.ConnectionID == source.ID && p.Folder == folder {
			return "Waiting", "Folder quiet period is running."
		}
	}
	if source.Kind == "lidarr" {
		for _, receipt := range data.receipts {
			if receipt.ServerID == server.ID && receipt.Folder == folder && !receipt.SentAt.Before(event.Date) {
				return "Sent", "Targeted album refresh sent."
			}
		}
		return "", ""
	}
	row := latestConfirmation(data, source.ID, event.TitleID, server, folder)
	if row == nil {
		return "", ""
	}
	if data.fallback[receiptOf(*row)] && (row.State == store.ConfirmationPending || row.State == store.ConfirmationRetry) {
		return "Sent to new location", "Old folder missing. New folder refreshed."
	}
	return confirmationState(*row)
}
func confirmationState(row store.RefreshConfirmation) (string, string) {
	switch row.State {
	case "unknown":
		return "Unknown", "The recorded file evidence is inconclusive."
	case store.ConfirmationSent:
		return "Sent", "Targeted refresh sent without a confirmation check."
	case store.ConfirmationConfirmed, store.ConfirmationDeleted:
		if row.Origin == "compare" {
			return "Confirmed", "Current files match the library comparison."
		}
		return "Confirmed", "Confirmed through the media server API."
	case store.ConfirmationMismatch:
		if row.Origin == "compare" {
			return "Mismatch", "The library comparison found a difference."
		}
		return "Mismatch", "Still different after retry and the next pass."
	case store.ConfirmationRetry:
		return "Retried", "One retry sent. Next eligible pass checks again."
	}
	if !row.DailyScanAfter.IsZero() {
		return "Left to Silo's daily scan", "Deleted folder returned path not found."
	}
	return "Sent", "Awaiting a later hourly pass."
}

var statePriority = []string{"Held", "Waiting", "Mismatch", "Retried", "Sent", "Sent to new location", "Left to Silo's daily scan", "Unknown", "Confirmed"}

func (s *Service) activity(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	filters := r.URL.Query()
	serverFilter, arrFilter := filters.Get("server"), filters.Get("arr")
	data, err := s.configuration(ctx, false)
	if err == nil {
		err = s.current(ctx, &data, store.QueueScope{}, false)
	}
	if err == nil {
		err = s.queue(ctx, &data, store.QueueScope{})
	}
	if err != nil {
		unavailable(w)
		return
	}
	result := activityResult{Items: []activityRow{}, Arrs: []string{}, Servers: []namedID{}}
	result.Summary.Held = len(data.held)
	today := time.Now().UTC().Format(time.DateOnly)
	for _, row := range data.confirmations {
		switch row.State {
		case store.ConfirmationConfirmed, store.ConfirmationDeleted:
			if row.FinishedAt.UTC().Format(time.DateOnly) == today {
				result.Summary.ConfirmedToday++
			}
		case store.ConfirmationMismatch:
			result.Summary.Mismatches++
		case "unknown":
			continue
		default:
			result.Summary.Awaiting++
		}
	}
	for _, server := range data.connections {
		if server.MediaServer() {
			result.Servers = append(result.Servers, namedID{server.ID, server.Name})
		}
	}
	for _, source := range data.connections {
		if !slices.Contains([]string{"radarr", "sonarr", "lidarr"}, source.Kind) {
			continue
		}
		arr := sourceName(source)
		result.Arrs = append(result.Arrs, arr)
		if arrFilter != "" && arrFilter != arr {
			continue
		}
		if source.Kind == "lidarr" && data.receipts == nil {
			data.receipts, err = s.db.MusicReceipts(ctx, data.runtime, store.QueueScope{ServerID: serverFilter})
			if err != nil {
				unavailable(w)
				return
			}
		}
		events, err := s.db.ActivityEvents(ctx, source.ID, slices.Collect(maps.Keys(activityLabels)))
		if err != nil {
			unavailable(w)
			return
		}
		for _, item := range events {
			event := item.ArrEvent
			folders := []string{event.TitleKey}
			if source.Kind != "lidarr" {
				folders, err = store.ArrEventFolders(source, event)
				if err != nil {
					unavailable(w)
					return
				}
			}
			title := cmp.Or(item.Name, path.Base(event.TitleKey))
			ref := eventTitle(source, item.ExternalID, event)
			for _, server := range data.connections {
				if !server.MediaServer() || serverFilter != "" && serverFilter != server.ID {
					continue
				}
				state, note := "", ""
				for _, folder := range folders {
					if server.FileRefreshServer() {
						if source.Kind == "lidarr" || latestConfirmation(data, source.ID, event.TitleID, server, folder) == nil {
							continue
						}
					} else if _, eligible := connections.EligiblePath(server, folder); !eligible {
						continue
					}
					folderState, folderNote := rowState(data, source, event, server, folder)
					if folderState != "" && (state == "" || slices.Index(statePriority, folderState) < slices.Index(statePriority, state)) {
						state, note = folderState, folderNote
					}
					if state == "Held" {
						break
					}
				}
				if state == "" || (source.Kind == "lidarr" && state != "Sent") {
					continue
				}
				if filter := filters.Get("state"); filter != "" && filter != state {
					continue
				}
				result.Items = append(result.Items, activityRow{encodeID(activityID{source.ID, event.Key, event.TitleKey, server.ID}), title, eventLabel(event), arr, source.Kind, server.ID, server.Name, state, event.Date, note, ref})
			}
		}
	}
	sort.Slice(result.Items, func(i, j int) bool {
		if result.Items[i].OccurredAt.Equal(result.Items[j].OccurredAt) {
			return result.Items[i].ID < result.Items[j].ID
		}
		return result.Items[i].OccurredAt.After(result.Items[j].OccurredAt)
	})
	respond(w, http.StatusOK, result)
}

type timelineEvent struct {
	ID         string    `json:"id"`
	OccurredAt time.Time `json:"occurredAt"`
	Server     string    `json:"server"`
	State      string    `json:"state"`
	Detail     string    `json:"detail"`
}

func (s *Service) events(w http.ResponseWriter, r *http.Request) {
	var id activityID
	if !decodeID(chi.URLParam(r, "id"), &id) || id.Source == "" || id.TitleKey == "" {
		http.NotFound(w, r)
		return
	}
	ctx := r.Context()
	data, err := s.configuration(ctx, false)
	if err != nil {
		unavailable(w)
		return
	}
	rt := data.runtime
	if !rt.Allows(groups.Refreshes, id.Source) || id.Server != "" && !rt.Allows(groups.Refreshes, id.Server) {
		http.NotFound(w, r)
		return
	}
	events, err := s.db.ArrTitleEvents(ctx, id.Source, id.TitleKey)
	if err != nil {
		unavailable(w)
		return
	}
	server := "Removed media server"
	var destination store.Connection
	for _, c := range data.connections {
		if c.ID == id.Server {
			server = c.Name
			destination = c
		}
	}
	result := struct {
		Title  string          `json:"title"`
		Detail string          `json:"detail"`
		Events []timelineEvent `json:"events"`
	}{path.Base(id.TitleKey), server, []timelineEvent{}}
	name, err := s.db.ActivityTitleName(ctx, id.Source, id.TitleKey)
	if err != nil {
		unavailable(w)
		return
	}
	result.Title = cmp.Or(name, result.Title)
	found := false
	for _, event := range events {
		if eventLabel(event) == "" {
			continue
		}
		if id.Key == "" || event.Key == id.Key {
			found = true
		}
		result.Events = append(result.Events, timelineEvent{event.Key, event.Date, server, eventLabel(event), "Arr event recorded."})
	}
	for _, source := range data.connections {
		if source.ID != id.Source || source.Kind != "lidarr" || !found {
			continue
		}
		receipts, err := s.db.MusicReceipts(ctx, rt, store.QueueScope{ServerID: id.Server, Folders: []string{id.TitleKey}})
		if err != nil {
			unavailable(w)
			return
		}
		for _, receipt := range receipts {
			if receipt.ServerID == id.Server {
				result.Events = append(result.Events, timelineEvent{"sent:" + receipt.Folder, receipt.SentAt, server, "Refresh sent", "Targeted folder refresh recorded."})
			}
		}
	}
	history, err := s.db.RefreshHistory(ctx, rt, id.Source, id.Server, id.TitleKey)
	if err != nil {
		unavailable(w)
		return
	}
	versions := map[string]int{}
	for _, row := range history {
		key := receiptVersion(row.Folder, versions[row.Folder])
		versions[row.Folder]++
		row.State = connections.RecordedState(destination, row)
		found = true
		if row.Title.Name != "" {
			result.Title = row.Title.Name
		}
		if !row.FirstSentAt.IsZero() {
			result.Events = append(result.Events, timelineEvent{"sent:" + key, row.FirstSentAt, server, "Refresh sent", "Targeted folder refresh recorded."})
		}
		if !row.RetryAt.IsZero() {
			result.Events = append(result.Events, timelineEvent{"retry:" + key, row.RetryAt, server, "Retry sent", "One targeted retry recorded."})
		}
		if !row.FinishedAt.IsZero() {
			state, note := confirmationState(row)
			result.Events = append(result.Events, timelineEvent{"finished:" + key, row.FinishedAt, server, state, note})
		}
	}
	if !found {
		http.NotFound(w, r)
		return
	}
	sort.Slice(result.Events, func(i, j int) bool { return result.Events[i].OccurredAt.After(result.Events[j].OccurredAt) })
	respond(w, http.StatusOK, result)
}

// receiptVersion gives events from a replaced confirmation their own IDs. The
// number goes first because it cannot begin an absolute folder.
func receiptVersion(folder string, version int) string {
	if version == 0 {
		return folder
	}
	return strconv.Itoa(version) + folder
}

type mismatchID struct{ Server, Title string }
type mismatch struct {
	ID         string          `json:"id"`
	ActivityID string          `json:"activityId"`
	Title      string          `json:"title"`
	Detail     string          `json:"detail"`
	Arr        string          `json:"arr"`
	SourceKind string          `json:"sourceKind,omitempty"`
	Server     string          `json:"server"`
	ServerKind string          `json:"serverKind"`
	Expected   []store.ArrFile `json:"expected"`
	Actual     []store.ArrFile `json:"actual"`
	Since      time.Time       `json:"since"`
	Notified   *bool           `json:"notified"`
}

// unansweredList names an arr or library that listed no files at the last check
// although it had listed some before.
type unansweredList struct {
	ConnectionID string  `json:"connectionId"`
	Name         string  `json:"name"`
	Kind         string  `json:"kind"`
	Library      *string `json:"library,omitempty"` // Nil for an arr.
}

func unansweredLists(last *store.LibraryCompare, server store.Connection, available []store.Connection) []unansweredList {
	if last == nil || last.ServerRevision != server.Revision {
		return nil
	}
	var lists []unansweredList
	for _, gap := range last.Gaps {
		if !gap.ListedBefore {
			continue
		}
		if gap.LibraryID != "" {
			for _, library := range server.Libraries {
				if library.ID == gap.LibraryID {
					lists = append(lists, unansweredList{server.ID, server.Name, server.Kind, &library.Name})
				}
			}
			continue
		}
		for _, arr := range available {
			if arr.ID == gap.ConnectionID && last.Sources[arr.ID] == arr.ArrGeneration {
				lists = append(lists, unansweredList{ConnectionID: arr.ID, Name: sourceName(arr), Kind: arr.Kind})
			}
		}
	}
	return lists
}

func (s *Service) mismatches(w http.ResponseWriter, r *http.Request) {
	data, err := s.configuration(r.Context(), false)
	if err == nil {
		err = s.current(r.Context(), &data, store.QueueScope{}, true)
	}
	if err != nil {
		unavailable(w)
		return
	}
	result := struct {
		Items       []mismatch       `json:"items"`
		LastCompare *time.Time       `json:"lastCompare"`
		Unanswered  []unansweredList `json:"unanswered"`
	}{Items: []mismatch{}, Unanswered: []unansweredList{}}
	for _, server := range data.connections {
		if !server.MediaServer() || server.FileRefreshServer() {
			continue
		}
		if !data.runtime.Option(groups.Refreshes, groups.Comparison) {
			continue
		}
		last, err := s.db.LibraryCompare(r.Context(), server.ID)
		if err != nil {
			unavailable(w)
			return
		}
		if last != nil && (result.LastCompare == nil || last.CompletedAt.After(*result.LastCompare)) {
			at := last.CompletedAt
			result.LastCompare = &at
		}
		for _, list := range unansweredLists(last, server, data.connections) {
			if !slices.Contains(result.Unanswered, list) {
				result.Unanswered = append(result.Unanswered, list)
			}
		}
	}
	for _, row := range data.confirmations {
		if row.State != store.ConfirmationMismatch {
			continue
		}
		server, source := store.Connection{}, store.Connection{}
		for _, c := range data.connections {
			if c.ID == row.ServerID {
				server = c
			}
			if c.ID == row.ConnectionID {
				source = c
			}
		}
		if !server.MediaServer() || row.ServerRevision != server.Revision {
			continue
		}
		result.Items = append(result.Items, mismatchFor(row, server, source))
	}
	sort.Slice(result.Items, func(i, j int) bool { return result.Items[i].Since.After(result.Items[j].Since) })
	respond(w, http.StatusOK, result)
}

func mismatchFor(row store.RefreshConfirmation, server, source store.Connection) mismatch {
	expected := make([]store.ArrFile, 0, len(row.Expected))
	for _, f := range row.Expected {
		mapped, eligible := connections.RefreshPath(server, f.Path)
		if eligible {
			f.Path = mapped
			expected = append(expected, f)
		}
	}
	actual := append([]store.ArrFile{}, row.Seen...)
	sourceKind := ""
	if !source.MediaServer() {
		sourceKind = cmp.Or(row.SourceKind, source.Kind)
	}
	return mismatch{encodeID(mismatchID{row.ServerID, store.UIRefreshTitleID(row)}), encodeID(activityID{Source: row.ConnectionID, TitleKey: row.Title.Key, Server: row.ServerID}), row.Title.Name, row.Difference, sourceName(source), sourceKind, server.Name, server.Kind, expected, actual, row.FinishedAt, nil}
}

func (s *Service) refresh(w http.ResponseWriter, r *http.Request) {
	var id mismatchID
	if !decodeID(chi.URLParam(r, "id"), &id) || id.Server == "" || id.Title == "" {
		http.NotFound(w, r)
		return
	}
	if err := s.commands.RefreshNow(r.Context(), id.Server, id.Title); err != nil {
		if errors.Is(err, store.ErrNotMismatch) {
			failed(w, http.StatusConflict, "Mismatch changed. Reload before refreshing.")
			return
		}
		failed(w, http.StatusBadGateway, "Targeted refresh could not be sent")
		return
	}
	s.db.NotifyUI()
	w.WriteHeader(http.StatusAccepted)
}

type anchorState struct {
	State string `json:"state"`
	Path  string `json:"path"`
}
type capabilities struct {
	FolderRefresh *bool      `json:"folderRefresh"`
	FilePathSize  *bool      `json:"filePathSize"`
	ObservedAt    *time.Time `json:"observedAt"`
}
type serverInfo struct {
	ID             string       `json:"id"`
	Name           string       `json:"name"`
	Kind           string       `json:"kind"`
	URL            string       `json:"url"`
	Libraries      []string     `json:"libraries"`
	Healthy        bool         `json:"healthy"`
	Anchor         anchorState  `json:"anchor"`
	HeldCount      int          `json:"heldCount"`
	ReadyCount     int          `json:"readyCount"`
	LastPass       *time.Time   `json:"lastPass"`
	NextPass       *time.Time   `json:"nextPass"`
	ConfirmedCount *int         `json:"confirmedCount"`
	Build          string       `json:"build"`
	Capabilities   capabilities `json:"capabilities"`
	Failures       int          `json:"consecutiveFailures"`
}

func (s *Service) servers(w http.ResponseWriter, r *http.Request) {
	data, err := s.configuration(r.Context(), true)
	if err == nil {
		err = s.queue(r.Context(), &data, store.QueueScope{HeldFoldersOnly: true})
	}
	if err != nil {
		unavailable(w)
		return
	}
	present, err := s.anchor.AnchorState(r.Context())
	if err != nil {
		unavailable(w)
		return
	}
	result := struct {
		Items []serverInfo `json:"items"`
	}{[]serverInfo{}}
	pending := make(map[string]bool, len(data.pending))
	for _, row := range data.pending {
		pending[row.Folder] = true
	}
	for _, server := range data.connections {
		if !server.MediaServer() {
			continue
		}
		public, err := json.Marshal(server)
		if err != nil {
			unavailable(w)
			return
		}
		var sanitized struct {
			URL string `json:"url"`
		}
		if err := json.Unmarshal(public, &sanitized); err != nil {
			unavailable(w)
			return
		}
		info := serverInfo{ID: server.ID, Name: server.Name, Kind: server.Kind, URL: sanitized.URL, Libraries: []string{}, Healthy: present, Anchor: anchorState{"Missing", s.anchorPath}}
		if s.anchorPath == "" || !data.runtime.Option(groups.Refreshes, groups.Anchor) {
			info.Anchor.Path = ""
			info.Anchor.State = "Not configured"
		} else if present {
			info.Anchor.State = "Present"
		}
		for _, library := range server.Libraries {
			if slices.Contains(server.SelectedLibraries, library.ID) {
				info.Libraries = append(info.Libraries, library.Name)
			}
		}
		if h := server.Health; h != nil {
			info.Healthy = present && !h.Unhealthy
			info.Failures = h.Failures
			info.Build = h.Build
			if !server.FileRefreshServer() && h.RefreshStatus != "unproven" {
				value := h.RefreshCapable
				info.Capabilities.FolderRefresh = &value
			}
			if h.ItemFilesStatus != "unproven" {
				value := h.ItemFiles
				info.Capabilities.FilePathSize = &value
			}
		}
		for _, held := range data.held {
			if held.ServerID != server.ID {
				continue
			}
			info.HeldCount++
			ready := held.Retry || !held.ActivityAt.Add(s.quiet).After(time.Now())
			if ready && info.Healthy && !pending[held.Folder] {
				info.ReadyCount++
			}
		}
		if !data.runtime.Allows(groups.Refreshes, server.ID) || !data.runtime.Option(groups.Refreshes, groups.Confirmation) {
			result.Items = append(result.Items, info)
			continue
		}
		last, err := s.db.LastPass(r.Context(), server.ID)
		if err != nil {
			unavailable(w)
			return
		}
		if !last.IsZero() {
			info.LastPass = &last
			next := last.Add(s.passInterval)
			info.NextPass = &next
		}
		result.Items = append(result.Items, info)
	}
	respond(w, http.StatusOK, result)
}

func (s *Service) libraries(w http.ResponseWriter, r *http.Request) {
	result, err := s.watch.LibraryCounts(r.Context(), chi.URLParam(r, "id"))
	if errors.Is(err, store.ErrConnectionNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		failed(w, http.StatusBadGateway, "Unable to read library counts")
		return
	}
	respond(w, http.StatusOK, result)
}

func (s *Service) sendHeld(w http.ResponseWriter, r *http.Request) {
	rt, err := s.db.Runtime(r.Context())
	if err != nil {
		unavailable(w)
		return
	}
	if !rt.Allows(groups.Refreshes, chi.URLParam(r, "id")) {
		http.NotFound(w, r)
		return
	}
	server, err := s.db.Connection(r.Context(), chi.URLParam(r, "id"))
	if errors.Is(err, store.ErrConnectionNotFound) || err == nil && !server.MediaServer() {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		unavailable(w)
		return
	}
	present, err := s.anchor.AnchorState(r.Context())
	if err != nil {
		unavailable(w)
		return
	}
	if !present || server.Health != nil && server.Health.Unhealthy {
		failed(w, http.StatusConflict, "The server or its configured storage is unavailable")
		return
	}
	if err := s.commands.SendHeldNow(r.Context(), server.ID); err != nil {
		failed(w, http.StatusBadGateway, "Held refreshes could not be sent")
		return
	}
	s.db.NotifyUI()
	w.WriteHeader(http.StatusAccepted)
}
