# curatebrr

curatebrr coordinates Plex, Silo, Jellyfin and Emby with Radarr, Sonarr and Lidarr. The goal is to bring requests, refreshes, playback and curated lists together so you can follow a title from request to playback.

## Why

An arr can upgrade a movie while a media server still points to the old file. A viewer may only discover the mismatch when playback fails. Check the affected title through each app's API so the owner can catch that mismatch sooner. This also works with remote storage, without walking the media files or forcing a full library scan.

## Current scope

Requests, Playback and Refreshes work independently. See [Groups and connection uses](../groups.md). Keep the desktop workspace and show only selected features throughout the app, including on phones. Preserve saved choices across upgrades and keep all outside sources optional.

The owner manages connections, routing, integrations and household accounts. Only the owner can link Plex or a Silo account, sign in with Plex and subscribe to live events. Owners and enabled requesters can link a Jellyfin, Emby or Silo profile to sign in with it. Check the current role on every request. An enabled requester signs in with a password or linked profile, searches or browses permitted movies and TV, and follows only their own requests. Open on Discover when available, otherwise Search. Show a private pause message when Requests is paused. Keep Search and My requests available when trending titles are offline. New downloads lists only the requester's own permitted requests with confirmed files. Only the owner can recover or retry work. Duplicate deliveries return the same private decision even after a restart. Playback never changes that status. Keep servers, routes, owner notes and viewing history private.

Owners and enabled requesters can link a profile from Account on each Jellyfin, Emby or Silo installation the owner offers for sign-in. Offer visible, branded choices alongside local sign-in. Verify control again at sign-in using Jellyfin or Silo Quick Connect, or the password for the selected Emby profile. Keep identity separate from playback. Each sign-in must resolve the same existing link and local account from start to finish. Never import roles or create an account from a profile.

Movie and TV permissions are separate. New requests need an owner decision unless the owner has turned on automatic approval for that requester and kind. Pending requests still need review. Use the sole lookup connection or the household default for that kind. Apply the first matching rule without a named choice. Hold a changed or uncertain destination for review. Recheck permission, target and tags before an upstream write.

Playlists, collections and the one-record view below are later work.

## Ideas

### Curated playlists and collections

Keep curated sets of titles up to date as the library changes. For example, a viewer might want to watch the MCU in chronological order. The goal is to update that playlist as titles arrive without waiting for a nightly run.

- Subscribe to a list from a list site. Trakt and MDBList come first. MDBList supports lists ranked by Metacritic score.
- Build a playlist, a collection, or both on the media server from the subscription. Silo has no playlist API yet, so on Silo only collections are possible.
- Bring in the movies and shows from the list that are missing from the library.
- When a new title arrives, put it in its correct place right away, instead of waiting for a nightly run.
- Keep following the list as it changes, including announced titles that are not released yet.
- Mix movies and TV episodes in one playlist.
- Offer more than one order, such as release order and chronological order, and allow manual adjustments.
- Manage cover art: custom covers for playlists and collections, and for movies and shows too, so the whole library has a consistent look.

### The media servers and the arrs stay in agreement

- When Radarr or Sonarr imports, upgrades, renames or removes a file or title, refresh the containing folder on Silo and Plex where selected libraries cover it. A rename refreshes the old and new containing folders, once if they are the same. If Silo returns 400 for a vanished old folder, refresh the new location. For a deleted folder that returns 400, check again after the next 05:00 boundary in the configured time zone.
- For Jellyfin and Emby, verify each changed file against the selected libraries. Send Jellyfin the file path. On Emby, refresh an indexed file by ID or send the path after a verified miss. Confirm video requests only when one server covers the full request, with Silo taking priority.
- Wait until a folder has had no new event for 2 minutes before refreshing it. Each event resets this quiet period, and the duration is configurable. Send the refresh fire and forget. Check confirmation on hourly passes: one pass, one retry, one more pass, then a mismatch.
- Confirm the current file by path and size through the media server API. On Silo, the new file being present is enough. A removal is confirmed when nothing remains at the old path; a rename when the new path is present and the old one is gone.
- Import current library state when a Radarr or Sonarr connection is added, without reading history or sending refreshes. Later polls read new history from the stored cursor.
- Take over the Lidarr webhook trigger from Autoscan to send targeted refreshes. After an import refresh, persist album confirmation when Plex holds every expected track. Lidarr history, backfill and mismatch support are deferred.
- Compare what Radarr and Sonarr have with the selected Silo and Plex libraries daily, outside 02:00 to 05:00, with a "check now" option. Read the apps' APIs without walking media files or forcing a full library scan.
- Flag any mismatch instead of letting it sit unnoticed.

### Requests

- Route movies and series by original language and series type. Preview the first matching destination and let the owner override it.

- Request missing titles, including gaps in a subscribed list.
- Follow a request through to available on the media server, and then to watched.

### Watch history

- Keep watch history and stats in one place. Record observed Jellyfin and Emby playback for every profile the connection's login can see, in selected libraries. Mark watched at 90% of a known runtime only from verified player progress. Jellyfin exposes a playback check-in. Emby supports this proof only while paused, so Emby watch time stays unknown. Never fill gaps with guessed plays or watch time.
- Show progress through a playlist or collection, such as the last MCU title watched and what comes next.

### One record per title

For each title: who requested it, its upgrade history, the current file, who watched it, and which playlists and collections it belongs to.

## Open questions

- When a subscribed list has missing titles, should they be requested automatically or should the owner approve them first? This could be set per subscription.
- For shows in a list, request the whole series or only the episodes the list includes?
- When the list owner reorders or removes entries, follow the list or keep the owner's manual changes?
- Which other Kometa features beyond playlists, collections and covers are worth having?
- Where do covers come from: uploaded by the owner, generated from a template, or picked from sources such as TMDB and ThePosterDB?

## Deferred

- **Maintainerr features**, such as rules that find unwatched or stale media and clean it up after a notice period.
- **Further Jellyfin and Emby capabilities.** Library comparison and history import each need separate proof.

## Not in scope

- Kometa-style poster overlays, such as resolution or rating badges.
- Replacing Plex or Silo. curatebrr coordinates the media servers; it does not serve media.
- Building a separate media server.
