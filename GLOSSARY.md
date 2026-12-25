# curatebrr

Shared domain terms for curatebrr UI copy, documentation and API design.

## Groups

**Group**
Requests, Playback or Refreshes. The owner enables groups independently and toggles individual options.

**Use**
Permission for one connection to participate in a group or in Recently added. Pausing suspends work without clearing saved uses.

**Needs setup**
A selected feature lacks a required connection or setting. Temporary outages leave selections and navigation intact.

## Access

**Owner**
The local user who administers curatebrr. May sign in with a local password, linked Plex account, or linked Jellyfin, Emby or Silo profile.

**Requester**
A local account created by the owner with separate movie and TV request permissions and private access to their own requests and availability.

**Household default**
The owner-selected lookup connection for movies or TV. A matching request rule can route the request elsewhere.

## Library

**Media server**
One installation of Plex, Silo, Jellyfin or Emby.
_Avoid_: server, player, instance

**Plex GUID**
A Plex metadata identity such as `plex://movie/...`, `plex://show/...` or `plex://album/...`. Identifies a title rather than a file or local ratingKey.
_Avoid_: ratingKey, file identity

**Arr**
A media acquisition app from the *arr family (Radarr, Sonarr, Lidarr) that decides which file belongs to a title.
_Avoid_: PVR, starr app, downloader

**Library**
A media server's own grouping of titles, such as Movies or TV.
_Avoid_: section

**Selected library**
A library chosen on one media server to receive refreshes, playback recording or comparison coverage.
_Avoid_: managed section

**Path mapping**
A per-media-server prefix rule converting an arr path into the path that media server sees.
_Avoid_: rewrite, remote path

**Title**
A single work an arr manages and a media server presents, such as a movie, show or album.
_Avoid_: item, media, entry

**Current file**
The file an arr currently assigns to a title or episode.
_Avoid_: latest file, new file

**Import**
An arr placing a file as a title's current file, whether new or an upgrade.
_Avoid_: download, grab

**Removal**
An arr deleting a title's current file or the title itself without a replacement.
_Avoid_: delete, cleanup

**Rename**
An arr changing the path of a current file or its folder without importing a replacement.
_Avoid_: import, upgrade

## Agreement

**Targeted refresh**
Asking a media server to re-check one title's folder or changed file without a full library scan.
_Avoid_: scan, partial scan, autoscan

**Quiet period**
A trailing period without new activity for a folder before its targeted refresh runs.
_Avoid_: fixed delay, debounce window

**Held refresh**
A targeted refresh kept back because the media server or storage anchor is unavailable.
_Avoid_: queued, pending, deferred

**Anchor**
An optional marker file on shared storage whose presence confirms the mount is available.
_Avoid_: sentinel, canary, mount check

**Confirmation**
Evidence from a media server's API that it reflects an arr's current file or removal.
_Avoid_: verification, check

**Pass**
A scheduled check confirming unconfirmed refreshes.
_Avoid_: confirmation timeout

**Album confirmation**
Evidence that selected Plex music libraries hold every expected track of a Lidarr-imported release group.
_Avoid_: album arrival, album scan

**Backfill**
The initial import of a new or replaced arr connection's current library state.
_Avoid_: initial scan

**Mismatch**
A title whose current file in an arr differs from what a media server reports.
_Avoid_: drift, desync, out of sync

**Request rule**
An ordered condition selecting an arr connection and optional quality profile, root folder and tags.

**Request tag**
An existing tag on the selected arr combined with rule tags during a request.

**Request choice**
An owner-defined label grouping request rules (such as a quality preference). Unlabeled rules run automatically.

**Request defaults**
The saved quality profile, root folder and availability defaults for one arr connection.
_Avoid_: global defaults, server settings

**Anime defaults**
The saved Sonarr request settings for anime series on one connection.
_Avoid_: anime profile, anime connection

**TMDB collection**
A movie franchise grouped by TMDB, distinct from a curated media-server collection.
_Avoid_: curated collection, playlist

## Playing

**Viewer**
One Plex account or one Silo, Jellyfin or Emby user profile that plays titles on one media server. The UI calls a viewer a user; code and API use viewer.
_Avoid_: account, watcher

**Person**
A human represented by viewers joined across media servers so Play stats counts them once. Formed automatically by linked accounts or manually by the owner.
_Avoid_: user, profile, household member

**Linked account**
An external identity a signed-in user proved they control, stored without keeping a user token. Plex links sign in and group viewers; Silo account links group viewers only; Silo Quick Connect profile links sign in only; Jellyfin and Emby profile links do both.
_Avoid_: connection, Plex login, Silo login

**Connection login**
The dedicated device login curatebrr creates when signing in to a Jellyfin or Emby connection, which determines playback coverage and is signed out on replace or removal.
_Avoid_: session token, linked account

**Stream**
A title playing right now for one viewer on one player.
_Avoid_: session, activity, now playing item

**Play**
The stored record of one ended stream (including imported Tautulli plays).
_Avoid_: history entry, scrobble, view

**Play duration**
Measured time spent playing a track, episode or movie, distinct from runtime and final position.
_Avoid_: time watched, watch time

**Completed**
A play marked complete by the playback source or recorder.
_Avoid_: watched, finished, seen, viewed

**Watched**
The movie and TV request stage for completed playback, and the play-history heading on title pages.
