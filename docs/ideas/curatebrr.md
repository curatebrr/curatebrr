# curatebrr

curatebrr coordinates Plex, Silo, Jellyfin and Emby with Radarr, Sonarr and Lidarr. The goal is to follow a title in one place from request through file confirmation to playback and curated lists.

## Why

An arr can upgrade or move a file while a media server still points to the old one, leaving viewers to hit playback failures. curatebrr checks affected titles through each app's API so mismatches surface on confirmation passes instead of going unnoticed, without walking media files or forcing full library scans.

## Current scope

- **Modular groups.** Requests, Playback and Refreshes run independently, with all outside metadata and artwork sources optional. See [docs/groups.md](../groups.md).
- **Access and household requests.** The owner manages connections, routing, integrations and requester accounts. Requesters have independent movie and TV permissions, optional per-kind automatic approval, and private views of their own requests and confirmed **New downloads**. Owners and enabled requesters can link Jellyfin, Emby or Silo profiles for sign-in alongside local passwords; the owner can also sign in with Plex.
- **Targeted refreshes and confirmation.** Radarr, Sonarr and Lidarr changes trigger quiet-period refreshes on selected libraries, confirmed through media server APIs with daily comparison for Plex and Silo.
- **Playback.** Live streams, Play stats and History across Plex, Silo, Jellyfin and Emby, with Tautulli import and cross-server person grouping.

Playlists, collections and the unified title record below are planned work.

## Planned ideas

### Curated playlists and collections

Keep curated sets of titles (such as the MCU in chronological order) updated as soon as titles arrive, without waiting for nightly runs.

- Subscribe to lists from services such as Trakt and MDBList (including Metacritic-ranked lists).
- Build playlists, collections or both on media servers (collections only on Silo until it adds playlists).
- Request missing titles from subscribed lists, including upcoming releases, and place arrivals automatically.
- Mix movies and TV episodes in one playlist, support multiple sort orders, and allow manual adjustments.
- Manage custom cover art for playlists, collections, movies and shows.

### One record per title

Combine who requested a title, its upgrade history, current file agreement, who watched it, and which playlists and collections include it.

## Open questions

- Should missing titles from subscribed lists be requested automatically or require owner approval (configurable per subscription)?
- For shows in a list, should curatebrr request the whole series or only listed episodes?
- When a list owner reorders or removes entries, should curatebrr follow the upstream list or preserve manual edits?
- Which other Kometa-style features beyond playlists, collections and covers are worth building?
- Where should custom covers come from: owner uploads, templates, or sources like TMDB and ThePosterDB?

## Deferred

- **Maintainerr-style cleanup**, such as rules that remove unwatched or stale media after a notice period.
- **Additional Jellyfin and Emby features**, including library comparison and history import.

## Not in scope

- Poster overlays such as resolution or rating badges.
- Serving media or replacing Plex, Silo, Jellyfin or Emby.
